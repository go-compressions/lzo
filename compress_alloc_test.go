package lzo

import (
	"bytes"
	"math/rand"
	"testing"
)

// MaxCompressedLen's contract: a caller that sizes dst with it once never sees
// a reallocation, and the block lands in that buffer (every build, both encoders).
func TestCompressInPlaceWithDocumentedBound(t *testing.T) {
	src := make([]byte, 128<<10)
	rand.New(rand.NewSource(2)).Read(src)
	dst := make([]byte, 0, MaxCompressedLen(len(src)))
	out := Compress(dst, src)
	if &out[0] != &dst[:1][0] {
		t.Fatal("Compress left the caller's buffer although it had MaxCompressedLen spare bytes")
	}
	if a := testing.AllocsPerRun(20, func() { Compress(dst, src) }); a != 0 {
		t.Fatalf("%v allocations with cap == MaxCompressedLen, want 0", a)
	}
	if back, err := Decompress(out, len(src)); err != nil || !bytes.Equal(back, src) {
		t.Fatalf("round trip: %v", err)
	}
}
