package lzo

import (
	"bytes"
	"errors"
	"io"
	"math/rand/v2"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
	"time"
)

// A source that delivers one block and then waits, as a pipe does, must not hold
// back that block: Read has it and returns it, whatever the concurrency.
func TestConcurrentReaderDoesNotWaitOnLiveSource(t *testing.T) {
	data := shapedData(3000, 11)
	stream := writeAll(t, data, 1000, 0, WithConcurrency(1))
	one := writeAll(t, data[:1000], 1000, 0, WithConcurrency(1))
	cut := len(one) - 4 // header and the first block, without the terminator

	for _, conc := range []int{1, 2, 3, 8, 0} {
		pr, pw := io.Pipe()
		release := make(chan struct{})
		go func() {
			pw.Write(stream[:cut])
			<-release
			pw.Write(stream[cut:])
			pw.Close()
		}()
		var opts []Option
		if conc > 0 {
			opts = append(opts, WithConcurrency(conc))
		}
		z, err := NewReader(pr, opts...)
		if err != nil {
			t.Fatal(err)
		}
		type result struct {
			n   int
			err error
		}
		got := make(chan result, 1)
		buf := make([]byte, 1000)
		go func() {
			n, err := io.ReadFull(z, buf)
			got <- result{n, err}
		}()
		select {
		case r := <-got:
			if r.err != nil || !bytes.Equal(buf[:r.n], data[:1000]) {
				t.Fatalf("conc %d: %d bytes, %v", conc, r.n, r.err)
			}
		case <-time.After(10 * time.Second):
			close(release)
			t.Fatalf("conc %d: Read waited on the source for a block it already had", conc)
		}
		close(release)
		rest, err := io.ReadAll(z)
		if err != nil || !bytes.Equal(rest, data[1000:]) {
			t.Fatalf("conc %d: %d more bytes, %v", conc, len(rest), err)
		}
	}
}

// A Reader consumes the stream and nothing after it, at every concurrency: what
// follows the end marker is still in the source, whether it is other data or
// the next stream of a concatenation.
func TestReaderLeavesWhatFollowsTheStream(t *testing.T) {
	a := shapedData(5000, 21)
	b := shapedData(3000, 22)
	sa := writeAll(t, a, 1000, 0, WithConcurrency(1))
	sb := writeAll(t, b, 1000, 0, WithConcurrency(1))
	trailing := shapedData(5000, 23)

	for _, conc := range []int{1, 2, 4, 32, 0} {
		var opts []Option
		if conc > 0 {
			opts = append(opts, WithConcurrency(conc))
		}
		// Trailing data of any kind.
		src := bytes.NewReader(append(append([]byte(nil), sa...), trailing...))
		z, err := NewReader(src, opts...)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := io.ReadAll(z); err != nil || !bytes.Equal(got, a) {
			t.Fatalf("conc %d: %d bytes, %v", conc, len(got), err)
		}
		if src.Len() != len(trailing) {
			t.Errorf("conc %d: %d bytes left in the source, want %d", conc, src.Len(), len(trailing))
		}
		// Two streams one after the other.
		src = bytes.NewReader(append(append([]byte(nil), sa...), sb...))
		for i, want := range [][]byte{a, b} {
			z, err := NewReader(src, opts...)
			if err != nil {
				t.Fatalf("conc %d: stream %d: %v", conc, i, err)
			}
			if got, err := io.ReadAll(z); err != nil || !bytes.Equal(got, want) {
				t.Fatalf("conc %d: stream %d: %d bytes, %v", conc, i, len(got), err)
			}
		}
		if src.Len() != 0 {
			t.Errorf("conc %d: %d bytes left after both streams", conc, src.Len())
		}
	}
}

// A source that delivers a block and then only part of the next header, then
// waits: the block is returned, and the end of the source ends the stream; the
// reader never hangs on the half header.
func TestReaderDoesNotHangOnPartialNextHeader(t *testing.T) {
	data := shapedData(2000, 12)
	stream := writeAll(t, data, 1000, 0, WithConcurrency(1))
	one := writeAll(t, data[:1000], 1000, 0, WithConcurrency(1))
	cut := len(one) - 4 // the header and the first block

	for _, extra := range []int{1, 3, 4, 7, 8} {
		for _, conc := range []int{2, 4, 0} {
			pr, pw := io.Pipe()
			release := make(chan struct{})
			go func() {
				pw.Write(stream[:cut+extra])
				<-release
				pw.Close() // the stream ends inside a block header
			}()
			var opts []Option
			if conc > 0 {
				opts = append(opts, WithConcurrency(conc))
			}
			z, err := NewReader(pr, opts...)
			if err != nil {
				t.Fatal(err)
			}
			type result struct {
				n   int
				err error
			}
			got := make(chan result, 1)
			buf := make([]byte, 1000)
			go func() {
				n, err := io.ReadFull(z, buf)
				got <- result{n, err}
			}()
			select {
			case r := <-got:
				if r.err != nil || !bytes.Equal(buf[:r.n], data[:1000]) {
					t.Fatalf("extra %d conc %d: %d bytes, %v", extra, conc, r.n, r.err)
				}
			case <-time.After(10 * time.Second):
				close(release)
				t.Fatalf("extra %d conc %d: Read hung on a partial header", extra, conc)
			}
			close(release)
			if _, err := io.ReadAll(z); !errors.Is(err, ErrHeader) {
				t.Errorf("extra %d conc %d: the cut header gave %v, want ErrHeader", extra, conc, err)
			}
		}
	}
}

