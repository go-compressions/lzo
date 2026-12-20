package lzo

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"testing"
)

// wordCorpus is the text of go-compressions/lzo#9: words from a 200-word
// vocabulary, picked with a skew towards the first ones, separated by spaces.
func wordCorpus(n int) []byte {
	r := rand.New(rand.NewPCG(7, 9))
	vocab := make([][]byte, 200)
	for i := range vocab {
		w := make([]byte, 3+r.IntN(8))
		for j := range w {
			w[j] = byte('a' + r.IntN(26))
		}
		vocab[i] = w
	}
	var plain []byte
	for len(plain) < n {
		w := vocab[int(float64(len(vocab))*r.Float64()*r.Float64())]
		plain = append(plain, w...)
		plain = append(plain, ' ')
	}
	return plain[:n]
}

// BenchmarkDecodeBlock times [DecodeBlock] alone, on blocks of 4 KiB (what
// btrfs and SquashFS read) and 128 KiB, compressed by this package's Compress:
// the word text of #9, Go sources, an executable and random bytes. MB/s is of
// decoded bytes; the cost of choosing the block is outside the loop.
func BenchmarkDecodeBlock(b *testing.B) {
	corpora := benchCorpora(b)
	corpora["words"] = wordCorpus(4 << 20)
	for _, name := range []string{"words", "gosrc", "exe", "random"} {
		src, ok := corpora[name]
		if !ok {
			continue
		}
		for _, bs := range []int{4 << 10, 128 << 10} {
			count := min(len(src)/bs, (4<<20)/bs)
			var packed []byte
			off := make([]int, count+1)
			for i := 0; i < count; i++ {
				packed = Compress(packed, src[i*bs:(i+1)*bs])
				off[i+1] = len(packed)
			}
			out := make([]byte, count*bs+16)
			b.Run(fmt.Sprintf("%s/%dK", name, bs>>10), func(b *testing.B) {
				// Check the decoded bytes once, outside the timed loop: a
				// benchmark of a decoder that returns garbage fast is worthless.
				for i := 0; i < count; i++ {
					if _, err := DecodeBlock(out[i*bs:(i+1)*bs], packed[off[i]:off[i+1]]); err != nil {
						b.Fatal(err)
					}
				}
				if !bytes.Equal(out[:count*bs], src[:count*bs]) {
					b.Fatal("DecodeBlock output differs from the source")
				}
				b.SetBytes(int64(count * bs))
				b.ReportAllocs()
				for b.Loop() {
					for i := 0; i < count; i++ {
						if _, err := DecodeBlock(out[i*bs:(i+1)*bs], packed[off[i]:off[i+1]]); err != nil {
							b.Fatal(err)
						}
					}
				}
				// After the loop: the first b.Loop() call resets the metrics.
				b.ReportMetric(float64(count*bs)/float64(len(packed)), "ratio")
			})
		}
	}
}
