package lzo

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"

	"github.com/go-simd/adler32"
)

// Container-level errors. Each is distinguishable with [errors.Is] so a caller
// can tell "this is not an lzop file" from "this is one, and I cannot read it".
var (
	// ErrMagic reports a stream that does not begin with the lzop magic.
	ErrMagic = errors.New("lzo: not an lzop stream")

	// ErrHeader reports a malformed or unreadable lzop header or block header.
	ErrHeader = errors.New("lzo: malformed lzop stream")

	// ErrChecksum reports a header or block checksum that does not match.
	ErrChecksum = errors.New("lzo: lzop checksum mismatch")

	// ErrUnsupported reports a well-formed lzop stream this package declines to
	// decode: an unknown compression method, a delta filter, an extra-field
	// header block, or a stream that demands a newer lzop than 1.04.
	ErrUnsupported = errors.New("lzo: unsupported lzop stream")
)

// The nine-byte lzop magic.
var magic = [9]byte{0x89, 0x4c, 0x5a, 0x4f, 0x00, 0x0d, 0x0a, 0x1a, 0x0a}

// Header flag bits. Only the ones that change how the stream is parsed are
// named; the rest (F_STDIN, F_STDOUT, the OS and character-set bytes) are
// provenance metadata that a decoder does not act on.
//
// Note in particular that the filter flag is 0x0800 and 0x0040 is the
// extra-field flag. Both were confirmed against real lzop output: `lzop
// --filter=1` sets 0x0800 and writes one u32 after the flags.
const (
	fAdler32D      = 0x00000001 // Adler-32 of each block's uncompressed data
	fAdler32C      = 0x00000002 // Adler-32 of each block's compressed data
	fCRC32D        = 0x00000100 // CRC-32 of each block's uncompressed data
	fCRC32C        = 0x00000200 // CRC-32 of each block's compressed data
	fHExtraField   = 0x00000040 // a header extra field follows the header
	fHFilter       = 0x00000800 // a u32 filter id sits between flags and mode
	fHCRC32        = 0x00001000 // the header checksum is CRC-32, not Adler-32
	fVersionFields = 0x0940     // versions below this lack three header fields
)

// maxLzopVersion is lzop 1.04, the newest release of the tool. A stream whose
// versionNeeded exceeds it was written against a format revision that did not
// exist when this package was written, so its layout cannot be assumed.
const maxLzopVersion = 0x1040

// maxBlockSize caps a block's claimed uncompressed length. lzop's own maximum
// is 64 MiB; the cap keeps a hostile four-byte length from becoming a 4 GiB
// allocation.
const maxBlockSize = 64 << 20

// NewReader returns an [io.Reader] yielding the uncompressed contents of the
// lzop (.lzo) stream in r.
//
// The file header is read and verified before NewReader returns, so a stream
// that is not lzop, or is lzop this package declines to decode, is reported
// here rather than on the first Read. Block and header checksums are verified
// whenever the stream carries them; a mismatch is reported as [ErrChecksum].
//
// lzop stores its own integers big-endian, and its blocks each carry both
// lengths, so a block whose compressed length equals its uncompressed length is
// stored verbatim rather than compressed — which is what lzop does with
// incompressible input. Such blocks are passed through, not handed to the
// LZO1X decoder.
//
// Blocks are decoded concurrently, in order and with every checksum verified;
// see [WithConcurrency]. The reader then reads up to that many blocks ahead,
// each on a goroutine that ends by itself, so a reader abandoned half-way leaks
// nothing but a read the source has not returned from. It reads exactly the
// bytes of the stream, never past the end marker, at every concurrency.
//
// Ownership of r: while the reader is in use, and between two calls to Read at
// a concurrency above 1, r belongs to the reader, which may be reading ahead on
// its own goroutine; the caller must not touch it. When Read has returned an
// error, including io.EOF, no read of r is in flight and none is started
// again, so r is the caller's: at a concurrency above 1 the Read that returns a
// block's error first waits for the read that was under way, so that error
// is returned after the source has answered it, so a block error is withheld
// until the read in flight returns. After a decode or checksum error at such a
// concurrency the position of r is unspecified: it varies from run to run and
// may fall between a block header and its payload. Only at concurrency 1, and
// for an error of the source itself, is it where a sequential reader leaves it.
func NewReader(r io.Reader, opts ...Option) (io.Reader, error) {
	z := &reader{r: r, conc: resolve(opts).concurrency}
	if err := z.readHeader(); err != nil {
		return nil, err
	}
	return z, nil
}

