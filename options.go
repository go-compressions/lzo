package lzo

import "runtime"

// An Option configures [NewReader], [NewWriter] or [NewWriterSize].
type Option func(*options)

// maxConcurrency caps WithConcurrency so that a careless value cannot become a
// memory request of thousands of blocks.
const maxConcurrency = 256

type options struct {
	concurrency int
}

// WithConcurrency sets how many blocks a Reader or Writer processes at once.
// Blocks of an lzop stream are independent, so they are compressed and
// decompressed on separate goroutines and delivered in order; the bytes written
// and read are identical for every value.
//
// n = 1 is the serial path: no goroutine, no read-ahead, one block of buffers.
// n < 1 selects the default, runtime.GOMAXPROCS(0), which is also what an
// absent option means. The value is also the memory bound: at most n blocks are
// in flight (see the README for the formula).
//
// A Reader with n > 1 reads up to n blocks ahead of the caller, so on a slow
// source it may wait for later blocks before returning the first.
func WithConcurrency(n int) Option {
	return func(o *options) { o.concurrency = n }
}

func resolve(opts []Option) options {
	var o options
	for _, f := range opts {
		if f != nil {
			f(&o)
		}
	}
	if o.concurrency < 1 {
		o.concurrency = runtime.GOMAXPROCS(0)
	}
	o.concurrency = min(o.concurrency, maxConcurrency)
	return o
}
