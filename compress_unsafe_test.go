//go:build (amd64 || arm64) && !purego

package lzo

import (
	"bytes"
	"math/rand"
	"testing"
	"unsafe"
)

// diffCompress checks that the unchecked encoder writes exactly the bytes of
// the portable one, that it keeps a caller's prefix, and that the block decodes
// back to src.
func diffCompress(t testing.TB, src []byte) {
	t.Helper()
	want := compressGo(nil, src)
	got := compress(nil, src)
	if !bytes.Equal(got, want) {
		t.Fatalf("len %d: unchecked encoder differs from the portable one (%d vs %d bytes)", len(src), len(got), len(want))
	}
	if back, err := Decompress(got, len(src)); err != nil || !bytes.Equal(back, src) {
		t.Fatalf("len %d: block does not decode back to src: %v", len(src), err)
	}
	pre := []byte("prefix")
	got = compress(append([]byte(nil), pre...), src)
	if !bytes.HasPrefix(got, pre) || !bytes.Equal(got[len(pre):], want) {
		t.Fatalf("len %d: prefix not preserved or body differs", len(src))
	}
}

func TestCompressUnsafeMatchesPortable(t *testing.T) {
	rnd := rand.New(rand.NewSource(1))
	for n := 0; n < 600; n++ {
		b := make([]byte, n)
		rnd.Read(b)
		diffCompress(t, b)
		for i := range b { // low-entropy: many short matches, runs, long literals
			b[i] &= 3
		}
		diffCompress(t, b)
		diffCompress(t, bytes.Repeat([]byte{7}, n))
	}
	for _, n := range []int{1 << 12, 1<<16 + 5, 100000, 300000} {
		b := make([]byte, n)
		rnd.Read(b)
		for i := range b {
			b[i] = "abcdefgh  \n"[int(b[i])%11]
		}
		diffCompress(t, b)
		half := append(append([]byte(nil), b[:n/2]...), b[:n/2]...) // far matches (M3, M4)
		diffCompress(t, half)
	}
	for name, c := range benchCorpora(t) {
		if len(c) > 4<<20 {
			c = c[:4<<20]
		}
		t.Run(name, func(t *testing.T) { diffCompress(t, c) })
	}
}

// edgeInputs yields inputs around every size where the encoder changes shape:
// the literal-run header thresholds, the distance classes, and the ends.
func edgeInputs(yield func(name string, b []byte)) {
	rnd := rand.New(rand.NewSource(26))
	var lens []int
	for n := 0; n <= 80; n++ {
		lens = append(lens, n)
	}
	for _, c := range []int{238, 239, 256, 273, 274, 529, 2048, 4096, 16384, 16385, 32768, 49151, 49152, 65536} {
		for d := -3; d <= 3; d++ {
			lens = append(lens, c+d)
		}
	}
	for _, n := range lens {
		r := make([]byte, n)
		rnd.Read(r)
		yield("random", r)
		lo := make([]byte, n)
		for i := range lo {
			lo[i] = r[i] & 1
		}
		yield("lowentropy", lo)
		yield("run", bytes.Repeat([]byte{9}, n))
		p2 := make([]byte, n)
		for i := range p2 {
			p2[i] = "AB"[i&1]
		}
		yield("period2", p2)
		if n >= 4 {
			m := append([]byte(nil), r...) // a match that ends exactly at the end
			copy(m[n-4:], m[:4])
			yield("tailmatch", m)
		}
		h := append([]byte(nil), r[:n/2]...) // far copy: distance n/2
		h = append(h, r[:n/2]...)
		yield("half", h)
		if n > 64 { // worst-case shape: 19 random literals then a 4-byte match
			w := make([]byte, 0, n)
			for len(w)+23 <= n {
				q := make([]byte, 19)
				rnd.Read(q)
				w = append(w, q...)
				w = append(w, w[:4]...)
			}
			yield("lit19match4", w)
		}
	}
}

// TestCompressUnsafeEdgeInputs: byte identity with the portable encoder, a
// decodable block and the documented size bound on every edge input.
func TestCompressUnsafeEdgeInputs(t *testing.T) {
	edgeInputs(func(name string, b []byte) {
		diffCompress(t, b)
		if got := compress(nil, b); len(got) > MaxCompressedLen(len(b)) {
			t.Fatalf("%s/%d: %d bytes, over the bound %d", name, len(b), len(got), MaxCompressedLen(len(b)))
		}
	})
}

// TestCompressUnsafeExactCapacity: a dst with exactly MaxCompressedLen spare
// bytes is used as is (no allocation, the result shares it), with and without a
// prefix, and the scratch contract holds: nothing past len(dst)+bound changes.
func TestCompressUnsafeExactCapacity(t *testing.T) {
	edgeInputs(func(name string, b []byte) {
		n := len(b)
		bound := MaxCompressedLen(n)
		want := compressGo(nil, b)
		for _, pre := range []int{0, 5} {
			const canary = 0xA5
			buf := bytes.Repeat([]byte{canary}, pre+bound+64)
			dst := buf[: pre : pre+bound]
			got := compress(dst, b)
			if &got[0] != &buf[0] || !bytes.Equal(got[pre:], want) {
				t.Fatalf("%s/%d pre=%d: result left dst or differs", name, n, pre)
			}
			for i := pre + bound; i < len(buf); i++ {
				if buf[i] != canary {
					t.Fatalf("%s/%d pre=%d: wrote at %d, past len+MaxCompressedLen", name, n, pre, i)
				}
			}
		}
	})
	src := make([]byte, 128<<10)
	rand.New(rand.NewSource(2)).Read(src)
	dst := make([]byte, 0, MaxCompressedLen(len(src)))
	if a := testing.AllocsPerRun(20, func() { compress(dst, src) }); a != 0 {
		t.Errorf("%v allocations with cap == MaxCompressedLen, want 0", a)
	}
}

