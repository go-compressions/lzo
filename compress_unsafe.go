//go:build (amd64 || arm64) && !purego

package lzo

import (
	"math/bits"
	"slices"
	"unsafe"
)

// compressBound is MaxCompressedLen behind a variable, so that a test can make
// the bound "not exist" (which no real slice does on a 64-bit platform) and
// exercise the portable fallback.
var compressBound = MaxCompressedLen

// compress is the unchecked encoder for the architectures whose unaligned
// loads and stores are native. It is the loop of [compressGo] byte for byte
// (the same probes, the same matches, the same output), with the per-access
// bounds checks and the append capacity checks removed: the loop condition
// proves every load is inside src, and dst is grown once, up front, to hold
// [MaxCompressedLen] more bytes (no growth when the caller sized it so), a bound
// the output never exceeds.
//
// Two properties keep every store inside dst[len(dst):len(dst)+bound]:
//   - the 16-byte literal copy, which may run past the end of a run, is taken
//     only when 16 bytes still fit under that limit (lim), so the scratch it
//     touches is the region the caller already owes the compressor, never the
//     bytes beyond it;
//   - a match is taken as at least 4 bytes long, which the candidate test
//     guarantees unless src changes under the call; the clamp makes the
//     output bound hold even then (the block is then garbage, but memory
//     stays safe).
func compress(dst, src []byte) []byte {
	n := len(src)
	b := compressBound(n)
	if b < 0 {
		return compressGo(dst, src)
	}
	dst = slices.Grow(dst, b)
	o := len(dst)
	lim := o + b
	dp := unsafe.Pointer(unsafe.SliceData(dst))
	sp := unsafe.Pointer(unsafe.SliceData(src))
	last := -1
	var tbl [1 << hashBits]uint32

	i, lit := 0, 0
	if n >= 4 {
		end := n - 4
		v := *(*uint32)(unsafe.Add(sp, 0))
		h := (v * 0x9E3779B1) >> (32 - hashBits)
		for i <= end {
			// Pipelined probe: the next position's word and hash are issued
			// before this candidate is tested (clamped so the load stays in src).
			ni := i + 1 + (i-lit)>>6
			nc := min(ni, end)
			nv := *(*uint32)(unsafe.Add(sp, nc))
			nh := (nv * 0x9E3779B1) >> (32 - hashBits)
			d := uint32(i) - tbl[h]
			tbl[h] = uint32(i)
			if d-1 < maxDistM4 {
				c := i - int(d)
				if *(*uint32)(unsafe.Add(sp, c)) == v {
					for i > lit && c > 0 && *(*byte)(unsafe.Add(sp, i-1)) == *(*byte)(unsafe.Add(sp, c-1)) {
						i--
						c--
					}
					var l int
					if i+8 <= n {
						if x := *(*uint64)(unsafe.Add(sp, c)) ^ *(*uint64)(unsafe.Add(sp, i)); x != 0 {
							l = bits.TrailingZeros64(x) >> 3
						} else {
							l = 8 + matchLenUnsafe(sp, n, c+8, i+8)
						}
					} else {
						l = matchLenUnsafe(sp, n, c, i)
					}
					// The candidate test proved 4 equal bytes, so l >= 4 always; the
					// clamp only matters if src changes under the call, and keeps the
					// output bound (a match never costs more than it consumes) true.
					l = max(l, 4)
					// The common shapes are written in place (a call spills every
					// live register: Go has no callee-saved ones); the rest go
					// through emitLiterals and emitMatch.
					if k := i - lit; k != 0 {
						if last >= 0 && k <= 16 && lit+16 <= n && o+17 <= lim {
							if k <= 3 {
								*(*byte)(unsafe.Add(dp, last)) |= byte(k)
							} else {
								*(*byte)(unsafe.Add(dp, o)) = byte(k - 3)
								o++
							}
							*(*uint64)(unsafe.Add(dp, o)) = *(*uint64)(unsafe.Add(sp, lit))
							*(*uint64)(unsafe.Add(dp, o+8)) = *(*uint64)(unsafe.Add(sp, lit+8))
							o += k
						} else {
							o, last = emitLiterals(dp, o, last, sp, n, lim, lit, i)
						}
					}
					if dist := int(d); dist <= maxDistM2 && l <= 8 {
						dd := dist - 1
						op := 64 + (l-3)<<5
						if l > 4 {
							op = 128 + (l-5)<<5
						}
						last = o
						*(*byte)(unsafe.Add(dp, o)) = byte(op | (dd&7)<<2)
						*(*byte)(unsafe.Add(dp, o+1)) = byte(dd >> 3)
						o += 2
					} else if dist <= maxDistM3 && l <= 33 {
						dd := dist - 1
						*(*byte)(unsafe.Add(dp, o)) = byte(32 + l - 2)
						last = o + 1
						*(*byte)(unsafe.Add(dp, o+1)) = byte(dd << 2)
						*(*byte)(unsafe.Add(dp, o+2)) = byte(dd >> 6)
						o += 3
					} else {
						o, last = emitMatch(dp, o, l, dist)
					}
					if p := i + l - 2; p+4 <= n {
						w := *(*uint32)(unsafe.Add(sp, p))
						tbl[(w*0x9E3779B1)>>(32-hashBits)] = uint32(p)
					}
					i += l
					lit = i
					if i <= end {
						v = *(*uint32)(unsafe.Add(sp, i))
						h = (v * 0x9E3779B1) >> (32 - hashBits)
					}
					continue
				}
			}
			i, v, h = ni, nv, nh
		}
	}
	o, _ = emitLiterals(dp, o, last, sp, n, lim, lit, n)
	*(*byte)(unsafe.Add(dp, o)) = 17
	*(*byte)(unsafe.Add(dp, o+1)) = 0
	*(*byte)(unsafe.Add(dp, o+2)) = 0
	return dst[:o+3]
}

