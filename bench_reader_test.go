package lzo

import (
	"bytes"
	"io"
	"testing"
)

// BenchmarkReader decodes whole lzop streams of the benchCorpora inputs, written
// by this package's Writer: block parsing, the LZO1X decoder and the Adler-32 of
// each block, the way `lzop -d` spends its time. MB/s is of decoded bytes.
func BenchmarkReader(b *testing.B) {
	for name, src := range benchCorpora(b) {
		var stream bytes.Buffer
		w := NewWriter(&stream)
		if _, err := w.Write(src); err != nil {
			b.Fatal(err)
		}
		if err := w.Close(); err != nil {
			b.Fatal(err)
		}
		data := stream.Bytes()
		b.Run(name, func(b *testing.B) {
			b.SetBytes(int64(len(src)))
			b.ReportAllocs()
			for b.Loop() {
				z, err := NewReader(bytes.NewReader(data))
				if err != nil {
					b.Fatal(err)
				}
				if _, err := io.Copy(io.Discard, z); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
