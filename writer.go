package lzo

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/go-simd/adler32"
)

// DefaultBlockSize is the uncompressed block size [NewWriter] uses: 256 KiB,
// the size lzop(1) uses unless told otherwise.
const DefaultBlockSize = 256 << 10

// ErrBlockSize reports a block size that is not in 1..64 MiB, the range this
// package's reader accepts. lzop(1) itself refuses blocks above 256 KiB, so use
// [DefaultBlockSize] or less for streams that lzop must read.
var ErrBlockSize = errors.New("lzo: block size out of range")

// ErrClosed reports a Write to a [Writer] that has been closed.
var ErrClosed = errors.New("lzo: write to closed Writer")

// Writer writes an lzop (.lzo) stream. Create one with [NewWriter] or
// [NewWriterSize], Write the data, and Close it to write the final block and
// the end-of-stream marker; Close does not close the underlying writer.
type Writer struct {
	w       io.Writer
	size    int
	buf     []byte // pending uncompressed bytes, at most size
	comp    []byte
	started bool
	closed  bool
	err     error

	// Concurrent mode (conc > 1): cur accumulates the next block, queue holds
	// the blocks being compressed, oldest first, and free the recycled jobs.
	conc  int
	cur   *wjob
	queue []*wjob
	free  []*wjob

	// beforeEncode, set by tests only, runs on the worker goroutine.
	beforeEncode func()
}

// wjob is one block on its way through the concurrent writer.
type wjob struct {
	plain   []byte
	comp    []byte
	payload []byte // comp, or plain when the block did not shrink
	hdr     [12]byte
	err     error // a panic of the worker, reported when the block is written out
	done    chan struct{}
}

// NewWriter returns a Writer producing an lzop stream with blocks of
// [DefaultBlockSize]. Nothing is written to w until the first Write or Close.
// Blocks are compressed concurrently; see [WithConcurrency].
func NewWriter(w io.Writer, opts ...Option) *Writer {
	z, _ := NewWriterSize(w, DefaultBlockSize, opts...)
	return z
}

// NewWriterSize is [NewWriter] with a chosen uncompressed block size, which
// must lie in 1..64 MiB, else the error is [ErrBlockSize].
func NewWriterSize(w io.Writer, blockSize int, opts ...Option) (*Writer, error) {
	if blockSize < 1 || blockSize > maxBlockSize {
		return nil, fmt.Errorf("%w: %d", ErrBlockSize, blockSize)
	}
	return &Writer{w: w, size: blockSize, conc: resolve(opts).concurrency}, nil
}

// The header this writer emits, field by field. Values were taken from the
// header of a stream written by lzop 1.04 with no option, inspected as a black
// box: version 0x1040, library version 0x20a0, version needed 0x0940, method 1
// (LZO1X_1), level 5 (what lzop writes by default). The flags are ours:
// 0x03000001 (Unix, Adler-32 of each block's uncompressed data; lzop adds a
// name/mode/mtime for a file, which a stream has no use for), mode 0, mtime 0,
// no name.
const (
	hdrVersion       = 0x1040
	hdrLibVersion    = 0x20a0
	hdrVersionNeeded = 0x0940
	hdrMethod        = 1
	hdrLevel         = 5
	hdrFlags         = 0x03000000 | fAdler32D
)

func (z *Writer) writeHeader() error {
	const fields = 25 // everything between the magic and the checksum
	var h [len(magic) + fields + 4]byte
	copy(h[:], magic[:])
	b := h[len(magic) : len(magic)+fields]
	binary.BigEndian.PutUint16(b[0:], hdrVersion)
	binary.BigEndian.PutUint16(b[2:], hdrLibVersion)
	binary.BigEndian.PutUint16(b[4:], hdrVersionNeeded)
	b[6] = hdrMethod
	b[7] = hdrLevel
	binary.BigEndian.PutUint32(b[8:], hdrFlags)
	// mode, mtime low, mtime high (12 bytes) and the name length (1) stay zero.
	binary.BigEndian.PutUint32(h[len(magic)+fields:], adler32.Checksum(b))
	_, err := z.w.Write(h[:])
	return err
}

// Write buffers p and writes every complete block. It returns len(p) and a nil
// error unless the underlying writer failed, after which every call returns
// that error.
func (z *Writer) Write(p []byte) (int, error) {
	if z.closed {
		return 0, ErrClosed
	}
	if z.err != nil {
		return 0, z.err
	}
	if !z.started {
		z.started = true
		if z.err = z.writeHeader(); z.err != nil {
			return 0, z.err
		}
	}
	if z.conc > 1 {
		return z.writeConcurrent(p)
	}
	total := 0
	for len(p) > 0 {
		room := z.size - len(z.buf)
		if room > len(p) {
			room = len(p)
		}
		if len(z.buf) == 0 && room == z.size {
			// A whole block available: compress it straight from p.
			if z.err = z.block(p[:room]); z.err != nil {
				return total, z.err
			}
		} else {
			z.buf = append(z.buf, p[:room]...)
			if len(z.buf) == z.size {
				if z.err = z.block(z.buf); z.err != nil {
					return total, z.err
				}
				z.buf = z.buf[:0]
			}
		}
		total += room
		p = p[room:]
	}
	return total, nil
}

// Close writes the last partial block and the end-of-stream marker. A second
// Close writes nothing and returns the error of the first, nil if it succeeded.
func (z *Writer) Close() error {
	if z.closed {
		return z.err
	}
	z.closed = true
	if z.err != nil {
		return z.err
	}
	if !z.started {
		z.started = true
		if z.err = z.writeHeader(); z.err != nil {
			return z.err
		}
	}
	if z.conc > 1 {
		if z.err = z.flushConcurrent(); z.err != nil {
			return z.err
		}
	} else if len(z.buf) > 0 {
		if z.err = z.block(z.buf); z.err != nil {
			return z.err
		}
		z.buf = nil
	}
	_, z.err = z.w.Write([]byte{0, 0, 0, 0})
	return z.err
}

