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
}

// NewWriter returns a Writer producing an lzop stream with blocks of
// [DefaultBlockSize]. Nothing is written to w until the first Write or Close.
func NewWriter(w io.Writer) *Writer {
	z, _ := NewWriterSize(w, DefaultBlockSize)
	return z
}

// NewWriterSize is [NewWriter] with a chosen uncompressed block size, which
// must lie in 1..64 MiB, else the error is [ErrBlockSize].
func NewWriterSize(w io.Writer, blockSize int) (*Writer, error) {
	if blockSize < 1 || blockSize > maxBlockSize {
		return nil, fmt.Errorf("%w: %d", ErrBlockSize, blockSize)
	}
	return &Writer{w: w, size: blockSize}, nil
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
	if len(z.buf) > 0 {
		if z.err = z.block(z.buf); z.err != nil {
			return z.err
		}
		z.buf = nil
	}
	_, z.err = z.w.Write([]byte{0, 0, 0, 0})
	return z.err
}

// block writes one block: both lengths, the Adler-32 of the data, the payload.
// A block that does not shrink is stored, which the reader recognises by the
// two lengths being equal.
func (z *Writer) block(plain []byte) error {
	z.comp = Compress(z.comp[:0], plain)
	payload := z.comp
	if len(payload) >= len(plain) {
		payload = plain
	}
	var h [12]byte
	binary.BigEndian.PutUint32(h[0:], uint32(len(plain)))
	binary.BigEndian.PutUint32(h[4:], uint32(len(payload)))
	binary.BigEndian.PutUint32(h[8:], adler32.Checksum(plain))
	if _, err := z.w.Write(h[:]); err != nil {
		return err
	}
	_, err := z.w.Write(payload)
	return err
}
