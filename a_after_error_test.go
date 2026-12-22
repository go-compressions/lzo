package lzo

import (
	"fmt"
	"io"
	"math/rand/v2"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// slowSource hands out its bytes in small, slow pieces, as a pipe or a socket
// does, and counts the Read calls made on it. pos is not guarded: a Read that
// runs while the test looks at it is a data race, which is what -race reports.
type slowSource struct {
	data  []byte
	fast  bool // no delay and no small pieces
	pos   int
	calls atomic.Int64
}

func (s *slowSource) Read(p []byte) (int, error) {
	s.calls.Add(1)
	if !s.fast {
		time.Sleep(100 * time.Microsecond)
		p = p[:min(len(p), 64)]
	}
	if s.pos >= len(s.data) {
		return 0, io.EOF
	}
	n := copy(p, s.data[s.pos:])
	s.pos += n
	return n, nil
}

// Once Read has returned an error, nothing of the reader touches the source any
// more, at every concurrency: no read is under way and none is started, so the
// caller owns the source again and can look at it, or use it, without a race.
func TestReaderLeavesTheSourceAfterAnError(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 8))
	data := make([]byte, 64*1000)
	for i := range data {
		data[i] = byte(rng.Uint32())
	}
	stream := writeAll(t, data, 1000, 0, WithConcurrency(1))
	one := writeAll(t, data[:1000], 1000, 0, WithConcurrency(1))
	endOfFirst := len(one) - 4 // header and the first block, without the terminator

	damaged := append([]byte(nil), stream...)
	damaged[endOfFirst-500] ^= 0xff // inside the payload of the first block

	// A stream of one block: when its error is returned the end marker has been
	// read too, so no read is in flight and there is nothing to wait for.
	damagedOne := append([]byte(nil), one...)
	damagedOne[endOfFirst-500] ^= 0xff

	cases := []struct {
		name string
		src  []byte
		fast bool
		// at is where the source stands once the error is returned at a
		// concurrency of 1, when it is known: the end of the failing block, or the
		// end of the data for a stream that stops short.
		at int
	}{
		{"damaged block", damaged, false, endOfFirst},
		{"damaged only block", damagedOne, true, endOfFirst},
		{"truncated stream", stream[:len(stream)/2], false, len(stream) / 2},
	}
	for _, c := range cases {
		for _, conc := range []int{1, 2, 4, 32, 0} {
			var opts []Option
			if conc > 0 {
				opts = append(opts, WithConcurrency(conc))
			}
			src := &slowSource{data: c.src, fast: c.fast}
			z, err := NewReader(src, opts...)
			if err != nil {
				t.Fatalf("%s, conc %d: %v", c.name, conc, err)
			}
			buf := make([]byte, 4096)
			// Bounded, so that a Read that never returns is a failure, not a hang.
			failed := make(chan error, 1)
			go func() {
				defer func() {
					if p := recover(); p != nil {
						failed <- fmt.Errorf("Read panicked: %v", p)
					}
				}()
				var err error
				for err == nil {
					_, err = z.Read(buf)
				}
				failed <- err
			}()
			select {
			case err = <-failed:
			case <-time.After(30 * time.Second):
				t.Fatalf("%s, conc %d: Read did not return", c.name, conc)
			}
			if err != nil && strings.HasPrefix(err.Error(), "Read panicked") {
				t.Fatalf("%s, conc %d: %v", c.name, conc, err)
			}
			if err == io.EOF {
				t.Fatalf("%s, conc %d: the stream was read to its end", c.name, conc)
			}
			calls, pos := src.calls.Load(), src.pos
			time.Sleep(50 * time.Millisecond)
			for range 3 {
				if _, again := z.Read(buf); again == nil {
					t.Fatalf("%s, conc %d: Read succeeded after an error", c.name, conc)
				}
			}
			if got := src.calls.Load(); got != calls {
				t.Errorf("%s, conc %d: %d Read calls on the source after the error", c.name, conc, got-calls)
			}
			if src.pos != pos {
				t.Errorf("%s, conc %d: the source moved from %d to %d after the error", c.name, conc, pos, src.pos)
			}
			// What v0.6.0 left is what a concurrency of 1 leaves. Above 1 the blocks
			// read ahead of the failing one have been taken from the source as well.
			if conc == 1 && pos != c.at {
				t.Errorf("%s, conc 1: the source stands at %d, want %d", c.name, pos, c.at)
			}
			if conc != 1 && pos < c.at {
				t.Errorf("%s, conc %d: the source stands at %d, before %d", c.name, conc, pos, c.at)
			}
		}
	}
}
