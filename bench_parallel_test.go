package lzo

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestMeasureParallel (LZO_MEASURE_PARALLEL=1) measures WithConcurrency against
// the distro lzop binary, which has no multi-thread mode: lzop is always one
// core, so rows above concurrency 1 are a throughput table, not a parity
// claim. LZO_CONCS lists the concurrency values (default 1,2,4,GOMAXPROCS).
// Rounds are interleaved: each round runs lzop once, then every concurrency,
// rotating the starting point. Experiment for issue #19, not a check.
func TestMeasureParallel(t *testing.T) {
	if os.Getenv("LZO_MEASURE_PARALLEL") != "1" {
		t.Skip("set LZO_MEASURE_PARALLEL=1")
	}
	lzop, err := exec.LookPath("lzop")
	if err != nil {
		t.Fatal(err)
	}
	concList := []int{1, 2, 4, runtime.GOMAXPROCS(0)}
	if s := os.Getenv("LZO_CONCS"); s != "" {
		concList = nil
		for _, f := range strings.Split(s, ",") {
			n, err := strconv.Atoi(f)
			if err != nil {
				t.Fatal(err)
			}
			concList = append(concList, n)
		}
	}
	const rounds = 11
	dir := t.TempDir()
	med := func(d []time.Duration) time.Duration { slices.Sort(d); return d[len(d)/2] }
	mbs := func(n int, d time.Duration) float64 { return float64(n) / d.Seconds() / 1e6 }
	runLzop := func(in string, args ...string) time.Duration {
		cmd := exec.Command(lzop, append(args, in)...)
		devnull, _ := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
		defer devnull.Close()
		cmd.Stdout = devnull
		s := time.Now()
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
		return time.Since(s)
	}

	for name, src := range benchCorpora(t) {
		f := filepath.Join(dir, name)
		if err := os.WriteFile(f, src, 0o644); err != nil {
			t.Fatal(err)
		}
		lz, err := exec.Command(lzop, "-1", "-c", f).Output()
		if err != nil {
			t.Fatal(err)
		}
		lzFile := filepath.Join(dir, name+".lzo")
		if err := os.WriteFile(lzFile, lz, 0o644); err != nil {
			t.Fatal(err)
		}
		ours := map[int][]byte{}
		for _, c := range concList {
			cw := &bytes.Buffer{}
			z := NewWriter(cw, WithConcurrency(c))
			z.Write(src)
			z.Close()
			ours[c] = cw.Bytes()
			if !bytes.Equal(ours[c], ours[concList[0]]) {
				t.Fatalf("%s: concurrency %d writes a different stream", name, c)
			}
		}
		comp := func(c int) time.Duration {
			s := time.Now()
			z := NewWriter(&countWriter{}, WithConcurrency(c))
			z.Write(src)
			z.Close()
			return time.Since(s)
		}
		dec := func(c int) time.Duration {
			s := time.Now()
			r, err := NewReader(bytes.NewReader(lz), WithConcurrency(c))
			if err != nil {
				t.Fatal(err)
			}
			n, err := io.Copy(io.Discard, r)
			if err != nil || int(n) != len(src) {
				t.Fatalf("decode %s: n=%d err=%v", name, n, err)
			}
			return time.Since(s)
		}
		lc, ld := []time.Duration{}, []time.Duration{}
		oc, od := map[int][]time.Duration{}, map[int][]time.Duration{}
		for r := 0; r < rounds; r++ {
			lc = append(lc, runLzop(f, "-1", "-c"))
			ld = append(ld, runLzop(lzFile, "-d", "-c"))
			for i := range concList {
				c := concList[(i+r)%len(concList)]
				oc[c] = append(oc[c], comp(c))
				od[c] = append(od[c], dec(c))
			}
		}
		n := len(src)
		fmt.Printf("RESULT %-7s %6.1f MB  ratio ours %.3f lzop-1 %.3f\n", name, float64(n)/1e6,
			float64(n)/float64(len(ours[concList[0]])), float64(n)/float64(len(lz)))
		fmt.Printf("RESULT %-7s lzop (1 core, process)  compress %6.0f MB/s  decompress %6.0f MB/s\n", name,
			mbs(n, med(lc)), mbs(n, med(ld)))
		for _, c := range concList {
			fmt.Printf("RESULT %-7s ours conc %-2d            compress %6.0f MB/s  decompress %6.0f MB/s\n", name, c,
				mbs(n, med(oc[c])), mbs(n, med(od[c])))
		}
	}
}