// encode compresses plain into comp's storage and returns the block header
// (both lengths and the Adler-32 of the data), the payload and the storage to
// reuse. A block that does not shrink is stored, which the reader recognises by
// the two lengths being equal.
func encode(comp, plain []byte) (h [12]byte, payload, storage []byte) {
	storage = Compress(comp[:0], plain)
	payload = storage
	if len(payload) >= len(plain) {
		payload = plain
	}
	binary.BigEndian.PutUint32(h[0:], uint32(len(plain)))
	binary.BigEndian.PutUint32(h[4:], uint32(len(payload)))
	binary.BigEndian.PutUint32(h[8:], adler32.Checksum(plain))
	return h, payload, storage
}

// block writes one block: both lengths, the Adler-32 of the data, the payload.
func (z *Writer) block(plain []byte) error {
	var h [12]byte
	var payload []byte
	h, payload, z.comp = encode(z.comp, plain)
	if _, err := z.w.Write(h[:]); err != nil {
		return err
	}
	_, err := z.w.Write(payload)
	return err
}

// writeConcurrent is Write for conc > 1. The bytes are copied into the job's
// own buffer because the caller may reuse p as soon as Write returns.
func (z *Writer) writeConcurrent(p []byte) (int, error) {
	total := 0
	// Blocks that finished since the last call go out now.
	if z.err = z.drainDone(); z.err != nil {
		return 0, z.err
	}
	for len(p) > 0 {
		if z.cur == nil {
			z.cur = z.getJob()
		}
		n := min(z.size-len(z.cur.plain), len(p))
		z.cur.plain = append(z.cur.plain, p[:n]...)
		total += n
		p = p[n:]
		if len(z.cur.plain) == z.size {
			if z.err = z.submit(); z.err != nil {
				return total, z.err
			}
		}
	}
	return total, nil
}

func (z *Writer) getJob() *wjob {
	if n := len(z.free); n > 0 {
		j := z.free[n-1]
		z.free = z.free[:n-1]
		return j
	}
	// The buffer grows with the data actually written: a 64 MiB block size
	// must not cost 64 MiB per job for a stream of ten bytes.
	return &wjob{plain: make([]byte, 0, min(z.size, 64<<10))}
}

// submit starts compressing the current block. When conc blocks are already in
// flight it first writes out the oldest, which bounds the memory held.
func (z *Writer) submit() error {
	j := z.cur
	z.cur = nil
	for len(z.queue) >= z.conc {
		if err := z.drain(); err != nil {
			return err
		}
	}
	j.done = make(chan struct{})
	z.queue = append(z.queue, j)
	go z.encodeJob(j)
	return nil
}

// encodeJob is encode on a worker goroutine. A panic there would end the whole
// process instead of reaching the caller as it does at concurrency 1, so it
// becomes the block's error, reported when the block is written out. (A fault of
// the runtime itself, such as a bad memory access in an assembly kernel, is
// fatal and cannot be recovered.)
func (z *Writer) encodeJob(j *wjob) {
	defer close(j.done)
	defer func() {
		if p := recover(); p != nil {
			j.err = fmt.Errorf("lzo: panic while compressing a block: %v", p)
		}
	}()
	if z.beforeEncode != nil {
		z.beforeEncode()
	}
	j.hdr, j.payload, j.comp = encode(j.comp, j.plain)
}

// drainDone writes, in order, the oldest blocks that have already been
// compressed, without waiting for the others, so that a block is on its way to
// the destination as soon as it is ready and not when the queue is full.
func (z *Writer) drainDone() error {
	for len(z.queue) > 0 {
		select {
		case <-z.queue[0].done:
			if err := z.drain(); err != nil {
				return err
			}
		default:
			return nil
		}
	}
	return nil
}

// Flush writes every pending byte as a block, then every block still being
// compressed, so that the destination holds all that was written so far. A block
// cut early is shorter than the block size: Flush trades a little compression
// for latency, and a stream flushed anywhere but at a block boundary is a
// different, equally valid, lzop stream.
func (z *Writer) Flush() error {
	if z.closed {
		return ErrClosed
	}
	if z.err != nil {
		return z.err
	}
	if !z.started {
		z.started = true
		if z.err = z.writeHeader(); z.err != nil {
			return z.err
		}
	}
	if z.conc > 1 {
		z.err = z.flushConcurrent()
		return z.err
	}
	if len(z.buf) > 0 {
		z.err = z.block(z.buf)
		z.buf = z.buf[:0]
	}
	return z.err
}

// flushConcurrent submits the partial block and writes out the whole queue.
func (z *Writer) flushConcurrent() error {
	if z.cur != nil && len(z.cur.plain) > 0 {
		if err := z.submit(); err != nil {
			return err
		}
	}
	for len(z.queue) > 0 {
		if err := z.drain(); err != nil {
			return err
		}
	}
	return nil
}

// drain waits for the oldest block and writes it. The goroutines still running
// on an error finish by themselves; none waits for a reader that left.
func (z *Writer) drain() error {
	j := z.queue[0]
	copy(z.queue, z.queue[1:])
	z.queue = z.queue[:len(z.queue)-1]
	<-j.done
	err := j.err
	if err == nil {
		_, err = z.w.Write(j.hdr[:])
	}
	if err == nil {
		_, err = z.w.Write(j.payload)
	}
	j.err = nil
	j.plain, j.payload = j.plain[:0], nil
	z.free = append(z.free, j)
	return err
}
