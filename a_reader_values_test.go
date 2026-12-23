package lzo

import (
	"bytes"
	"io"
	"testing"
)

// The end of the stream, and a failure, are reported by Read as values, at every
// concurrency, an empty stream included, and they stay reported. A crash in the
// reader, or a Read that returns nothing and no error forever, is turned into a
// failed assertion here, so it names what it broke. The file sorts first so that,
// when a change does crash the reader, this assertion is printed before the crash
// of the other tests ends the run.
func TestReaderReportsTheEndAndFailuresAsValues(t *testing.T) {
	good := shapedData(3000, 31)
	damaged := writeAll(t, good, 1000, 0, WithConcurrency(1))
	damaged[len(damaged)-20] ^= 0xff
	cases := []struct {
		name    string
		stream  []byte
		want    []byte
		failure bool
	}{
		{"empty", writeAll(t, nil, 1000, 0, WithConcurrency(1)), nil, false},
		{"data", writeAll(t, good, 1000, 0, WithConcurrency(1)), good, false},
		{"damaged", damaged, nil, true},
	}
	for _, conc := range []int{1, 2, 4, 0} {
		var opts []Option
		if conc > 0 {
			opts = append(opts, WithConcurrency(conc))
		}
		for _, c := range cases {
			func() {
				defer func() {
					if p := recover(); p != nil {
						t.Errorf("conc %d, %s: the reader crashed: %v", conc, c.name, p)
					}
				}()
				z, err := NewReader(bytes.NewReader(c.stream), opts...)
				if err != nil {
					t.Fatalf("conc %d, %s: %v", conc, c.name, err)
				}
				var got []byte
				var first error
				buf := make([]byte, 700)
				for calls := 0; ; calls++ {
					if calls > 1000 {
						t.Errorf("conc %d, %s: Read keeps answering without data or error", conc, c.name)
						return
					}
					n, err := z.Read(buf)
					got = append(got, buf[:n]...)
					if err != nil {
						first = err
						break
					}
				}
				if c.failure {
					if first == io.EOF {
						t.Errorf("conc %d, %s: the damage was read as the end", conc, c.name)
					}
				} else if first != io.EOF || !bytes.Equal(got, c.want) {
					t.Errorf("conc %d, %s: %d bytes, %v", conc, c.name, len(got), first)
				}
				// Whatever ended it, the same answer again, no data.
				var one [1]byte
				for i := 0; i < 2; i++ {
					n, err := z.Read(one[:])
					if n != 0 || err != first {
						t.Errorf("conc %d, %s: Read after the end: %d, %v (first %v)", conc, c.name, n, err, first)
					}
				}
			}()
		}
	}
}
