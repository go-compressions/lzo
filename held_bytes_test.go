package lzo

import (
	"bytes"
	"io"
	"testing"
)

// heldPlain is the uncompressed bytes a concurrent reader holds between two
// calls of Read: the blocks queued, claimed or decoded, and the one being
// handed out.
//
// It is summed from the queue itself, not from r.inflight, which the admission
// check reads: the test must not trust the bookkeeping it verifies. The
// counter is asserted equal to the sum.
func heldPlain(t *testing.T, r *reader, drift *bool) uint64 {
	t.Helper()
	var held uint64
	for _, j := range r.queue {
		held += uint64(j.plainLen)
	}
	if held != r.inflight && !*drift {
		*drift = true
		t.Errorf("queue holds %d bytes, inflight says %d", held, r.inflight)
	}
	if r.cur != nil {
		held += uint64(r.cur.plainLen)
	}
	return held
}

// The uncompressed bytes a reader holds never exceed the larger of n default
// blocks and one block, which is what keeps a stream of big blocks from costing
// n times their size. The bound is checked at every return of Read, on the
// structure and not on the heap, and it is tight: a reader that admitted one
// block more than its budget allows would break it.
func TestConcurrentReaderHeldBytesBound(t *testing.T) {
	if testing.Short() {
		t.Skip("192 MiB per cell")
	}
	const total = 192 << 20
	for _, size := range []int{256 << 10, 1 << 20, 4 << 20, 16 << 20} {
		var buf bytes.Buffer
		w, err := NewWriterSize(&buf, size, WithConcurrency(1))
		if err != nil {
			t.Fatal(err)
		}
		zeros := make([]byte, size)
		for range total / size {
			if _, err := w.Write(zeros); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		stream := buf.Bytes()

		for _, conc := range []int{2, 4, 32, 256} {
			z, err := NewReader(bytes.NewReader(stream), WithConcurrency(conc))
			if err != nil {
				t.Fatal(err)
			}
			r := z.(*reader)
			limit := max(uint64(conc)*DefaultBlockSize, uint64(size))
			var peak uint64
			var drift bool
			var n int64
			p := make([]byte, 64<<10)
			for {
				m, err := z.Read(p)
				n += int64(m)
				peak = max(peak, heldPlain(t, r, &drift))
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatalf("block %d, conc %d: %v", size, conc, err)
				}
			}
			if n != total {
				t.Fatalf("block %d, conc %d: %d bytes, want %d", size, conc, n, total)
			}
			t.Logf("block %8d, conc %3d: peak held %9d, limit %9d", size, conc, peak, limit)
			if peak > limit {
				t.Errorf("block %d, conc %d: held %d bytes, over %d", size, conc, peak, limit)
			}
		}
	}
}
