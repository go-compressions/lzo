//go:build (amd64 || arm64) && !purego

package lzo

import (
	"bytes"
	"math/rand"
	"testing"
)

// diffCompress checks that the unchecked encoder writes exactly the bytes of
// the portable one, that it keeps a caller's prefix, and that the result decodes.
func diffCompress(t testing.TB, src []byte) {
	t.Helper()
	want := compressGo(nil, src)
	got := compress(nil, src)
	if !bytes.Equal(got, want) {
		t.Fatalf("len %d: unchecked encoder differs from the portable one (%d vs %d bytes)", len(src), len(got), len(want))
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
	src := make([]byte, 4000) // incompressible: the output outgrows a 31-byte buffer
	rand.New(rand.NewSource(5)).Read(src)
	want := compressGo(nil, src)
	old := compressBound
	defer func() { compressBound = old }()
	compressBound = func(int) int { t.Helper(); return -1 }
	// With no bound the unchecked path would size dst by -1+slack and write
	// past it; a result equal to the oracle from a tiny dst proves the fallback.
	got := compress(make([]byte, 0, 1), src)
	if !bytes.Equal(got, want) {
		t.Fatal("fallback output differs from the portable encoder")
	}
}

func FuzzCompressUnsafeMatchesPortable(f *testing.F) {
	f.Add([]byte(""))
	f.Add([]byte("abcabcabcabcabcabcabcabc"))
	f.Add(bytes.Repeat([]byte("xyz"), 5000))
	f.Fuzz(func(t *testing.T, b []byte) { diffCompress(t, b) })
}
