package lzo

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// compressCorpus is the differential corpus: the shapes the issue lists plus
// the distance and length limits of every match instruction.
func compressCorpus() map[string][]byte {
	rng := rand.New(rand.NewSource(1))
	random := func(n int) []byte {
		b := make([]byte, n)
		rng.Read(b)
		return b
	}
	repeat := func(unit string, n int) []byte {
		return bytes.Repeat([]byte(unit), n/len(unit)+1)[:n]
	}
	text, err := corpus.ReadFile("testdata/text.txt")
	if err != nil {
		panic(err)
	}
	c := map[string][]byte{
		"empty":      {},
		"one":        {7},
		"two":        {7, 7},
		"three":      {1, 2, 3},
		"four":       {1, 1, 1, 1},
		"zeros-1M":   make([]byte, 1<<20),
		"rand-1":     random(1),
		"rand-17":    random(17),
		"rand-300":   random(300),
		"rand-64K":   random(64 << 10),
		"rand-1M":    random(1 << 20),
		"rep-ab":     repeat("ab", 100000),
		"rep-abc":    repeat("abc", 100000),
		"rep-text":   repeat("the quick brown fox jumps over the lazy dog. ", 300000),
		"text":       text,
		"text-x20":   bytes.Repeat(text, 20),
		"long-lit-1": append(random(239), repeat("xyzw", 400)...),
		"long-lit-2": append(random(300), repeat("xyzw", 400)...),
		"long-lit-3": append(random(18), repeat("xyzw", 400)...),
		"long-lit-4": append(random(19), repeat("xyzw", 400)...),
		"long-lit-5": append(random(5000), repeat("xyzw", 400)...),
	}
	// Block boundaries around 64 KiB, 128 KiB and 256 KiB, of mixed content.
	for _, base := range []int{64 << 10, 128 << 10, 256 << 10} {
		for _, d := range []int{-1, 0, 1} {
			n := base + d
			b := append(random(n/2), repeat("0123456789abcdef", n-n/2)...)
			c[fmt.Sprintf("edge-%d", n)] = b
		}
	}
	// Distances at each instruction's limit: a 12-byte pattern, a gap of random
	// bytes of exactly the distance minus its length, the pattern again. The
	// encoder's skip step usually jumps over the second copy, so these cases
	// do not reliably emit a match at the limit: TestCompressInstructionLimits
	// is the test that does, with a zero gap.
	for _, dist := range []int{1, 2, 3, 8, 2047, 2048, 2049, 2050, 16383, 16384, 16385, 16386, 32767, 32768, 49150, 49151, 49152, 49153, 60000} {
		pat := []byte("PATTERN-0123")
		gap := dist - len(pat)
		if gap < 0 {
			gap = 0
		}
		b := append([]byte{}, pat...)
		b = append(b, random(gap)...)
		b = append(b, pat...)
		b = append(b, random(10)...)
		c[fmt.Sprintf("dist-%d", dist)] = b
	}
	// Short matches (5..9 bytes) at M4 distances.
	for _, n := range []int{5, 6, 8, 9} {
		// The zero run before the second copy is matched at distance 1, which
		// leaves the encoder in step-1 mode exactly where the pattern returns.
		pat := []byte("QWERTYUIO")[:n]
		b := append([]byte{}, pat...)
		b = append(b, random(10000)...)
		b = append(b, make([]byte, 10000)...)
		b = append(b, pat...)
		b = append(b, random(20)...)
		c[fmt.Sprintf("short-m4-%d", n)] = b
	}
	// Match lengths past the in-opcode field of each instruction and past each
	// continuation byte: 8/9 (M2, M4), 33/34 (M3), plus 255-multiples.
	for _, l := range []int{4, 5, 8, 9, 10, 33, 34, 35, 33 + 255, 33 + 256, 9 + 255, 9 + 256, 33 + 510, 33 + 511, 1000, 70000} {
		for _, dist := range []int{100, 5000, 30000} {
			unit := random(dist)
			b := append([]byte{}, unit...)
			b = append(b, unit[:min(l, dist)]...)
			if l > dist {
				b = append(b, bytes.Repeat(unit, l/dist+1)[:l-dist]...)
			}
			b = append(b, random(20)...)
			c[fmt.Sprintf("len-%d-dist-%d", l, dist)] = b
		}
	}
	return c
}