// rjob is one block on its way through the reader: read serially from the
// source, then checked and decoded, possibly on another goroutine.
type rjob struct {
	comp     []byte // the payload as read
	plain    []byte // scratch for the decompressed bytes
	out      []byte // the block's bytes: a view of plain or of comp
	plainLen uint32
	compLen  uint32
	sums     [4]uint32 // data Adler-32, data CRC-32, compressed Adler-32, compressed CRC-32
	err      error
	done     chan struct{}
}

type reader struct {
	r     io.Reader
	flags uint32 // fixed once the header is read, so jobs may read it freely
	conc  int

	// observe, set by tests only, sees every compressed block with its output.
	observe func(comp, plain []byte)
	// beforeProcess, set by tests only, runs on the worker goroutine.
	beforeProcess func()

	cur   *rjob  // the job whose output is being handed out
	block []byte // the current block's bytes: a view of cur.out
	off   int    // how much of block has been handed out
	err   error

	// Concurrent mode (conc > 1): queue holds the blocks being decoded, oldest
	// first; free holds recycled jobs; readErr is the error, io.EOF included,
	// that ended reading the source, delivered once the queue is empty.
	queue    []*rjob
	free     []*rjob
	pending  *rjob  // a block whose header is read but whose payload waits for budget
	inflight uint64 // uncompressed bytes claimed by the blocks in queue
	readErr  error

	// A read of the source is made on its own goroutine, so that the caller can
	// be handed a block that is already decoded while the source is slow:
	// rdone is non-nil while one runs, rj is the job it fills, rhdr says
	// whether it reads the header or the payload, and rres is its result,
	// valid once rdone is closed. Only that goroutine touches the source.
	rdone chan struct{}
	rj    *rjob
	rhdr  bool
	rres  error

	// Observed while reading, for tests that have to prove a corpus reaches
	// the paths it claims to.
	blocks int
	stored int
}

func (z *reader) Read(p []byte) (int, error) {
	// The error is checked before the buffer, not after: a block that failed
	// its checksum must not still be readable.
	if z.err != nil {
		return 0, z.err
	}
	if z.off >= len(z.block) {
		if err := z.advance(); err != nil {
			z.err = err
			z.block, z.off = nil, 0
			return 0, err
		}
	}
	n := copy(p, z.block[z.off:])
	z.off += n
	return n, nil
}

// readFull fills buf, turning a short read into ErrHeader. An lzop stream ends
// with an explicit zero-length block, so end of file anywhere else is
// truncation, not termination.
func (z *reader) readFull(buf []byte, what string) error {
	if _, err := io.ReadFull(z.r, buf); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return fmt.Errorf("%w: reading %s: %w", ErrHeader, what, err)
	}
	return nil
}

// hdr accumulates the header bytes that the header checksum covers.
type hdr struct {
	z   *reader
	buf []byte
	err error
}

// take appends the next n header bytes to the checksummed region and returns
// them. After the first failure it is a no-op returning zeros, so the header
// can be parsed straight through and checked once at the end.
func (h *hdr) take(n int, what string) []byte {
	if h.err != nil {
		return make([]byte, n)
	}
	off := len(h.buf)
	h.buf = append(h.buf, make([]byte, n)...)
	if err := h.z.readFull(h.buf[off:], what); err != nil {
		h.err = err
		h.buf = h.buf[:off]
		return make([]byte, n)
	}
	return h.buf[off:]
}

func (h *hdr) u8(what string) uint8   { return h.take(1, what)[0] }
func (h *hdr) u16(what string) uint16 { return binary.BigEndian.Uint16(h.take(2, what)) }
func (h *hdr) u32(what string) uint32 { return binary.BigEndian.Uint32(h.take(4, what)) }