// TestCompressUnsafeTightBound drives the unchecked encoder with a bound that
// is exactly the output length, so the 16-byte literal copy has no spare room
// at the end of the block and must fall back to the exact copy; the canary past
// the end must survive. (A real bound has a margin; this is the only way to
// make the guard on the limit matter.)
func TestCompressUnsafeTightBound(t *testing.T) {
	old := compressBound
	defer func() { compressBound = old }()
	edgeInputs(func(name string, b []byte) {
		want := compressGo(nil, b)
		compressBound = func(int) int { return len(want) }
		const canary = 0xA5
		buf := bytes.Repeat([]byte{canary}, len(want)+64)
		got := compress(buf[:0:len(want)], b)
		if !bytes.Equal(got, want) {
			t.Fatalf("%s/%d: differs under a tight bound", name, len(b))
		}
		for i := len(want); i < len(buf); i++ {
			if buf[i] != canary {
				t.Fatalf("%s/%d: wrote at %d, past the bound", name, len(b), i)
			}
		}
	})
}

// TestEmitMatchMatchesPortable: every shape emitMatch can be asked for gives
// the bytes and the S-bits position of encoder.match.
func TestEmitMatchMatchesPortable(t *testing.T) {
	ls := []int{4, 8, 9, 10, 33, 34, 35, 288, 289, 290, 543, 544, 5000}
	ds := []int{1, 2048, 2049, 16384, 16385, 20000, 32768, 49151}
	for _, l := range ls {
		for _, d := range ds {
			if d <= maxDistM2 && l <= 8 || d <= maxDistM3 && l <= 33 {
				continue // written in place by compress, never reaches emitMatch
			}
			e := encoder{last: -1}
			e.match(l, d)
			var buf [64]byte
			o, last := emitMatch(unsafe.Pointer(&buf[0]), 0, l, d)
			if !bytes.Equal(buf[:o], e.out) || last != e.last {
				t.Errorf("l=%d d=%d: got %x last=%d, want %x last=%d", l, d, buf[:o], last, e.out, e.last)
			}
		}
	}
}

// TestEmitLiteralsMatchesPortable: the literal-run encodings (opening byte,
// S bits, short and long instructions) with room for the wide copy and without.
func TestEmitLiteralsMatchesPortable(t *testing.T) {
	src := make([]byte, 6000)
	rand.New(rand.NewSource(3)).Read(src)
	for _, last := range []int{-1, 3} {
		for _, n := range []int{0, 1, 2, 3, 4, 16, 17, 18, 19, 200, 238, 239, 255, 256, 300, 1000, 5000} {
			for _, from := range []int{0, len(src) - n} { // the second reaches src's end
				for _, wide := range []bool{true, false} {
					e := encoder{out: make([]byte, 8), last: last}
					e.literals(src[from : from+n])
					out := make([]byte, 8+n+64)
					o := 8
					lim := len(out)
					if !wide {
						lim = o // no room under the limit for the wide copy
					}
					o, l2 := emitLiterals(unsafe.Pointer(&out[0]), o, last, unsafe.Pointer(&src[0]), len(src), lim, from, from+n)
					if !bytes.Equal(out[:o], e.out) || l2 != e.last {
						t.Fatalf("last=%d n=%d from=%d wide=%v: differs from encoder.literals", last, n, from, wide)
					}
				}
			}
		}
	}
}

// BenchmarkCompressImpl times the portable and the unchecked encoder on the
// same blocks, interleaved by the benchmark runner's -count rounds.
func BenchmarkCompressImpl(b *testing.B) {
	impls := []struct {
		name string
		f    func(dst, src []byte) []byte
	}{{"go", compressGo}, {"unsafe", compress}}
	for _, name := range []string{"gosrc", "exe"} {
		src := benchCorpora(b)[name]
		const bs = 128 << 10
		blocks := len(src) / bs
		for _, im := range impls {
			b.Run(name+"/"+im.name, func(b *testing.B) {
				var out []byte
				b.SetBytes(int64(blocks * bs))
				for b.Loop() {
					for i := 0; i < blocks; i++ {
						out = im.f(out[:0], src[i*bs:(i+1)*bs])
					}
				}
			})
		}
	}
}

// TestCompressUnsafeFallsBackWithoutBound: when the size bound does not exist
// the unchecked encoder must not run (it needs the bound to size its buffer),
// and the portable one must answer with the same bytes.
func TestCompressUnsafeFallsBackWithoutBound(t *testing.T) {
	src := make([]byte, 4000) // incompressible: the output outgrows a 1-byte buffer
	rand.New(rand.NewSource(5)).Read(src)
	want := compressGo(nil, src)
	old := compressBound
	defer func() { compressBound = old }()
	compressBound = func(int) int { t.Helper(); return -1 }
	// With no bound the unchecked path would size dst by -1 and write past it;
	// a result equal to the oracle from a tiny dst proves the fallback.
	got := compress(make([]byte, 0, 1), src)
	if !bytes.Equal(got, want) {
		t.Fatal("fallback output differs from the portable encoder")
	}
}

func FuzzCompressUnsafeMatchesPortable(f *testing.F) {
	f.Add([]byte(""))
	f.Add([]byte("abcabcabcabcabcabcabcabc"))
	f.Add(bytes.Repeat([]byte("xyz"), 5000))
	f.Add(bytes.Repeat([]byte{9}, 16))
	f.Fuzz(func(t *testing.T, b []byte) { diffCompress(t, b) })
}
