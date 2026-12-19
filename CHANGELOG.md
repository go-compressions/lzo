# Changelog

Versions follow [semver](https://semver.org); below v1, a breaking change bumps
the minor.

## Unreleased

### Changed

- The lzop `Reader` decodes blocks with the fast `DecodeBlock` instead of the
  instrumented reference decoder, which stays as the test oracle. Reading
  an executable's worth of blocks (`BenchmarkReader/exe`, one core) drops from
  30.5 ms to 12.4 ms (566 to 1396 MB/s), Go sources from 43.5 ms to 18.7 ms.
  Every refusal is unchanged: the same corrupt, truncated, oversized and
  checksum errors, enforced by the same bounds checks.

### Added

- `BenchmarkReader`, tests for short-distance overlapping copies and for copies
  that end exactly on the last byte of the output buffer.

- `Compress` hashes into a 12-bit table (16 KiB, resident in L1) instead of a
  14-bit one (64 KiB), and its skip step through incompressible data grows as
  `(i-lit)>>6` instead of `>>5`. In library, one
  core of a Ryzen 9 7950X, the `Writer` over an x86-64 executable (17.3 MB) goes
  from 52.7 to 43.8 ms (1.20x) with the ratio 1.834 to 1.838, and over a tar of
  Go sources from 63.9 to 62.5 ms (1.02x) with the ratio 3.879 to 3.809 (1.8 %
  less). Output blocks change; they remain valid LZO1X (lzo#19).
- `BenchmarkWriter`: the whole `Writer` over each corpus, with a ratio metric.
- `TestCompressRatioFloor` pins the compressed size of two deterministic corpora,
  so a change of `hashBits` or of the skip shift cannot go unnoticed.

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