func (z *reader) readHeader() error {
	var m [len(magic)]byte
	if err := z.readFull(m[:], "magic"); err != nil {
		return err
	}
	if m != magic {
		return fmt.Errorf("%w: magic is % x, want % x", ErrMagic, m[:], magic[:])
	}

	// Everything from here to the header checksum is big-endian, and every byte
	// of it feeds the checksum.
	h := &hdr{z: z}
	version := h.u16("version")
	h.u16("library version")
	versionNeeded := uint16(0)
	if version >= fVersionFields {
		versionNeeded = h.u16("version needed")
	}
	method := h.u8("method")
	if version >= fVersionFields {
		h.u8("level")
	}
	flags := h.u32("flags")
	if flags&fHFilter != 0 {
		h.u32("filter")
	}
	h.u32("mode")
	h.u32("mtime low")
	if version >= fVersionFields {
		h.u32("mtime high")
	}
	nameLen := h.u8("name length")
	h.take(int(nameLen), "name")
	if h.err != nil {
		return h.err
	}

	var stored [4]byte
	if err := z.readFull(stored[:], "header checksum"); err != nil {
		return err
	}
	want := binary.BigEndian.Uint32(stored[:])
	got := adler32.Checksum(h.buf)
	kind := "Adler-32"
	if flags&fHCRC32 != 0 {
		got = crc32.ChecksumIEEE(h.buf)
		kind = "CRC-32"
	}
	if got != want {
		return fmt.Errorf("%w: header %s is %#08x, want %#08x", ErrChecksum, kind, got, want)
	}

	// Only now that the header is known intact is it worth judging it.
	if versionNeeded > maxLzopVersion {
		return fmt.Errorf("%w: needs lzop %#04x, this decoder knows up to %#04x",
			ErrUnsupported, versionNeeded, maxLzopVersion)
	}
	switch method {
	case 1, 2, 3: // LZO1X_1, LZO1X_1_15, LZO1X_999 — one bytestream, one decoder.
	default:
		return fmt.Errorf("%w: compression method %d is not LZO1X", ErrUnsupported, method)
	}
	if flags&fHFilter != 0 {
		return fmt.Errorf("%w: stream uses a delta filter", ErrUnsupported)
	}
	if flags&fHExtraField != 0 {
		return fmt.Errorf("%w: stream carries a header extra field", ErrUnsupported)
	}

	z.flags = flags
	return nil
}

// optionalSum reads a four-byte checksum if the given flag is set.
func (z *reader) optionalSum(flag uint32, what string) (uint32, bool, error) {
	if z.flags&flag == 0 {
		return 0, false, nil
	}
	var b [4]byte
	if err := z.readFull(b[:], what); err != nil {
		return 0, false, err
	}
	return binary.BigEndian.Uint32(b[:]), true, nil
}

func verify(data []byte, sum uint32, present bool, f func([]byte) uint32, what string) error {
	if !present {
		return nil
	}
	if got := f(data); got != sum {
		return fmt.Errorf("%w: %s is %#08x, want %#08x", ErrChecksum, what, got, sum)
	}
	return nil
}

// advance makes the next block readable, or returns the error that ends the
// stream, io.EOF at its regular end.
func (z *reader) advance() error {
	if z.conc > 1 {
		return z.nextConcurrent()
	}
	j := z.cur
	if j == nil {
		j = new(rjob)
		z.cur = j
	}
	if err := z.nextBlock(j); err != nil {
		return err
	}
	// The block header is attacker-written: compLen can claim 64 MiB for a
	// stream that ends right after it. The payload buffer therefore grows as
	// bytes actually arrive instead of being sized by the claim.
	if err := z.readPayload(j, int(j.compLen)); err != nil {
		return err
	}
	if j.err = z.process(j); j.err != nil {
		return j.err
	}
	z.consume(j)
	return nil
}

// maxRetained is the largest buffer a concurrent reader keeps for reuse; a
// bigger one is dropped, so that a few huge blocks cannot leave every job
// holding 64 MiB for the rest of the stream.
const maxRetained = DefaultBlockSize

// recycle returns a finished job to the free list.
func (z *reader) recycle(j *rjob) {
	if cap(j.comp) > maxRetained {
		j.comp = nil
	}
	if cap(j.plain) > maxRetained {
		j.plain = nil
	}
	j.out, j.err = nil, nil
	z.free = append(z.free, j)
}

