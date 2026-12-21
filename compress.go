package lzo

import (
	"encoding/binary"
	"math"
	"math/bits"
	"slices"
)

// Compressor parameters. They follow from the instruction table of the LZO1X
// bytestream: the largest distance the M4 instruction can express is
// 16384 + 2^15 - 1, and the end-of-stream marker owns distance 16384 of that
// instruction, so a real M4 match is at least 16385 back.
const (
	hashBits = 12

	maxDistM2 = 2048  // 01LDDDSS / 1LLDDDSS plus one byte: 11 bits of distance
	maxDistM3 = 16384 // 001LLLLL plus LE16: 14 bits of distance
	maxDistM4 = 49151 // 0001HLLL plus LE16: 16384 + 15 bits, minus the marker
)

// MaxCompressedLen returns an upper bound on the length of the block that
// [Compress] writes for n input bytes, the end-of-stream marker included:
//
//	n + n/16 + 67
//
// The bound is not tight. A match of 4 bytes or more never costs more than it
// saves (at least one byte saved), so growth comes from literals: a run of 19
// literals costs 2 bytes of instruction (opcode and length byte), and a
// following 4-byte M3 match saves 1, a steady growth of 1 byte per 23 input
// bytes. n/16 and the constant leave a wide margin over that, so that a caller
// can size a buffer once and never see a reallocation.
//
// It returns -1 if n is negative or if the bound does not fit in an int
// (a 32-bit platform, an enormous n). Compress itself accepts any length;
// only the up-front sizing is skipped when the bound does not exist.
func MaxCompressedLen(n int) int {
	if n < 0 {
		return -1
	}
	extra := n/16 + 67
	if n > math.MaxInt-extra {
		return -1
	}
	return n + extra
}

// Compress appends to dst one LZO1X block holding the compression of src and
// returns the extended slice. The block ends with the end-of-stream marker, so
// [Decompress] and [DecodeBlock] accept it as is; the caller must remember
// len(src), which an LZO1X block does not store. dst and src must not overlap:
// Compress(buf[:0], buf) corrupts the input while reading it.
//
// The compressor is the fast, single-probe kind (the role "LZO1X-1" plays):
// one 12-bit hash table (16 KiB, which stays in the L1 data cache) of the last
// position seen for each four bytes, one
// candidate per position, matches extended in both directions, a skip step
// that grows through incompressible data. It emits only the M2, M3 and M4 match
// instructions and literal runs, never the 2-byte "M1" form, which buys a
// couple of percent of ratio and costs a state machine that the encoder would
// otherwise have to carry. The output is a valid LZO1X stream, not a copy of
// any other implementation's output.
//
// Contract on the buffers. src must not be modified while Compress runs (a
// concurrent write is a data race; on the architectures with the unchecked
// encoder it cannot corrupt memory, but the block is then unspecified). The
// bytes of dst between the end of the returned slice and
// len(dst)+[MaxCompressedLen](len(src)) are scratch: Compress may overwrite them
// (the unchecked encoder copies literals 16 bytes at a time), and never touches
// anything beyond. A dst with that much spare capacity is not reallocated, and
// the result then shares its backing array.
//
// The result is deterministic: the same src always gives the same block. The
// output never exceeds [MaxCompressedLen](len(src)) bytes, and dst is grown
// once, up front, to hold that much when the bound exists. Inputs of any
// length are accepted, including past 2^32 bytes: the hash table keeps
// positions modulo 2^32, which can only make a stale candidate fail the byte
// comparison that every candidate undergoes, never produce a wrong match.
func Compress(dst, src []byte) []byte {
	return compress(dst, src)
}

