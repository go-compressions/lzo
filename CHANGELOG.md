# Changelog

Versions follow [semver](https://semver.org); below v1, a breaking change bumps
the minor.

## v0.7.0 - 2026-12-23

### Added

- `WithConcurrency` and a variadic `...Option` on `NewWriter`, `NewWriterSize`
  and `NewReader`: lzop blocks are compressed, or verified and decoded, on
  several cores and emitted in order. The default is `runtime.GOMAXPROCS(0)`,
  `WithConcurrency(1)` is the serial path. The stream written is byte-identical
  for every value, every checksum is still verified, memory is bounded by the
  concurrency and the block size (formula in the README), and the reader keeps
  refusing block headers that claim more than the stream delivers.
- `Writer.Flush`: writes the pending bytes as a block and every block in
  flight, so the destination holds all that was written. With concurrency above
  1 a `Write` also writes the blocks that have finished, in order.
- With concurrency above 1 (now the default), a `Writer` reports a failure of
  its destination at a later `Write`, `Flush` or `Close`, not at the call that
  produced the block; a `Reader` reads up to `n` blocks ahead of the one it
  returns, reading the source on its own goroutine so it never waits on a live
  source for a block it already holds, and never reading past the end marker
  (whatever follows the stream is left in the source). Behaviour change from
  v0.6.0: above 1, between two `Read` calls the source belongs to the reader;
  once `Read` has returned an error no read of the source is under way or
  started again, so the caller owns it again; a block error is withheld until
  the read in flight returns, and after a decode or checksum failure the
  position of the source is unspecified (it varies from run to run and can fall
  between a block header and its payload). A panic on a worker goroutine comes back
  as an error. Retained buffers are at most 256 KiB and the previous block's
  output is released before the next is decoded. `WithConcurrency(1)` keeps the
  earlier behaviour exactly.

### Changed

- CI no longer runs on hosted macOS: the package has no darwin-specific code
  and arm64 is covered by the `ubuntu-24.04-arm` lane. The PROT_NONE guard-page
  tests, whose mmap/mprotect behaviour differs between systems, are run on a
  Mac by hand, and nothing enforces that run.

## v0.6.0 - 2026-12-22

The section was left under "Unreleased" when v0.6.0 was tagged; it is titled
here after the fact.

### Changed

- `Compress` runs an unchecked encoder on amd64 and arm64 (not under the
  `purego` tag): no bounds or capacity checks, the common literal and match
  shapes written in place, the next probe's hash issued before the current
  candidate is tested. Output is byte-identical to the portable encoder
  (differential test and fuzz target). 1.29x faster on Go source, 1.28x on
  an executable (AMD EPYC 7702, one core, median of 10).
- Contract, now documented on `Compress`: a `dst` with `MaxCompressedLen`
  spare bytes is used in place (0 allocations); the bytes past the result up to
  `len(dst)+MaxCompressedLen` are scratch, nothing beyond is written; `src`
  must not change during the call (a match is clamped to 4 bytes or more so the
  output bound holds even then).

### Added

- Tests of the unchecked encoder: PROT_NONE guard pages on both buffers,
  exact-capacity and tight-bound buffers, `emitMatch` and `emitLiterals`
  against the portable encoder, a committed fuzz corpus; a `purego` CI lane.

## v0.5.1 - 2026-12-20

### Changed

- The lzop `Reader` decodes blocks with the fast `DecodeBlock` instead of the
  instrumented reference decoder, which stays as the test oracle. Reading
  the streams this package's `Writer` now produces (`BenchmarkReader`, in
  library, one core of a Ryzen 9 7950X, median of 5 interleaved rounds): an
  x86-64 executable (17.3 MB) drops from 30.3 ms to 12.2 ms (571 to 1415 MB/s,
  2.5x), Go sources from 42.6 ms to 18.4 ms (788 to 1824 MB/s, 2.3x).
  Every refusal is unchanged: the same corrupt, truncated, oversized and
  checksum errors, enforced by the same bounds checks.
- `Compress` hashes into a 12-bit table (16 KiB, resident in L1) instead of a
  14-bit one (64 KiB), and its skip step through incompressible data grows as
  `(i-lit)>>6` instead of `>>5`. In library, one
  core of a Ryzen 9 7950X, the `Writer` over an x86-64 executable (17.3 MB) goes
  from 52.7 to 43.8 ms (1.20x) with the ratio 1.834 to 1.838, and over a tar of
  Go sources from 63.9 to 62.5 ms (1.02x) with the ratio 3.879 to 3.809 (1.8 %
  less). Output blocks change; they remain valid LZO1X (lzo#19).

### Added

- `BenchmarkReader`, `BenchmarkWriter` (the whole `Writer` over each corpus,
  with a ratio metric), tests for short-distance overlapping copies and for
  copies that end exactly on the last byte of the output buffer, and
  `Reader`-level tests for a block that decodes to more bytes than promised,
  for bytes after the end-of-stream marker, and for bitstream version 1.
- `TestCompressRatioFloor` pins the compressed size of two deterministic corpora
  within one percent of the 12-bit, `>>6` output. A 14-bit table (15 to 17 %
  smaller output), a skip shift of 5 (8.6 % bigger) and shifts of 7 and 8 (1.3
  and 1.4 % smaller) each fail it; other changes of the compressor that move the
  size by less than that are not caught.
- The nightly fuzz job passes `-fuzzminimizetime=10x` to `go test`: with the
  default, the engine can spend nearly all of `-fuzztime` minimising the large
  seeds of `FuzzDecodeBlockVsReference` and execute nothing.

## v0.5.0 - 2026-12-19

### Added

- `Compress(dst, src []byte) []byte`: a clean-room LZO1X-1-style compressor
  (single hash probe, M2/M3/M4 matches and literal runs). Its blocks decode with
  `Decompress`, `DecodeBlock` and `lzop -d`; the output is not byte-identical to
  liblzo2's.
- `MaxCompressedLen(n int) int`: the documented worst-case block size,
  `n + n/16 + 67`, or -1 when it does not fit an `int`.
- `Writer`, `NewWriter`, `NewWriterSize`, `DefaultBlockSize`, `ErrBlockSize`,
  `ErrClosed`: an lzop container writer (header version, method and level
  fields as lzop 1.04 writes them, flags our own; incompressible blocks stored;
  a second `Close` returns the first one's error). `Compress` requires `dst` and
  `src` not to overlap. The container `U-Boot` reads for
  uImage `IH_COMP=lzo`.
- Tests: a differential corpus judged by this package's decoder and by
  `lzop -dc`, a fuzz round trip (`FuzzCompressRoundTrip`, seeds committed), an
  instruction-class coverage check, the output bound asserted. Benchmarks:
  `BenchmarkCompress`, and `LZO_COMPARE_LZOP=1 go test -run TestCompareLzop`
  for the table against `lzop -1` and `lzop -3`.

- First external dependency: `github.com/go-simd/adler32 v0.3.0`, which
  computes the per-block Adler-32 of the lzop writer.

### Changed

- The package is no longer decoder-only: the "Decoder only" rationale in
  `doc.go` and the README is replaced by the reason the encoder exists
  (U-Boot uImage `IH_COMP=lzo`, for go-binfmt/fwimg).