// limitInput is a pattern of l bytes, a gap of zeros, the pattern again at
// distance d, and a short tail. The zeros are one long match at distance 1, so
// the encoder is in step-1 mode when the second copy arrives and finds it.
func limitInput(d, l int, tail []byte) []byte {
	pat := []byte("ABCDEFGHIJK")[:l]
	src := append(bytes.Clone(pat), make([]byte, d-l)...)
	return append(append(src, pat...), tail...)
}

// TestCompressInstructionLimits emits matches at every distance and length
// limit of M2, M3 and M4, and asserts both that the block decodes and that the
// match was really taken (the block is smaller than for the same input with the
// second copy spoiled). It needs no lzop.
func TestCompressInstructionLimits(t *testing.T) {
	tail := []byte("zyxwvut")
	for _, e := range []int{2048, 16384, 32768, 49151} {
		for d := e - 3; d <= e+3; d++ {
			for _, l := range []int{4, 8, 9, 10, 11} {
				src := limitInput(d, l, tail)
				out := Compress(nil, src)
				got, err := Decompress(out, len(src))
				if err != nil || !bytes.Equal(got, src) {
					t.Errorf("distance %d length %d: err=%v", d, l, err)
					continue
				}
				if d > maxDistM4 {
					continue // out of range: no match is possible
				}
				spoiled := bytes.Clone(src)
				for i := d; i < d+l; i++ {
					spoiled[i] ^= 0xff // the whole second copy
				}
				if o := Compress(nil, spoiled); len(out) >= len(o) {
					t.Errorf("distance %d length %d: no match taken (%d bytes, spoiled %d)", d, l, len(out), len(o))
				}
			}
		}
	}
	// A literal run of 200..299 bytes opens the block, then one match: the
	// boundaries of the opening-run encoding.
	for n := 200; n < 300; n++ {
		lits := make([]byte, n)
		for i, x := 0, uint32(12345); i < n; i++ {
			x = x*1664525 + 1013904223
			lits[i] = byte(x>>24) | 1
		}
		src := append(lits, make([]byte, 3000)...)
		if got, err := Decompress(Compress(nil, src), len(src)); err != nil || !bytes.Equal(got, src) {
			t.Errorf("opening run %d: err=%v", n, err)
		}
	}
}

func TestCompressRoundTrip(t *testing.T) {
	for name, src := range compressCorpus() {
		t.Run(name, func(t *testing.T) {
			blk := Compress(nil, src)
			if bound := MaxCompressedLen(len(src)); len(blk) > bound {
				t.Fatalf("output %d exceeds documented bound %d", len(blk), bound)
			}
			got, err := Decompress(blk, len(src))
			if err != nil {
				t.Fatalf("Decompress: %v", err)
			}
			if !bytes.Equal(got, src) {
				t.Fatalf("Decompress mismatch")
			}
			buf := make([]byte, len(src))
			n, err := DecodeBlock(buf, blk)
			if err != nil || n != len(src) || !bytes.Equal(buf, src) {
				t.Fatalf("DecodeBlock: n=%d err=%v", n, err)
			}
			if again := Compress(nil, src); !bytes.Equal(again, blk) {
				t.Fatalf("not deterministic")
			}
		})
	}
}

func TestCompressAppends(t *testing.T) {
	src := bytes.Repeat([]byte("hello hello "), 50)
	prefix := []byte("PREFIX")
	out := Compress(append([]byte{}, prefix...), src)
	if !bytes.HasPrefix(out, prefix) {
		t.Fatal("prefix lost")
	}
	got, err := Decompress(out[len(prefix):], len(src))
	if err != nil || !bytes.Equal(got, src) {
		t.Fatalf("append form: %v", err)
	}
}

func TestCompressRatio(t *testing.T) {
	// A compressor that always stored literals would pass every round trip.
	text := fixture(t, "text.txt")
	if got := len(Compress(nil, text)); got*2 > len(text) {
		t.Errorf("text: %d -> %d, want better than 2:1", len(text), got)
	}
	if got := len(Compress(nil, make([]byte, 1<<20))); got > 8000 {
		t.Errorf("zeros: 1 MiB -> %d, want under 8000", got)
	}
}