// nextConcurrent keeps blocks in flight, up to conc of them and up to conc
// default-sized blocks of uncompressed data, and hands out the oldest. The second
// limit is what keeps a stream of blocks that each claim 64 MiB from costing
// conc times 64 MiB; one block is always admitted, whatever its size. It stops
// reading ahead as soon as the oldest block is already decoded, so a source that
// delivers slowly is not waited on more than necessary.
func (z *reader) nextConcurrent() error {
	if z.cur != nil {
		z.recycle(z.cur)
		z.cur = nil
		// The previous output must not outlive the next block's decoding.
		z.block, z.off = nil, 0
	}
	budget := uint64(z.conc) * DefaultBlockSize
fill:
	for z.readErr == nil && len(z.queue) < z.conc {
		if z.rdone != nil {
			// A read is under way. Wait for it only when there is nothing to
			// hand out: once the oldest block is decoded it is returned, and
			// the read goes on without it.
			if len(z.queue) == 0 {
				<-z.rdone
			} else {
				select {
				case <-z.rdone:
				case <-z.queue[0].done:
					break fill
				}
			}
			z.collect()
			continue
		}
		if len(z.queue) > 0 {
			select {
			case <-z.queue[0].done:
				break fill
			default:
			}
		}
		if z.pending == nil {
			if n := len(z.free); n > 0 {
				z.pending, z.free = z.free[n-1], z.free[:n-1]
			} else {
				z.pending = new(rjob)
			}
			z.startRead(z.pending, true)
			continue
		}
		if len(z.queue) > 0 && z.inflight+uint64(z.pending.plainLen) > budget {
			break
		}
		z.startRead(z.pending, false)
	}
	if len(z.queue) == 0 {
		return z.readErr
	}
	j := z.queue[0]
	copy(z.queue, z.queue[1:])
	z.queue = z.queue[:len(z.queue)-1]
	z.inflight -= uint64(j.plainLen)
	<-j.done
	if j.err != nil {
		// Once an error is returned nothing of the reader touches the source
		// again: the read under way, for a later block, is waited for here.
		z.settle()
		return j.err
	}
	z.cur = j
	z.consume(j)
	return nil
}

// settle waits for the read under way, if any, and drops its result. It is
// what makes the source the caller's again when Read returns an error: no read
// is in flight and none is started after it.
func (z *reader) settle() {
	if z.rdone == nil {
		return
	}
	<-z.rdone
	z.rdone, z.rj, z.pending = nil, nil, nil
}

// run is process on a worker goroutine. A panic there would end the whole
// process instead of reaching the caller as it does at concurrency 1, so it is
// turned into the block's error. (A fault of the runtime itself, such as a bad
// memory access in an assembly kernel, is fatal and cannot be recovered.)
func (z *reader) run(j *rjob) {
	defer close(j.done)
	defer func() {
		if p := recover(); p != nil {
			j.out = nil
			j.err = fmt.Errorf("%w: panic while decoding a block: %v", ErrCorrupt, p)
		}
	}()
	if z.beforeProcess != nil {
		z.beforeProcess()
	}
	j.err = z.process(j)
}

// startRead reads the header or the payload of j from the source on a
// goroutine. Exactly the bytes of the block are read, so the source is left at
// the end marker. A panic of the source's Read comes back as the error, as it
// cannot reach the caller from here.
func (z *reader) startRead(j *rjob, header bool) {
	done := make(chan struct{})
	z.rdone, z.rj, z.rhdr = done, j, header
	go func() {
		defer close(done)
		defer func() {
			if p := recover(); p != nil {
				z.rres = fmt.Errorf("lzo: panic while reading the source: %v", p)
			}
		}()
		if header {
			z.rres = z.nextBlock(j)
		} else {
			z.rres = z.readPayload(j, int(j.compLen))
		}
	}()
}

// collect takes the result of the read that has finished: a failure ends the
// reading, a header leaves its job pending, a payload starts the job.
func (z *reader) collect() {
	j := z.rj
	z.rdone, z.rj = nil, nil
	if z.readErr = z.rres; z.readErr != nil {
		z.recycle(j)
		z.pending = nil
		return
	}
	if z.rhdr {
		return
	}
	z.pending = nil
	z.inflight += uint64(j.plainLen)
	j.done = make(chan struct{})
	z.queue = append(z.queue, j)
	go z.run(j)
}

// consume makes a block that has passed everything readable.
func (z *reader) consume(j *rjob) {
	if j.compLen == j.plainLen {
		z.stored++
	} else if z.observe != nil {
		z.observe(j.comp, j.plain)
	}
	z.block = j.out
	z.off = 0
	z.blocks++
}

