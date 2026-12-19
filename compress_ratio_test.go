package lzo

import (
	"math/rand/v2"
	"testing"
)

// TestCompressRatioFloor pins the compression ratio on two deterministic
// corpora, so that a change of hashBits or of the skip shift, both of which
// trade ratio for speed, cannot land unnoticed (a change that moves the size by
// less than the one-percent band below can). Compress is deterministic, so
// each corpus has an exact output size and the ceilings sit half a percent
// above it. Measured on these corpora: hashBits 14 instead of 12 makes the
// text 17 % smaller and the mixed corpus 15 % smaller (so a growth of the
// table is a ratio change to announce), and a skip shift of 5 instead of 6
// makes the mixed corpus 8.6 % bigger; a shift of 7 or 8 makes it 1.3 or 1.4 %
// smaller (the text corpus does not move), which the one-percent band below
// catches. An intended change updates the numbers here, in the same commit, on
// purpose.
func TestCompressRatioFloor(t *testing.T) {
	const part = 2 << 20
	cases := []struct {
		name    string
		src     []byte
		ceiling int // largest accepted compressed size
	}{
		{"text", genText(rand.New(rand.NewPCG(42, 43)))[:part], 1346900},
		{"mixed", genMixed(rand.New(rand.NewPCG(42, 45)))[:part], 1934600},
	}
	for _, c := range cases {
		got := len(Compress(nil, c.src))
		if got > c.ceiling {
			t.Errorf("%s: compressed to %d bytes, ceiling %d (ratio %.3f): the hash size or the skip step cost ratio",
				c.name, got, c.ceiling, float64(len(c.src))/float64(got))
		}
		// A far better ratio is as much a change as a worse one: say so, so the
		// ceiling is tightened rather than left to rot.
		if got < c.ceiling*99/100 {
			t.Errorf("%s: compressed to %d bytes, well under the ceiling %d: lower the ceiling", c.name, got, c.ceiling)
		}
	}
}
