package lzo

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// TestMeasureLzopRef (LZO_MEASURE_LZOP=1) compares this package with the
// distro lzop binary, process against process, single core, interleaved
// rounds, with an A/A control per side (two copies of the binary, two copies
// of the input file, two Go closures). Experiment for issue #19, not a check.
func TestMeasureLzopRef(t *testing.T) {
	if os.Getenv("LZO_MEASURE_LZOP") != "1" {
		t.Skip("set LZO_MEASURE_LZOP=1")
	}
	lzop, err := exec.LookPath("lzop")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	binA, binB := filepath.Join(dir, "lzopA"), filepath.Join(dir, "lzopB")
	raw, _ := os.ReadFile(lzop)
	for _, p := range []string{binA, binB} {
		if err := os.WriteFile(p, raw, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const rounds = 15
	run := func(bin string, in string, args ...string) time.Duration {
		cmd := exec.Command(bin, append(args, in)...)
		devnull, _ := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
		defer devnull.Close()
		cmd.Stdout = devnull
		s := time.Now()
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
		return time.Since(s)
	}
	med := func(d []time.Duration) time.Duration { slices.Sort(d); return d[len(d)/2] }
	mbs := func(n int, d time.Duration) float64 { return float64(n) / d.Seconds() / 1e6 }

	// process start overhead of lzop on a 1-byte file
	tiny := filepath.Join(dir, "tiny")
	os.WriteFile(tiny, []byte{1}, 0o644)
	var st []time.Duration
	for i := 0; i < rounds; i++ {
		st = append(st, run(binA, tiny, "-1", "-c"))
	}
	fmt.Printf("RESULT lzop process overhead (1-byte file, -1 -c): median %v\n", med(st))

	for name, src := range benchCorpora(t) {
		fA, fB := filepath.Join(dir, name+"A"), filepath.Join(dir, name+"B")
		os.WriteFile(fA, src, 0o644)
		os.WriteFile(fB, src, 0o644)
		// the stream lzop makes, for the decompress runs and the ratio
		lzFile := filepath.Join(dir, name+".lzo")
		if out, err := exec.Command(binA, "-1", "-c", fA).Output(); err != nil {
			t.Fatal(err)
		} else {
			os.WriteFile(lzFile, out, 0o644)
		}
		lzA, lzB := filepath.Join(dir, name+"A.lzo"), filepath.Join(dir, name+"B.lzo")
		lzData, _ := os.ReadFile(lzFile)
		os.WriteFile(lzA, lzData, 0o644)
		os.WriteFile(lzB, lzData, 0o644)

		oursComp := func() (time.Duration, int) {
			cw := &countWriter{}
			s := time.Now()
			z := NewWriter(cw)
			z.Write(src)
			z.Close()
			return time.Since(s), cw.n
		}
		oursDec := func() time.Duration {
			s := time.Now()
			r, err := NewReader(bytes.NewReader(lzData))
			if err != nil {
				t.Fatal(err)
			}
			n, err := io.Copy(io.Discard, r)
			if err != nil || int(n) != len(src) {
				t.Fatalf("decode %s: n=%d err=%v", name, n, err)
			}
			return time.Since(s)
		}
		var cOA, cOB, cLA, cLB, dOA, dOB, dLA, dLB []time.Duration
		var oursSize int
		for r := 0; r < rounds; r++ {
			d, n := oursComp()
			cOA, oursSize = append(cOA, d), n
			cLA = append(cLA, run(binA, fA, "-1", "-c"))
			d, _ = oursComp()
			cOB = append(cOB, d)
			cLB = append(cLB, run(binB, fB, "-1", "-c"))
			dOA = append(dOA, oursDec())
			dLA = append(dLA, run(binA, lzA, "-d", "-c"))
			dOB = append(dOB, oursDec())
			dLB = append(dLB, run(binB, lzB, "-d", "-c"))
		}
		n := len(src)
		fmt.Printf("RESULT %-7s %6.1f MB ratio ours %.3f lzop-1 %.3f\n", name, float64(n)/1e6,
			float64(n)/float64(oursSize), float64(n)/float64(len(lzData)))
		fmt.Printf("RESULT %-7s compress   MB/s median(best): ours A %6.0f(%6.0f) B %6.0f(%6.0f) | lzop-1 A %6.0f(%6.0f) B %6.0f(%6.0f)\n", name,
			mbs(n, med(cOA)), mbs(n, slices.Min(cOA)), mbs(n, med(cOB)), mbs(n, slices.Min(cOB)),
			mbs(n, med(cLA)), mbs(n, slices.Min(cLA)), mbs(n, med(cLB)), mbs(n, slices.Min(cLB)))
		fmt.Printf("RESULT %-7s decompress MB/s median(best): ours A %6.0f(%6.0f) B %6.0f(%6.0f) | lzop-d A %6.0f(%6.0f) B %6.0f(%6.0f)\n", name,
			mbs(n, med(dOA)), mbs(n, slices.Min(dOA)), mbs(n, med(dOB)), mbs(n, slices.Min(dOB)),
			mbs(n, med(dLA)), mbs(n, slices.Min(dLA)), mbs(n, med(dLB)), mbs(n, slices.Min(dLB)))
	}
}

// TestRatioReport prints the compression ratio of Compress over 256 KiB blocks
// (what Writer does) for the bench corpora. Experiment helper.
func TestRatioReport(t *testing.T) {
	if os.Getenv("LZO_MEASURE_LZOP") != "1" {
		t.Skip("set LZO_MEASURE_LZOP=1")
	}
	for name, src := range benchCorpora(t) {
		var out []byte
		total := 0
		for off := 0; off < len(src); off += 256 << 10 {
			end := min(off+256<<10, len(src))
			out = Compress(out[:0], src[off:end])
			total += len(out)
		}
		fmt.Printf("RATIO %-7s %.4f\n", name, float64(len(src))/float64(total))
	}
}