// TestCompressUsesEveryForm proves, with the decoder's instruction counters,
// that the corpus makes the encoder emit every instruction it can emit, so a
// broken form cannot hide behind a corpus that never used it. The two it never
// emits (the 2-byte M1 forms) are asserted absent.
func TestCompressUsesEveryForm(t *testing.T) {
	var total [numOpClasses]uint32
	for name, src := range compressCorpus() {
		var d decoder
		d.reset(Compress(nil, src), make([]byte, len(src)))
		if err := d.run(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for i, h := range d.hits {
			total[i] += h
		}
	}
	for i, h := range total {
		switch i {
		case opShort1k, opShort3k:
			if h != 0 {
				t.Errorf("%s emitted %d times, the encoder is meant never to", opNames[i], h)
			}
		default:
			if h == 0 {
				t.Errorf("instruction class never emitted: %s", opNames[i])
			}
		}
	}
}

func TestMaxCompressedLen(t *testing.T) {
	if MaxCompressedLen(-1) != -1 {
		t.Error("negative n")
	}
	if MaxCompressedLen(math.MaxInt) != -1 {
		t.Error("overflowing n must report -1")
	}
	if b := MaxCompressedLen(math.MaxInt - 1000); b != -1 && b < math.MaxInt-1000 {
		t.Error("bound wrapped")
	}
	if MaxCompressedLen(0) != 67 || MaxCompressedLen(160) != 160+10+67 {
		t.Error("formula")
	}
}

// TestCompressBoundAdversarial hunts the worst expansion: runs of 19 random
// literals each followed by the cheapest repeat, at every small phase.
func TestCompressBoundAdversarial(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	worst := 0.0
	for trial := 0; trial < 200; trial++ {
		var b []byte
		for len(b) < 4000 {
			run := make([]byte, 4+rng.Intn(40))
			rng.Read(run)
			b = append(b, run...)
			if rng.Intn(2) == 0 && len(b) > 8 {
				at := len(b) - 4 - rng.Intn(min(len(b)-4, 3000))
				b = append(b, b[at:at+4]...)
			}
		}
		out := Compress(nil, b)
		if len(out) > MaxCompressedLen(len(b)) {
			t.Fatalf("trial %d: %d > bound %d", trial, len(out), MaxCompressedLen(len(b)))
		}
		worst = max(worst, float64(len(out))/float64(len(b)))
	}
	if worst > 1.07 {
		t.Errorf("worst expansion %.3f", worst)
	}
}

// ---- lzop(1), the black-box judge ----

func lzopPath(t *testing.T) string {
	t.Helper()
	p, err := exec.LookPath("lzop")
	lzopMissing(t, err, os.Getenv("LZO_REQUIRE_LZOP") != "")
	return p
}

// skipFailer is the part of *testing.T lzopMissing uses.
type skipFailer interface {
	Helper()
	Fatal(args ...any)
	Skip(args ...any)
}

// lzopMissing turns a failed lookup into a skip, or into a failure when the
// environment promises lzop (LZO_REQUIRE_LZOP set, as on the CI lane that
// installs it): a lane that should run the differential tests must not pass
// by silently skipping them. It is a function of its arguments so both
// outcomes are tested whether or not this machine has lzop.
func lzopMissing(t skipFailer, err error, require bool) {
	t.Helper()
	if err == nil {
		return
	}
	if require {
		t.Fatal("lzop not on PATH, but LZO_REQUIRE_LZOP is set: ", err)
		return // a real Fatal does not return; a recorder's does
	}
	t.Skip("lzop not on PATH")
}

type recordedT struct{ fatal, skip, helper bool }

func (r *recordedT) Helper()      { r.helper = true }
func (r *recordedT) Fatal(...any) { r.fatal = true }
func (r *recordedT) Skip(...any)  { r.skip = true }

func TestLzopMissing(t *testing.T) {
	cases := []struct {
		name        string
		err         error
		require     bool
		fatal, skip bool
	}{
		{"found", nil, false, false, false},
		{"found, required", nil, true, false, false},
		{"absent", errors.New("x"), false, false, true},
		{"absent, required", errors.New("x"), true, true, false},
	}
	for _, c := range cases {
		r := &recordedT{}
		lzopMissing(r, c.err, c.require)
		if r.fatal != c.fatal || r.skip != c.skip {
			t.Errorf("%s: fatal=%v skip=%v, want fatal=%v skip=%v", c.name, r.fatal, r.skip, c.fatal, c.skip)
		}
	}
}

// lzopDecode feeds an lzop stream to `lzop -dc` and returns its output.
func lzopDecode(t *testing.T, stream []byte) []byte {
	t.Helper()
	cmd := exec.Command(lzopPath(t), "-dc")
	cmd.Stdin = bytes.NewReader(stream)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		t.Fatalf("lzop -dc: %v: %s", err, errb.String())
	}
	return out.Bytes()
}

