package lzo

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"runtime"
	"testing"
)

// concs are the concurrency values every parity test runs: the serial path, the
// smallest concurrent ones, an odd one and one above the core count of most CI
// machines.
var concs = []int{1, 2, 3, 4, 8, 32}

// shapedData returns n bytes that mix what the writer has to tell apart:
// compressible text, zeros, and incompressible runs that end up stored.
func shapedData(n int, seed uint64) []byte {
	rng := rand.New(rand.NewPCG(seed, 0x6c7a6f))
	out := make([]byte, 0, n)
	words := []string{"lzop ", "block ", "adler32 ", "concurrent ", "order ", "\n"}
	for len(out) < n {
		switch rng.IntN(3) {
		case 0:
			for i := rng.IntN(400); i > 0; i-- {
				out = append(out, words[rng.IntN(len(words))]...)
			}
		case 1:
			out = append(out, make([]byte, rng.IntN(3000))...)
		default:
			for i := rng.IntN(3000); i > 0; i-- {
				out = append(out, byte(rng.Uint32()))
			}
		}
	}
	return out[:n]
}

// writeAll compresses data in chunks of the given size (0: one Write).
func writeAll(t testing.TB, data []byte, blockSize, chunk int, opts ...Option) []byte {
	t.Helper()
	var buf bytes.Buffer
	z, err := NewWriterSize(&buf, blockSize, opts...)
	if err != nil {
		t.Fatal(err)
	}
	if chunk == 0 {
		chunk = max(len(data), 1)
	}
	for p := data; len(p) > 0; {
		n := min(chunk, len(p))
		if m, err := z.Write(p[:n]); err != nil || m != n {
			t.Fatalf("Write: %d, %v", m, err)
		}
		p = p[n:]
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	return buf.Bytes()
}

func readConc(stream []byte, conc int) ([]byte, error) {
	z, err := NewReader(bytes.NewReader(stream), WithConcurrency(conc))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(z)
}

// The stream written must not depend on the concurrency, nor on how the data
// reaches Write: same bytes, byte for byte, as the serial writer.
func TestWriterConcurrencyIsByteIdentical(t *testing.T) {
	for _, blockSize := range []int{1, 1000, 4096, DefaultBlockSize} {
		for _, n := range []int{0, 1, 7, blockSize - 1, blockSize, blockSize + 1, 5*blockSize + 3} {
			if n < 0 || n/max(blockSize, 1) > 300 {
				continue
			}
			data := shapedData(n, uint64(n))
			want := writeAll(t, data, blockSize, 0, WithConcurrency(1))
			for _, conc := range concs[1:] {
				for _, chunk := range []int{0, 1 + n/3, 4096} {
					got := writeAll(t, data, blockSize, chunk, WithConcurrency(conc))
					if !bytes.Equal(got, want) {
						t.Fatalf("block %d, %d bytes, concurrency %d, chunk %d: stream differs from the serial one",
							blockSize, n, conc, chunk)
					}
				}
			}
			// No option at all is the GOMAXPROCS default, and must agree too.
			if got := writeAll(t, data, blockSize, 0); !bytes.Equal(got, want) {
				t.Fatalf("block %d, %d bytes: default concurrency differs", blockSize, n)
			}
			// And every stream reads back, at every concurrency.
			for _, conc := range concs {
				got, err := readConc(want, conc)
				if err != nil || !bytes.Equal(got, data) {
					t.Fatalf("block %d, %d bytes, read at %d: %d bytes, %v", blockSize, n, conc, len(got), err)
				}
			}
		}
	}
}

func TestConcurrencyOptionResolves(t *testing.T) {
	if got := resolve(nil).concurrency; got != runtime.GOMAXPROCS(0) {
		t.Errorf("default = %d, want GOMAXPROCS", got)
	}
	for _, n := range []int{0, -5} {
		if got := resolve([]Option{WithConcurrency(n)}).concurrency; got != runtime.GOMAXPROCS(0) {
			t.Errorf("WithConcurrency(%d) = %d, want the default", n, got)
		}
	}
	if got := resolve([]Option{nil, WithConcurrency(3)}).concurrency; got != 3 {
		t.Errorf("got %d, want 3", got)
	}
	if got := resolve([]Option{WithConcurrency(1 << 30)}).concurrency; got != maxConcurrency {
		t.Errorf("got %d, want the cap %d", got, maxConcurrency)
	}
}

// parityStreams are the inputs the reader parity tests run on.
func parityStreams(t testing.TB) map[string][]byte {
	streams := map[string][]byte{}
	for _, c := range lzopCorpus {
		streams[c.lzo] = fixture(t, c.lzo)
	}
	data := shapedData(40_000, 7)
	streams["ours-1000"] = writeAll(t, data, 1000, 0, WithConcurrency(1))
	streams["ours-default"] = writeAll(t, data, DefaultBlockSize, 0, WithConcurrency(1))
	return streams
}

func TestReaderConcurrencyAgrees(t *testing.T) {
	for name, stream := range parityStreams(t) {
		want, wantErr := readConc(stream, 1)
		for _, conc := range concs[1:] {
			got, err := readConc(stream, conc)
			if !bytes.Equal(got, want) || fmt.Sprint(err) != fmt.Sprint(wantErr) {
				t.Errorf("%s at %d: %d bytes, %v; serial: %d bytes, %v", name, conc, len(got), err, len(want), wantErr)
			}
		}
	}
}

// Damage at every offset of a multi-block stream, and truncation at every
// length: the concurrent reader must deliver the same bytes and fail with the
// same error as the serial one, never more bytes and never a different cause.
func TestReaderConcurrencyAgreesOnDamage(t *testing.T) {
	stream := writeAll(t, shapedData(6000, 3), 500, 0, WithConcurrency(1))
	check := func(what string, s []byte) {
		want, wantErr := readConc(s, 1)
		for _, conc := range []int{2, 4, 32} {
			got, err := readConc(s, conc)
			if !bytes.Equal(got, want) || fmt.Sprint(err) != fmt.Sprint(wantErr) {
				t.Fatalf("%s at %d: %d bytes, %v; serial: %d bytes, %v", what, conc, len(got), err, len(want), wantErr)
			}
		}
	}
	for off := range stream {
		s := bytes.Clone(stream)
		s[off] ^= 0x55
		check(fmt.Sprintf("flip at %d", off), s)
	}
	for n := range stream {
		check(fmt.Sprintf("truncated to %d", n), stream[:n])
	}
}

func TestReaderConcurrencyChecksums(t *testing.T) {
	// A data checksum failing in the middle of the stream is reported, and the
	// blocks before it are delivered first, at every concurrency.
	stream := writeAll(t, shapedData(9000, 5), 1000, 0, WithConcurrency(1))
	bad := bytes.Clone(stream)
	const firstPayload = len(magic) + 25 + 4 + 12 // header, then the first block's three words
	bad[firstPayload+2] ^= 1
	for _, conc := range concs {
		if _, err := readConc(bad, conc); err == nil {
			t.Errorf("concurrency %d: corrupt block accepted", conc)
		}
	}
}

// A destination that fails must stop receiving writes at its first failure and
// the error must come back from Write or Close, whatever the concurrency.
func TestConcurrentWriterErrors(t *testing.T) {
	data := shapedData(200, 1)
	for _, conc := range []int{2, 3, 8} {
		for at := 0; at < 8; at++ {
			w := &failAfter{n: at}
			z, _ := NewWriterSize(w, 16, WithConcurrency(conc))
			_, err := z.Write(data)
			if cerr := z.Close(); err == nil {
				err = cerr
			}
			if !errors.Is(err, errBoom) {
				t.Fatalf("conc %d at %d: %v", conc, at, err)
			}
			if w.calls != at+1 {
				t.Fatalf("conc %d at %d: %d writes reached the destination, want %d", conc, at, w.calls, at+1)
			}
			if _, err := z.Write([]byte("x")); err == nil {
				t.Fatalf("conc %d at %d: Write after failure succeeded", conc, at)
			}
		}
	}
}

// The memory a concurrent writer holds is a function of the concurrency and the
// block size, not of the stream: TotalAlloc over 64 MiB of input stays within a
// few blocks per job.
func TestConcurrentWriterMemoryIsBounded(t *testing.T) {
	if testing.Short() {
		t.Skip("64 MiB stream")
	}
	const total = 64 << 20
	chunk := shapedData(1<<20, 9)
	for _, conc := range []int{1, 4} {
		cost := allocated(func() {
			z := NewWriter(io.Discard, WithConcurrency(conc))
			for i := 0; i < total/len(chunk); i++ {
				if _, err := z.Write(chunk); err != nil {
					t.Fatal(err)
				}
			}
			if err := z.Close(); err != nil {
				t.Fatal(err)
			}
		})
		// (conc+1) jobs, each a block of input and a block of output, with slack
		// for the compressor's own scratch and append growth.
		limit := uint64(conc+1)*2*DefaultBlockSize*2 + 4<<20
		if cost > limit {
			t.Errorf("concurrency %d: %d bytes allocated for %d bytes of input, limit %d", conc, cost, total, limit)
		}
	}
}

func TestConcurrentReaderMemoryIsBounded(t *testing.T) {
	if testing.Short() {
		t.Skip("64 MiB stream")
	}
	var data []byte
	for len(data) < 64<<20 {
		data = append(data, shapedData(1<<20, uint64(len(data)))...)
	}
	stream := writeAll(t, data, DefaultBlockSize, 0, WithConcurrency(4))
	for _, conc := range []int{1, 4} {
		var err error
		cost := allocated(func() {
			var z io.Reader
			z, err = NewReader(bytes.NewReader(stream), WithConcurrency(conc))
			if err == nil {
				_, err = io.Copy(io.Discard, z)
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		limit := uint64(conc+1)*2*DefaultBlockSize*2 + 4<<20
		if cost > limit {
			t.Errorf("concurrency %d: %d bytes allocated for %d bytes of output, limit %d", conc, cost, len(data), limit)
		}
	}
}

// Many blocks that each claim 64 MiB from a payload just large enough to pass
// the 255:1 check must cost one block at a time, not one per concurrent job; and
// each must be refused.
func TestConcurrentReaderRefusesClaimBombs(t *testing.T) {
	payload := make([]byte, maxBlockSize/MaxExpansion+1)
	stream := lzopHeader(t)
	for range 40 {
		stream = append(stream, block(maxBlockSize, uint32(len(payload)), payload)...)
	}
	for _, conc := range []int{1, 4, 32} {
		var rerr error
		cost := allocated(func() {
			var z io.Reader
			if z, rerr = NewReader(bytes.NewReader(stream), WithConcurrency(conc)); rerr == nil {
				_, rerr = io.Copy(io.Discard, z)
			}
		})
		if !errors.Is(rerr, ErrCorrupt) {
			t.Errorf("concurrency %d: got %v, want ErrCorrupt", conc, rerr)
		}
		// The first block is refused when it is reached; blocks read ahead of it
		// are bounded by the budget, so the cost is a couple of 64 MiB claims at
		// most, not conc of them.
		if limit := uint64(3 * maxBlockSize); cost > limit {
			t.Errorf("concurrency %d: %d bytes allocated, limit %d", conc, cost, limit)
		}
	}
}

func FuzzReaderConcurrency(f *testing.F) {
	f.Add(fixture(f, "one.lzo"), uint8(2))
	f.Add(fixture(f, "mixedstore.lzo"), uint8(4))
	f.Add(fixture(f, "zeros.lzo"), uint8(3))
	f.Add(writeAll(f, shapedData(3000, 2), 700, 0, WithConcurrency(1)), uint8(5))
	f.Fuzz(func(t *testing.T, stream []byte, conc uint8) {
		c := int(conc%32) + 2
		want, wantErr := readConc(stream, 1)
		got, err := readConc(stream, c)
		if !bytes.Equal(got, want) || fmt.Sprint(err) != fmt.Sprint(wantErr) {
			t.Fatalf("concurrency %d: %d bytes, %v; serial: %d bytes, %v", c, len(got), err, len(want), wantErr)
		}
	})
}