// A source whose Read panics is an error of the stream, not a crash of the
// process, at every concurrency.
func TestReaderSourcePanicIsAnError(t *testing.T) {
	stream := writeAll(t, shapedData(3000, 31), 1000, 0, WithConcurrency(1))
	for _, conc := range []int{1, 2, 0} {
		var opts []Option
		if conc > 0 {
			opts = append(opts, WithConcurrency(conc))
		}
		z, err := NewReader(&panicAfter{b: stream[:len(stream)-100]}, opts...)
		if err != nil {
			t.Fatal(err)
		}
		func() {
			defer func() {
				if p := recover(); p != nil && conc != 1 {
					t.Errorf("conc %d: the panic reached the caller: %v", conc, p)
				}
			}()
			if _, err := io.ReadAll(z); err == nil {
				t.Errorf("conc %d: no error after the source panicked", conc)
			}
		}()
	}
}

// panicAfter serves b and then panics.
type panicAfter struct{ b []byte }

func (p *panicAfter) Read(q []byte) (int, error) {
	if len(p.b) == 0 {
		panic("source")
	}
	n := copy(q, p.b)
	p.b = p.b[n:]
	return n, nil
}

// What the free list keeps is bounded by the jobs, not by the biggest block seen.
func TestReaderRetentionIsBounded(t *testing.T) {
	big := make([]byte, 1<<20)
	rand.NewChaCha8([32]byte{2}).Read(big) // incompressible: stored, so comp is as large as plain
	stream := lzopHeader(t)
	for range 12 {
		stream = append(stream, block(uint32(len(big)), uint32(len(big)), big)...)
		stream = append(stream, block(1000, 1000, big[:1000])...)
	}
	stream = append(stream, endBlock...)

	for _, conc := range []int{2, 8, 32} {
		z, err := NewReader(bytes.NewReader(stream), WithConcurrency(conc))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, z); err != nil {
			t.Fatal(err)
		}
		r := z.(*reader)
		var held int
		for _, j := range r.free {
			held += cap(j.comp) + cap(j.plain)
		}
		if limit := (conc + 1) * 2 * DefaultBlockSize; held > limit {
			t.Errorf("conc %d: %d bytes retained by %d free jobs, limit %d", conc, held, len(r.free), limit)
		}
	}
}

// peakHeap runs f and returns the highest live heap sampled while it ran, above
// what was held before. The collector is made to run often, so that the dead
// blocks it has not yet freed do not pass for live ones.
func peakHeap(f func()) uint64 {
	defer debug.SetGCPercent(debug.SetGCPercent(5))
	runtime.GC()
	var base runtime.MemStats
	runtime.ReadMemStats(&base)
	stop, done := make(chan struct{}), make(chan uint64)
	go func() {
		var peak uint64
		for {
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			peak = max(peak, m.HeapAlloc)
			select {
			case <-stop:
				done <- peak
				return
			case <-time.After(200 * time.Microsecond):
			}
		}
	}()
	f()
	close(stop)
	return max(<-done, base.HeapAlloc) - base.HeapAlloc
}

