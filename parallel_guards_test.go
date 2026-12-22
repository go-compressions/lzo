package lzo

import (
	"bytes"
	"io"
	"math/rand/v2"
	"strings"
	"testing"
)

// spyReader records the size of every Read and the furthest offset asked for.
type spyReader struct {
	r     *bytes.Reader
	sizes []int
	far   int64
}

func (s *spyReader) Read(p []byte) (int, error) {
	s.sizes = append(s.sizes, len(p))
	n, err := s.r.Read(p)
	if pos := s.r.Size() - int64(s.r.Len()); pos > s.far {
		s.far = pos
	}
	return n, err
}

// A concurrent reader reads ahead of what has been consumed; the serial one
// does not. Two blocks of 16 MiB of zeros: decoding and checksumming the first
// takes milliseconds, so the reader has time to ask the source for the second
// one's header, which the serial reader never does after a one-byte Read. The
// first block is read as it comes, so the test reads into the second one.
func TestReaderReadsAheadOnlyWhenConcurrent(t *testing.T) {
	if testing.Short() {
		t.Skip("48 MiB stream")
	}
	const block = 16 << 20
	stream := writeAll(t, make([]byte, 3*block), block, 0, WithConcurrency(1))
	first := func(conc int) int64 {
		src := &spyReader{r: bytes.NewReader(stream)}
		z, err := NewReader(src, WithConcurrency(conc))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(z, make([]byte, block+1)); err != nil {
			t.Fatal(err)
		}
		return src.far
	}
	serial := first(1)
	// The serial reader stops right after the first block's payload.
	for try := 0; ; try++ {
		if ahead := first(2); ahead > serial {
			return
		}
		if try == 4 {
			t.Fatalf("concurrent reader never read past byte %d, where the serial one stops", serial)
		}
	}
}

// A truncation inside a block's checksum is reported as such, not as a short
// payload further on.
func TestTruncatedBlockChecksumIsNamed(t *testing.T) {
	data := shapedData(5000, 3)
	empty := writeAll(t, nil, 1000, 0, WithConcurrency(1))
	header := len(empty) - 4 // the terminator is four zero bytes
	stream := writeAll(t, data, 1000, 0, WithConcurrency(1))
	for k := 0; k < 4; k++ {
		cut := stream[:header+8+k] // lengths, then part of the Adler-32
		for _, conc := range concs {
			_, err := readConc(cut, conc)
			if err == nil || !strings.Contains(err.Error(), "block data Adler-32") {
				t.Fatalf("conc %d, %d checksum bytes: %v", conc, k, err)
			}
		}
	}
}

// readPayload reuses a buffer that is big enough in one read, and grows a
// smaller one in bounded steps, never in a single read of the claimed size.
func TestReadPayloadReuseAndGrowth(t *testing.T) {
	const n = 300 << 10
	src := bytes.Repeat([]byte{7}, n)

	z := &reader{}
	j := new(rjob)
	spy := &spyReader{r: bytes.NewReader(src)}
	z.r = spy
	if err := z.readPayload(j, n); err != nil {
		t.Fatal(err)
	}
	if len(spy.sizes) < 2 || spy.sizes[0] > payloadChunk {
		t.Fatalf("growing read sizes %v: want several, the first at most %d", spy.sizes, payloadChunk)
	}
	for _, s := range spy.sizes {
		if s > n/2+payloadChunk {
			t.Fatalf("a growing read asked for %d bytes at once: %v", s, spy.sizes)
		}
	}

	spy = &spyReader{r: bytes.NewReader(src)}
	z.r = spy
	if err := z.readPayload(j, n); err != nil {
		t.Fatal(err)
	}
	if len(spy.sizes) != 1 || spy.sizes[0] != n {
		t.Fatalf("reused buffer read sizes %v, want one read of %d", spy.sizes, n)
	}
	if !bytes.Equal(j.comp, src) {
		t.Fatal("payload differs")
	}
}

// A destination that fails while Close is flushing the last blocks gets no
// write after the failure: not the remaining blocks, not the terminator.
func TestConcurrentWriterCloseStopsAtFailure(t *testing.T) {
	for _, conc := range []int{2, 8} {
		for _, n := range []int{33, 40, 48, 100} {
			data := shapedData(n, 5)
			for at := 1; at < 9; at++ {
				w := &failAfter{n: at}
				z, err := NewWriterSize(w, 16, WithConcurrency(conc))
				if err != nil {
					t.Fatal(err)
				}
				if _, err := z.Write(data); err != nil {
					continue // failed during Write: not what this test is about
				}
				if err := z.Close(); err == nil {
					continue // the stream was short enough to fit before the failure
				}
				if w.calls != at+1 {
					t.Fatalf("conc %d, %d bytes, fail at %d: %d writes reached the destination, want %d",
						conc, n, at, w.calls, at+1)
				}
				if _, err := z.Write([]byte("x")); err == nil {
					t.Fatalf("conc %d: Write after a failed Close succeeded", conc)
				}
			}
		}
	}
}

// TestSerialWriterFillsBufferedBlock writes a block in pieces so that the
// serial path completes it from its own buffer and resets the buffer.
func TestSerialWriterFillsBufferedBlock(t *testing.T) {
	data := shapedData(5000, 3)
	stream := writeAll(t, data, 1024, 100, WithConcurrency(1))
	for _, conc := range []int{1, 4} {
		got, err := readConc(stream, conc)
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("conc %d: %d bytes, %v", conc, len(got), err)
		}
	}
	if !bytes.Equal(stream, writeAll(t, data, 1024, 0, WithConcurrency(1))) {
		t.Fatal("chunked and whole writes differ")
	}
}

// TestReaderDropsOversizedBuffers decodes blocks whose payload and output both
// exceed maxRetained, so recycle drops both buffers instead of keeping them.
func TestReaderDropsOversizedBuffers(t *testing.T) {
	data := make([]byte, 3*(maxRetained+maxRetained/2))
	rand.NewChaCha8([32]byte{1}).Read(data)
	stream := writeAll(t, data, maxRetained+maxRetained/2, 0, WithConcurrency(2))
	got, err := readConc(stream, 2)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("%d bytes, %v", len(got), err)
	}
}

// TestReaderDropsOversizedOutputBuffers is the compressible twin: the decoded
// block is large while its payload is small, so only the output buffer is dropped.
func TestReaderDropsOversizedOutputBuffers(t *testing.T) {
	data := make([]byte, 3*(maxRetained+maxRetained/2))
	stream := writeAll(t, data, maxRetained+maxRetained/2, 0, WithConcurrency(2))
	got, err := readConc(stream, 2)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("%d bytes, %v", len(got), err)
	}
}