// compressGo is the portable encoder: ordinary indexing and append. The
// unchecked encoder in compress_unsafe.go produces the same bytes.
func compressGo(dst, src []byte) []byte {
	if b := MaxCompressedLen(len(src)); b > 0 {
		dst = slices.Grow(dst, b)
	}
	e := encoder{out: dst, last: -1}
	var tbl [1 << hashBits]uint32

	n := len(src)
	i, lit := 0, 0
	if n >= 4 {
		end := n - 4
		for i <= end {
			v := binary.LittleEndian.Uint32(src[i:])
			h := (v * 0x9E3779B1) >> (32 - hashBits)
			d := uint32(i) - tbl[h]
			tbl[h] = uint32(i)
			if d-1 < maxDistM4 { // 1 <= d <= maxDistM4; d == 0 wraps to the maximum
				c := i - int(d)
				if binary.LittleEndian.Uint32(src[c:]) == v {
					for i > lit && c > 0 && src[i-1] == src[c-1] {
						i--
						c--
					}
					l := matchLen(src, c, i)
					e.literals(src[lit:i])
					e.match(l, int(d))
					if p := i + l - 2; p+4 <= n {
						w := binary.LittleEndian.Uint32(src[p:])
						tbl[(w*0x9E3779B1)>>(32-hashBits)] = uint32(p)
					}
					i += l
					lit = i
					continue
				}
			}
			i += 1 + (i-lit)>>6
		}
	}
	e.literals(src[lit:])
	e.out = append(e.out, 17, 0, 0) // M4, distance 16384: end of stream
	return e.out
}

// matchLen returns how many bytes starting at c and at i agree, c < i, the
// second run being bounded by len(src).
func matchLen(src []byte, c, i int) int {
	n := len(src)
	l := 0
	for i+l+8 <= n {
		x := binary.LittleEndian.Uint64(src[c+l:]) ^ binary.LittleEndian.Uint64(src[i+l:])
		if x != 0 {
			return l + bits.TrailingZeros64(x)>>3
		}
		l += 8
	}
	for i+l < n && src[c+l] == src[i+l] {
		l++
	}
	return l
}

// encoder holds the output and the one fact the grammar needs about it: where
// the two "trailing literals" bits of the last match instruction live, because
// a run of 1 to 3 literals is spelled by setting them rather than by an
// instruction of its own.
type encoder struct {
	out  []byte
	last int // index of the byte holding the S bits of the last match; -1 before any
}

// ext appends the continuation encoding of t >= 1: a 0x00 byte for each 255
// beyond the first 255, then the remainder, which is non-zero.
func (e *encoder) ext(t int) {
	for t > 255 {
		e.out = append(e.out, 0)
		t -= 255
	}
	e.out = append(e.out, byte(t))
}

// literals writes a literal run. Before any match, the opening byte (18..255)
// is the only way to spell one. After a match, 1..3 literals ride in the match
// instruction's S bits; 4 or more use the state-0 literal-run instruction
// (0000LLLL, or 0 plus a continuation from 19 on), which the previous match's
// S = 0 makes legal.
func (e *encoder) literals(lits []byte) {
	n := len(lits)
	switch {
	case n == 0:
		return
	case e.last < 0:
		if n <= 238 {
			e.out = append(e.out, byte(17+n))
		} else {
			e.out = append(e.out, 0)
			e.ext(n - 18)
		}
	case n <= 3:
		e.out[e.last] |= byte(n)
	case n <= 18:
		e.out = append(e.out, byte(n-3))
	default:
		e.out = append(e.out, 0)
		e.ext(n - 18)
	}
	e.out = append(e.out, lits...)
}

// match writes a match of length l >= 4 at distance d, 1 <= d <= maxDistM4,
// with its S bits clear; a following literal run may set them.
func (e *encoder) match(l, d int) {
	switch {
	case d <= maxDistM2 && l <= 8:
		dd := d - 1
		op := 64 + (l-3)<<5
		if l > 4 {
			op = 128 + (l-5)<<5
		}
		e.last = len(e.out)
		e.out = append(e.out, byte(op|(dd&7)<<2), byte(dd>>3))
	case d <= maxDistM3:
		dd := d - 1
		if l <= 33 {
			e.out = append(e.out, byte(32+l-2))
		} else {
			e.out = append(e.out, 32)
			e.ext(l - 33)
		}
		e.last = len(e.out)
		e.out = append(e.out, byte(dd<<2), byte(dd>>6))
	default:
		dd := d - 16384
		op := 16 | (dd>>14)<<3
		if l <= 9 {
			op |= l - 2
			e.out = append(e.out, byte(op))
		} else {
			e.out = append(e.out, byte(op))
			e.ext(l - 9)
		}
		dd &= 0x3fff
		e.last = len(e.out)
		e.out = append(e.out, byte(dd<<2), byte(dd>>6))
	}
}