// matchLenUnsafe is matchLen without bounds checks: 0 <= c < i <= n-4.
func matchLenUnsafe(sp unsafe.Pointer, n, c, i int) int {
	l := 0
	for i+l+8 <= n {
		x := *(*uint64)(unsafe.Add(sp, c+l)) ^ *(*uint64)(unsafe.Add(sp, i+l))
		if x != 0 {
			return l + bits.TrailingZeros64(x)>>3
		}
		l += 8
	}
	for i+l < n && *(*byte)(unsafe.Add(sp, c+l)) == *(*byte)(unsafe.Add(sp, i+l)) {
		l++
	}
	return l
}

// putExt writes the continuation encoding of t >= 1 at o and returns the new o.
func putExt(dp unsafe.Pointer, o, t int) int {
	for t > 255 {
		*(*byte)(unsafe.Add(dp, o)) = 0
		o++
		t -= 255
	}
	*(*byte)(unsafe.Add(dp, o)) = byte(t)
	return o + 1
}

// emitLiterals is encoder.literals for the run src[from:to].
// The 16-byte copy is used only while it stays under lim.
func emitLiterals(dp unsafe.Pointer, o, last int, sp unsafe.Pointer, sn, lim, from, to int) (int, int) {
	n := to - from
	switch {
	case n == 0:
		return o, last
	case last < 0:
		if n <= 238 {
			*(*byte)(unsafe.Add(dp, o)) = byte(17 + n)
			o++
		} else {
			*(*byte)(unsafe.Add(dp, o)) = 0
			o = putExt(dp, o+1, n-18)
		}
	case n <= 3:
		*(*byte)(unsafe.Add(dp, last)) |= byte(n)
	case n <= 18:
		*(*byte)(unsafe.Add(dp, o)) = byte(n - 3)
		o++
	default:
		*(*byte)(unsafe.Add(dp, o)) = 0
		o = putExt(dp, o+1, n-18)
	}
	if n <= 16 && from+16 <= sn && o+16 <= lim {
		*(*uint64)(unsafe.Add(dp, o)) = *(*uint64)(unsafe.Add(sp, from))
		*(*uint64)(unsafe.Add(dp, o+8)) = *(*uint64)(unsafe.Add(sp, from+8))
	} else {
		copy(unsafe.Slice((*byte)(unsafe.Add(dp, o)), n), unsafe.Slice((*byte)(unsafe.Add(sp, from)), n))
	}
	return o + n, last
}

// emitMatch is encoder.match for a match of length l at distance d, for the
// shapes compress does not write in place: not (d <= maxDistM2 && l <= 8) and
// not (d <= maxDistM3 && l <= 33).
func emitMatch(dp unsafe.Pointer, o, l, d int) (int, int) {
	var last int
	switch {
	case d <= maxDistM3:
		dd := d - 1
		if l <= 33 {
			*(*byte)(unsafe.Add(dp, o)) = byte(32 + l - 2)
			o++
		} else {
			*(*byte)(unsafe.Add(dp, o)) = 32
			o = putExt(dp, o+1, l-33)
		}
		last = o
		*(*byte)(unsafe.Add(dp, o)) = byte(dd << 2)
		*(*byte)(unsafe.Add(dp, o+1)) = byte(dd >> 6)
		return o + 2, last
	default:
		dd := d - 16384
		op := 16 | (dd>>14)<<3
		if l <= 9 {
			*(*byte)(unsafe.Add(dp, o)) = byte(op | (l - 2))
			o++
		} else {
			*(*byte)(unsafe.Add(dp, o)) = byte(op)
			o = putExt(dp, o+1, l-9)
		}
		dd &= 0x3fff
		last = o
		*(*byte)(unsafe.Add(dp, o)) = byte(dd << 2)
		*(*byte)(unsafe.Add(dp, o+1)) = byte(dd >> 6)
		return o + 2, last
	}
}