// lzopStream writes src as a single block, so lzop judges one Compress output
// whole rather than a block-sized slice of it.
func lzopStream(t *testing.T, src []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	z := NewWriter(&buf)
	z.size = len(src) + 1 // one block
	if len(src) == 0 {
		z.size = 1
	}
	if _, err := z.Write(src); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestWriterAgainstLzop(t *testing.T) {
	lzopPath(t)
	for name, src := range compressCorpus() {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			z := NewWriter(&buf)
			if _, err := z.Write(src); err != nil {
				t.Fatal(err)
			}
			if err := z.Close(); err != nil {
				t.Fatal(err)
			}
			if got := lzopDecode(t, buf.Bytes()); !bytes.Equal(got, src) {
				t.Fatalf("lzop decoded %d bytes, want %d (differ)", len(got), len(src))
			}
			if len(src) <= DefaultBlockSize { // lzop -d refuses a larger block
				one := lzopStream(t, src)
				if got := lzopDecode(t, one); !bytes.Equal(got, src) {
					t.Fatalf("lzop, single block: decoded %d bytes, want %d", len(got), len(src))
				}
			}
		})
	}
}

// TestWriterSmallBlocksAgainstLzop makes many blocks, stored and compressed
// mixed, so the stored-block rule and block framing meet the judge.
func TestWriterSmallBlocksAgainstLzop(t *testing.T) {
	lzopPath(t)
	rng := rand.New(rand.NewSource(3))
	src := append(bytes.Repeat([]byte("abcdefgh"), 5000), make([]byte, 20000)...)
	rnd := make([]byte, 30000)
	rng.Read(rnd)
	src = append(src, rnd...)
	var buf bytes.Buffer
	z, err := NewWriterSize(&buf, 4096)
	if err != nil {
		t.Fatal(err)
	}
	for off := 0; off < len(src); off += 777 { // ragged writes
		if _, err := z.Write(src[off:min(off+777, len(src))]); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if got := lzopDecode(t, buf.Bytes()); !bytes.Equal(got, src) {
		t.Fatal("lzop mismatch")
	}
}

// ---- Writer, against this package's reader ----

func readAll(t *testing.T, stream []byte) []byte {
	t.Helper()
	r, err := NewReader(bytes.NewReader(stream))
	if err != nil {
		t.Fatalf("NewReader: %v", err)
	}
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	return got
}

func TestWriterRoundTrip(t *testing.T) {
	for _, bs := range []int{1, 7, 4096, DefaultBlockSize} {
		for name, src := range compressCorpus() {
			if bs < 100 && len(src) > 5000 {
				continue
			}
			var buf bytes.Buffer
			z, err := NewWriterSize(&buf, bs)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := z.Write(src); err != nil {
				t.Fatal(err)
			}
			if err := z.Close(); err != nil {
				t.Fatal(err)
			}
			if err := z.Close(); err != nil {
				t.Fatal("second Close:", err)
			}
			if got := readAll(t, buf.Bytes()); !bytes.Equal(got, src) {
				t.Fatalf("%s/bs=%d: mismatch", name, bs)
			}
		}
	}
}

// TestWriterChunkedWrites feeds the writer in pieces that straddle block
// boundaries, so a block is completed from the buffer (no lzop needed).
func TestWriterChunkedWrites(t *testing.T) {
	src := bytes.Repeat([]byte("chunked writes straddle blocks. "), 400)
	for _, chunk := range []int{1, 5, 100, 1000} {
		var buf bytes.Buffer
		z, err := NewWriterSize(&buf, 256)
		if err != nil {
			t.Fatal(err)
		}
		for p := src; len(p) > 0; {
			n := min(chunk, len(p))
			if _, err := z.Write(p[:n]); err != nil {
				t.Fatal(err)
			}
			p = p[n:]
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		if got := readAll(t, buf.Bytes()); !bytes.Equal(got, src) {
			t.Fatalf("chunk=%d: mismatch", chunk)
		}
	}
}

func TestWriterStoresIncompressible(t *testing.T) {
	rnd := make([]byte, 50000)
	rand.New(rand.NewSource(5)).Read(rnd)
	var buf bytes.Buffer
	z := NewWriter(&buf)
	z.Write(rnd)
	z.Close()
	r, _ := NewReader(bytes.NewReader(buf.Bytes()))
	io.Copy(io.Discard, r)
	if r.(*reader).stored != 1 {
		t.Fatalf("stored blocks = %d, want 1", r.(*reader).stored)
	}
}

func TestWriterEmptyStreamIsHeaderAndTerminator(t *testing.T) {
	var buf bytes.Buffer
	z := NewWriter(&buf)
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if buf.Len() != 9+25+4+4 || !bytes.HasSuffix(buf.Bytes(), []byte{0, 0, 0, 0}) {
		t.Fatalf("empty stream is %d bytes", buf.Len())
	}
	if len(readAll(t, buf.Bytes())) != 0 {
		t.Fatal("not empty")
	}
	// After the 9-byte magic: version, library version, needed version, then
	// method 1 and level 5, what lzop 1.04 writes by default.
	if s := buf.Bytes(); s[9+6] != 1 || s[9+7] != 5 {
		t.Errorf("method %d level %d, want 1 and 5", s[9+6], s[9+7])
	}
}

func TestWriterBlockSizeRange(t *testing.T) {
	for _, n := range []int{0, -1, maxBlockSize + 1} {
		if _, err := NewWriterSize(io.Discard, n); !errors.Is(err, ErrBlockSize) {
			t.Errorf("size %d: %v", n, err)
		}
	}
	if _, err := NewWriterSize(io.Discard, maxBlockSize); err != nil {
		t.Error(err)
	}
}

func TestWriterWriteAfterClose(t *testing.T) {
	z := NewWriter(io.Discard)
	z.Close()
	if _, err := z.Write([]byte{1}); !errors.Is(err, ErrClosed) {
		t.Fatalf("got %v", err)
	}
}

// failAfter fails the n-th Write.
type failAfter struct{ n, calls int }

var errBoom = errors.New("boom")

func (f *failAfter) Write(p []byte) (int, error) {
	f.calls++
	f.n--
	if f.n < 0 {
		return 0, errBoom
	}
	return len(p), nil
}

func TestWriterErrorsAreSticky(t *testing.T) {
	// This test counts the writes that reach the destination after each failure,
	// which is the serial writer's contract; the concurrent writer reports a
	// failure later, at the next Write or at Close (TestConcurrentWriterErrors).
	// Within this function the constructors are the serial ones.
	pkgNewWriter, pkgNewWriterSize := NewWriter, NewWriterSize
	NewWriter := func(w io.Writer) *Writer { return pkgNewWriter(w, WithConcurrency(1)) }
	NewWriterSize := func(w io.Writer, n int) (*Writer, error) {
		return pkgNewWriterSize(w, n, WithConcurrency(1))
	}
	// Failing at each write position: header, block header, payload, terminator.
	for at := 0; at < 6; at++ {
		w := &failAfter{n: at}
		z, _ := NewWriterSize(w, 8)
		var err error
		for i := 0; i < 4 && err == nil; i++ {
			_, err = z.Write([]byte("abcdefgh"))
		}
		if err == nil {
			err = z.Close()
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("at=%d: %v", at, err)
		}
		if _, err2 := z.Write([]byte("x")); !errors.Is(err2, errBoom) {
			t.Fatalf("at=%d: write after failure: %v", at, err2)
		}
		if err2 := z.Close(); !errors.Is(err2, errBoom) {
			t.Fatalf("at=%d: close after failure: %v", at, err2)
		}
		// Nothing may reach the destination after its first failure.
		if w.calls != at+1 {
			t.Fatalf("at=%d: %d writes reached the destination, want %d", at, w.calls, at+1)
		}
	}
	// Close with a failing header.
	w := &failAfter{n: 0}
	z := NewWriter(w)
	if err := z.Close(); !errors.Is(err, errBoom) {
		t.Fatalf("close header: %v", err)
	}
	if w.calls != 1 {
		t.Fatalf("close header: %d writes", w.calls)
	}
	// A block completed from the buffer fails; nothing follows it.
	w = &failAfter{n: 1}
	z, _ = NewWriterSize(w, 8)
	if _, err := z.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if _, err := z.Write([]byte("defgh")); !errors.Is(err, errBoom) {
		t.Fatalf("buffered block: %v", err)
	}
	if w.calls != 2 {
		t.Fatalf("buffered block: %d writes", w.calls)
	}
	// Failing at the header, the block header and the payload, for a direct
	// block and for a buffered one: each stops at the first failure.
	for at := 0; at < 3; at++ {
		w = &failAfter{n: at}
		z, _ = NewWriterSize(w, 8)
		n, err := z.Write([]byte("abcdefgh"))
		if at > 0 && (!errors.Is(err, errBoom) || n != 0) {
			t.Fatalf("direct at=%d: Write returned %d, %v", at, n, err)
		}
		z.Write([]byte("abcdefgh"))
		if w.calls != at+1 {
			t.Fatalf("direct at=%d: %d writes", at, w.calls)
		}
		w = &failAfter{n: at}
		z, _ = NewWriterSize(w, 8)
		z.Write([]byte("abcd"))
		z.Write([]byte("efgh"))
		z.Write([]byte("abcdefgh"))
		if w.calls != at+1 {
			t.Fatalf("buffered at=%d: %d writes", at, w.calls)
		}
	}
	// Close fails in the pending block, then in the terminator.
	for at := 1; at < 4; at++ {
		w = &failAfter{n: at}
		z = NewWriter(w)
		z.Write([]byte("abc"))
		if err := z.Close(); !errors.Is(err, errBoom) {
			t.Fatalf("close at=%d: %v", at, err)
		}
		if w.calls != at+1 {
			t.Fatalf("close at=%d: %d writes", at, w.calls)
		}
	}
	// Close without any Write: header failure, then terminator failure.
	for at := 0; at < 2; at++ {
		w = &failAfter{n: at}
		z = NewWriter(w)
		if err := z.Close(); !errors.Is(err, errBoom) {
			t.Fatalf("empty close at=%d: %v", at, err)
		}
		if w.calls != at+1 {
			t.Fatalf("empty close at=%d: %d writes", at, w.calls)
		}
	}
	// A second Close after a failed one writes nothing and returns that error.
	w = &failAfter{n: 1}
	z = NewWriter(w)
	z.Write([]byte("abc"))
	if err := z.Close(); !errors.Is(err, errBoom) {
		t.Fatal(err)
	}
	before := w.calls
	if err := z.Close(); !errors.Is(err, errBoom) || w.calls != before {
		t.Fatalf("second close after failure: %v, %d writes after %d", err, w.calls, before)
	}
	// A second Close after success writes nothing.
	w = &failAfter{n: 100}
	z = NewWriter(w)
	z.Write([]byte("abc"))
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	before = w.calls
	if err := z.Close(); err != nil || w.calls != before {
		t.Fatalf("second close: %v, %d writes after %d", err, w.calls, before)
	}
}

// ---- fuzz ----

func FuzzCompressRoundTrip(f *testing.F) {
	for name, src := range compressCorpus() {
		if len(src) <= 4096 || strings.HasPrefix(name, "dist-") {
			f.Add(src)
		}
	}
	f.Add(bytes.Repeat([]byte{0}, 600))
	f.Fuzz(func(t *testing.T, src []byte) {
		blk := Compress(nil, src)
		if len(blk) > MaxCompressedLen(len(src)) {
			t.Fatalf("bound: %d > %d", len(blk), MaxCompressedLen(len(src)))
		}
		got, err := Decompress(blk, len(src))
		if err != nil || !bytes.Equal(got, src) {
			t.Fatalf("round trip: %v", err)
		}
		var buf bytes.Buffer
		z, _ := NewWriterSize(&buf, 1+len(src)/3)
		z.Write(src)
		z.Close()
		if !bytes.Equal(readAll(t, buf.Bytes()), src) {
			t.Fatal("Writer round trip")
		}
	})
}