// nextBlock reads one block's lengths and checksums from the source into
// j, validating the lengths; the payload stays unread. It returns io.EOF at the
// end-of-stream marker.
func (z *reader) nextBlock(j *rjob) error {
	var b [4]byte
	if err := z.readFull(b[:], "block uncompressed length"); err != nil {
		return err
	}
	plainLen := binary.BigEndian.Uint32(b[:])
	if plainLen == 0 {
		// The zero length is the end of the stream, not a zero-length block.
		return io.EOF
	}
	if plainLen > maxBlockSize {
		return fmt.Errorf("%w: block claims %d uncompressed bytes, over the %d-byte limit",
			ErrHeader, plainLen, maxBlockSize)
	}
	if err := z.readFull(b[:], "block compressed length"); err != nil {
		return err
	}
	compLen := binary.BigEndian.Uint32(b[:])
	if compLen == 0 || compLen > plainLen {
		return fmt.Errorf("%w: block of %d uncompressed bytes claims %d compressed bytes",
			ErrHeader, plainLen, compLen)
	}
	// Compression cannot exceed MaxExpansion:1, so a block claiming more is
	// refused before any buffer is sized from it.
	if uint64(plainLen) > MaxExpansion*uint64(compLen) {
		return fmt.Errorf("%w: %d compressed bytes cannot produce the %d uncompressed bytes claimed (at most %dx)",
			ErrHeader, compLen, plainLen, MaxExpansion)
	}

	for i, f := range [...]struct {
		flag uint32
		what string
	}{
		{fAdler32D, "block data Adler-32"},
		{fCRC32D, "block data CRC-32"},
		{fAdler32C, "compressed data Adler-32"},
		{fCRC32C, "compressed data CRC-32"},
	} {
		var err error
		if j.sums[i], _, err = z.optionalSum(f.flag, f.what); err != nil {
			return err
		}
	}
	j.plainLen, j.compLen = plainLen, compLen
	return nil
}

// process checks and decodes a block already read. It touches only j and the
// fixed flags, so any number of jobs may run it at once. Only a block that
// passes everything gets an out; the checks are those of the serial reader.
func (z *reader) process(j *rjob) error {
	if err := verify(j.comp, j.sums[2], z.flags&fAdler32C != 0, adler32.Checksum, "compressed data Adler-32"); err != nil {
		return err
	}
	if err := verify(j.comp, j.sums[3], z.flags&fCRC32C != 0, crc32.ChecksumIEEE, "compressed data CRC-32"); err != nil {
		return err
	}

	var plain []byte
	if j.compLen == j.plainLen {
		// Stored, not compressed. lzop falls back to this whenever LZO1X would
		// make the block bigger, which incompressible input always does. A
		// decoder that hands these to the LZO1X decoder fails on random data.
		plain = j.comp
	} else {
		j.plain = grow(j.plain, int(j.plainLen))
		if err := decodeExact(j.plain, j.comp); err != nil {
			return err
		}
		plain = j.plain
	}

	if err := verify(plain, j.sums[0], z.flags&fAdler32D != 0, adler32.Checksum, "block data Adler-32"); err != nil {
		return err
	}
	if err := verify(plain, j.sums[1], z.flags&fCRC32D != 0, crc32.ChecksumIEEE, "block data CRC-32"); err != nil {
		return err
	}
	j.out = plain
	return nil
}

// readPayload reads exactly n bytes into j.comp. The buffer is reused across
// blocks and, when it has to grow, grows by at most doubling per chunk read, so
// the memory held is proportional to the bytes the stream really delivered,
// never to the length a block header claimed.
func (z *reader) readPayload(j *rjob, n int) error {
	if cap(j.comp) >= n {
		j.comp = j.comp[:n]
		return z.readFull(j.comp, "block payload")
	}
	j.comp = j.comp[:0]
	for len(j.comp) < n {
		chunk := min(n-len(j.comp), max(payloadChunk, len(j.comp)))
		off := len(j.comp)
		j.comp = append(j.comp, make([]byte, chunk)...)
		if err := z.readFull(j.comp[off:], "block payload"); err != nil {
			return err
		}
	}
	return nil
}

// payloadChunk is the first slice of a payload read; later reads double.
const payloadChunk = 64 << 10

func grow(b []byte, n int) []byte {
	if cap(b) >= n {
		return b[:n]
	}
	return make([]byte, n)
}