// maxBlocks builds a stream of n valid 64 MiB blocks of zeros, the most a
// block can expand: about 255:1.
func maxBlocks(t testing.TB, n int) []byte {
	t.Helper()
	var buf bytes.Buffer
	z, err := NewWriterSize(&buf, maxBlockSize, WithConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	zeros := make([]byte, maxBlockSize)
	for range n {
		if _, err := z.Write(zeros); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// The peak live heap, measured and not summed from TotalAlloc, while decoding
// valid 64 MiB blocks stays a few blocks, whatever the concurrency, under a
// memory limit that a reader holding conc blocks would exceed.
func TestConcurrentReaderPeakHeapUnderLimit(t *testing.T) {
	if testing.Short() {
		t.Skip("64 MiB blocks")
	}
	stream := maxBlocks(t, 6)
	defer debug.SetMemoryLimit(debug.SetMemoryLimit(-1))
	debug.SetMemoryLimit(320 << 20)
	var serial uint64
	for _, conc := range []int{1, 4, 32} {
		var err error
		peak := peakHeap(func() {
			var z io.Reader
			if z, err = NewReader(bytes.NewReader(stream), WithConcurrency(conc)); err == nil {
				var n int64
				n, err = io.Copy(io.Discard, z)
				if err == nil && n != 6*maxBlockSize {
					t.Errorf("conc %d: %d bytes", conc, n)
				}
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("conc %2d: peak live heap %.1f MiB", conc, float64(peak)/(1<<20))
		// Measured: one block at 1 (its buffers are reused), two at more (a block
		// above maxRetained is dropped and the next one allocated while the
		// collector frees it). The bound does not grow with the concurrency.
		if conc == 4 {
			serial = peak
		}
		// The collector's timing moves the peak by a block (a block freed late is
		// still on the heap when the next one is allocated: 3 blocks were seen on a
		// loaded macOS runner); a reader that held conc blocks is 6 here, 32 asked.
		if conc == 32 && peak > serial+maxBlockSize+16<<20 {
			t.Errorf("conc 32: peak %d bytes, over the concurrency-4 peak %d plus a block and 16 MiB", peak, serial)
		}
		if limit := uint64(3*maxBlockSize + 16<<20); peak > limit {
			t.Errorf("conc %d: peak %d bytes, over %d", conc, peak, limit)
		}
	}
}

// Blocks that each claim the most a block may claim, from a payload as small as
// the ratio check allows, are refused at every concurrency without the heap
// approaching what the claims add up to.
func TestConcurrentReaderRefusesBombsUnderLimit(t *testing.T) {
	if testing.Short() {
		t.Skip("64 MiB claims")
	}
	payload := make([]byte, maxBlockSize/MaxExpansion+1)
	stream := lzopHeader(t)
	for range 40 {
		stream = append(stream, block(maxBlockSize, uint32(len(payload)), payload)...)
	}
	defer debug.SetMemoryLimit(debug.SetMemoryLimit(-1))
	debug.SetMemoryLimit(200 << 20)
	for _, conc := range []int{1, 4, 32} {
		var err error
		peak := peakHeap(func() {
			var z io.Reader
			if z, err = NewReader(bytes.NewReader(stream), WithConcurrency(conc)); err == nil {
				_, err = io.Copy(io.Discard, z)
			}
		})
		if !errors.Is(err, ErrCorrupt) {
			t.Errorf("conc %d: got %v, want ErrCorrupt", conc, err)
		}
		if limit := uint64(2*maxBlockSize + 16<<20); peak > limit {
			t.Errorf("conc %d: peak %d bytes, over %d", conc, peak, limit)
		}
	}
}

// A panic on a worker goroutine reaches the caller as an error, as it would at
// concurrency 1, instead of ending the process.
func TestReaderWorkerPanicIsAnError(t *testing.T) {
	stream := writeAll(t, shapedData(5000, 13), 1000, 0, WithConcurrency(1))
	z, err := NewReader(bytes.NewReader(stream), WithConcurrency(4))
	if err != nil {
		t.Fatal(err)
	}
	z.(*reader).beforeProcess = func() { panic("boom") }
	_, err = io.ReadAll(z)
	if !errors.Is(err, ErrCorrupt) || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("got %v, want ErrCorrupt naming the panic", err)
	}
	if _, err2 := z.Read(make([]byte, 1)); err2 != err {
		t.Fatalf("the error is not kept: %v", err2)
	}
}

func TestWriterWorkerPanicIsAnError(t *testing.T) {
	for _, conc := range []int{2, 8} {
		var buf bytes.Buffer
		z, err := NewWriterSize(&buf, 1000, WithConcurrency(conc))
		if err != nil {
			t.Fatal(err)
		}
		z.beforeEncode = func() { panic("boom") }
		_, err = z.Write(shapedData(20000, 14))
		if err == nil {
			err = z.Close()
		}
		if err == nil || !strings.Contains(err.Error(), "boom") {
			t.Fatalf("conc %d: got %v, want the panic as an error", conc, err)
		}
		if _, err := z.Write([]byte("x")); err == nil {
			t.Fatalf("conc %d: Write after the failure succeeded", conc)
		}
	}
}

// waitDone waits until the oldest queued block has been compressed.
func waitDone(t *testing.T, z *Writer) {
	t.Helper()
	select {
	case <-z.queue[0].done:
	case <-time.After(10 * time.Second):
		t.Fatal("a block was never compressed")
	}
}

// A completed block is written to the destination by the next Write, without
// waiting for the queue to fill or for Close.
func TestConcurrentWriterEmitsCompletedBlocks(t *testing.T) {
	for _, conc := range []int{2, 4, 32, 256} {
		var buf bytes.Buffer
		z, err := NewWriterSize(&buf, 1000, WithConcurrency(conc))
		if err != nil {
			t.Fatal(err)
		}
		data := shapedData(1000*(min(conc, 5)+1), 15)
		if _, err := z.Write(data[:1000]); err != nil {
			t.Fatal(err)
		}
		waitDone(t, z)
		header := buf.Len()
		if _, err := z.Write(data[1000:1001]); err != nil {
			t.Fatal(err)
		}
		if buf.Len() <= header {
			t.Fatalf("conc %d: a finished block stayed in the queue (%d bytes written)", conc, buf.Len())
		}
		if _, err := z.Write(data[1001:]); err != nil {
			t.Fatal(err)
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(buf.Bytes(), writeAll(t, data, 1000, 0, WithConcurrency(1))) {
			t.Fatalf("conc %d: stream differs from the serial one", conc)
		}
	}
}

// Flush puts every byte written so far in the destination, as a valid stream
// prefix, and the stream still reads back whole.
func TestWriterFlush(t *testing.T) {
	data := shapedData(7500, 16)
	for _, conc := range []int{1, 2, 4, 32, 256} {
		var buf bytes.Buffer
		z, err := NewWriterSize(&buf, 1000, WithConcurrency(conc))
		if err != nil {
			t.Fatal(err)
		}
		if err := z.Flush(); err != nil {
			t.Fatal(err)
		}
		header := buf.Len()
		if header == 0 {
			t.Fatalf("conc %d: Flush before any Write wrote no header", conc)
		}
		if err := z.Flush(); err != nil || buf.Len() != header {
			t.Fatalf("conc %d: second Flush: %d bytes, %v", conc, buf.Len(), err)
		}
		for _, cut := range []int{2500, 4000, 7500} {
			start := map[int]int{2500: 0, 4000: 2500, 7500: 4000}[cut]
			if _, err := z.Write(data[start:cut]); err != nil {
				t.Fatal(err)
			}
			if err := z.Flush(); err != nil {
				t.Fatal(err)
			}
			// Everything written is in the destination: close a copy of it.
			prefix := append(append([]byte(nil), buf.Bytes()...), endBlock...)
			got, err := readConc(prefix, 2)
			if err != nil || !bytes.Equal(got, data[:cut]) {
				t.Fatalf("conc %d, flushed at %d: read %d bytes, %v", conc, cut, len(got), err)
			}
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		if err := z.Flush(); !errors.Is(err, ErrClosed) {
			t.Fatalf("conc %d: Flush after Close: %v", conc, err)
		}
		got, err := readConc(buf.Bytes(), 4)
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("conc %d: %d bytes, %v", conc, len(got), err)
		}
	}
}

// Flush reports a failing destination, and keeps reporting it.
func TestWriterFlushFailures(t *testing.T) {
	for _, conc := range []int{1, 2, 4} {
		for at := 0; at < 6; at++ {
			w := &failAfter{n: at}
			z, err := NewWriterSize(w, 100, WithConcurrency(conc))
			if err != nil {
				t.Fatal(err)
			}
			var failed error
			if _, err := z.Write(shapedData(250, 17)); err != nil {
				failed = err
			}
			if err := z.Flush(); err != nil {
				failed = err
			}
			if failed == nil {
				continue
			}
			if !errors.Is(failed, errBoom) {
				t.Fatalf("conc %d, fail at %d: %v", conc, at, failed)
			}
			if err := z.Flush(); !errors.Is(err, errBoom) {
				t.Fatalf("conc %d, fail at %d: second Flush: %v", conc, at, err)
			}
		}
	}
}

// Flush as the first call writes the header, and reports it failing.
func TestWriterFlushHeaderFailure(t *testing.T) {
	for _, conc := range []int{1, 4} {
		z := NewWriter(&failAfter{}, WithConcurrency(conc))
		if err := z.Flush(); !errors.Is(err, errBoom) {
			t.Fatalf("conc %d: %v", conc, err)
		}
	}
}

// A destination that fails while the finished blocks are written out by Write
// stops the stream there.
func TestConcurrentWriterWriteDrainFailure(t *testing.T) {
	w := &failAfter{n: 1} // the header, then nothing
	z, err := NewWriterSize(w, 100, WithConcurrency(4))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := z.Write(shapedData(100, 18)); err != nil {
		t.Fatal(err)
	}
	waitDone(t, z)
	if _, err := z.Write([]byte("x")); !errors.Is(err, errBoom) {
		t.Fatalf("got %v, want the destination's error", err)
	}
}
