package lzo

import (
	"bytes"
	"fmt"
	"io/fs"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// benchCorpora builds the inputs of the speed comparison: Go source text, an
// executable, random bytes. They come from the toolchain on the machine, so
// absolute numbers are comparable only between the encoders run on them here.
func benchCorpora(tb testing.TB) map[string][]byte {
	tb.Helper()
	var src bytes.Buffer
	root := filepath.Join(runtime.GOROOT(), "src")
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || src.Len() >= 32<<20 {
			return nil
		}
		if !d.IsDir() && strings.HasSuffix(p, ".go") && !strings.Contains(p, "testdata") {
			if b, err := os.ReadFile(p); err == nil {
				src.Write(b)
			}
		}
		return nil
	})
	c := map[string][]byte{"gosrc": src.Bytes()}
	if exe, err := os.ReadFile(filepath.Join(runtime.GOROOT(), "bin", "go")); err == nil {
		c["exe"] = exe
	}
	rnd := make([]byte, 16<<20)
	rand.New(rand.NewSource(9)).Read(rnd)
	c["random"] = rnd
	return c
}

type countWriter struct{ n int }

func (c *countWriter) Write(p []byte) (int, error) { c.n += len(p); return len(p), nil }

func BenchmarkCompress(b *testing.B) {
	for name, src := range benchCorpora(b) {
		for _, bs := range []int{4 << 10, 128 << 10} {
			if len(src) < bs {
				continue
			}
			blocks := len(src) / bs
			b.Run(fmt.Sprintf("%s/%dK", name, bs>>10), func(b *testing.B) {
				var out []byte
				b.SetBytes(int64(blocks * bs))
				b.ReportAllocs()
				for b.Loop() {
					for i := 0; i < blocks; i++ {
						out = Compress(out[:0], src[i*bs:(i+1)*bs])
					}
				}
			})
		}
	}
}

// BenchmarkWriter times the whole lzop writer (256 KiB blocks, Adler-32, stored
// fallback) over each corpus in one piece, the unit in which lzop -1 is
// measured, and reports the compression ratio next to the speed.
func BenchmarkWriter(b *testing.B) {
	for name, src := range benchCorpora(b) {
		b.Run(name, func(b *testing.B) {
			cw := &countWriter{}
			b.SetBytes(int64(len(src)))
			b.ReportAllocs()
			for b.Loop() {
				*cw = countWriter{}
				z := NewWriter(cw)
				z.Write(src)
				z.Close()
			}
			b.ReportMetric(float64(len(src))/float64(cw.n), "ratio")
		})
	}
}

// TestCompareLzop prints the table of the PR: ratio and MB/s of this package's
// Writer and of lzop -1 / lzop -3 on the same inputs, single core, interleaved
// rounds, best of N. It is an experiment, not a check, so it runs only when
// LZO_COMPARE_LZOP=1; run it on a machine whose load is low.
func TestCompareLzop(t *testing.T) {
	if os.Getenv("LZO_COMPARE_LZOP") != "1" {
		t.Skip("set LZO_COMPARE_LZOP=1 to run the lzop comparison")
	}
	lzop := lzopPath(t)
	const rounds = 7
	for name, src := range benchCorpora(t) {
		ours := time.Duration(1 << 62)
		lz := map[string]time.Duration{"-1": 1 << 62, "-3": 1 << 62}
		var oursSize int
		lzSize := map[string]int{}
		for r := 0; r < rounds; r++ {
			cw := &countWriter{}
			start := time.Now()
			z := NewWriter(cw)
			z.Write(src)
			z.Close()
			ours = min(ours, time.Since(start))
			oursSize = cw.n
			for _, lvl := range []string{"-1", "-3"} {
				cmd := exec.Command(lzop, lvl, "-c")
				cmd.Stdin = bytes.NewReader(src)
				out := &countWriter{}
				cmd.Stdout = out
				start := time.Now()
				if err := cmd.Run(); err != nil {
					t.Fatal(err)
				}
				lz[lvl] = min(lz[lvl], time.Since(start))
				lzSize[lvl] = out.n
			}
		}
		mbs := func(d time.Duration) float64 { return float64(len(src)) / d.Seconds() / 1e6 }
		fmt.Fprintf(os.Stdout, "BENCH %-7s %5.1f MB  ours: ratio %.3f %7.0f MB/s | lzop -1: ratio %.3f %7.0f MB/s | lzop -3: ratio %.3f %7.0f MB/s\n",
			name, float64(len(src))/1e6,
			float64(len(src))/float64(oursSize), mbs(ours),
			float64(len(src))/float64(lzSize["-1"]), mbs(lz["-1"]),
			float64(len(src))/float64(lzSize["-3"]), mbs(lz["-3"]))
	}
}
