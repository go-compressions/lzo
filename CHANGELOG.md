# Changelog

Versions follow [semver](https://semver.org); below v1, a breaking change bumps
the minor.

## Unreleased

### Changed

- `Compress` hashes into a 12-bit table (16 KiB, resident in L1) instead of a
  14-bit one (64 KiB): 1.28x faster on an x86-64 executable (52.7 to 41.3 ms for
  17.3 MB, one core of a Ryzen 9 7950X) for 2 % less ratio (1.834 to 1.796, still
  above `lzop -1`'s 1.777). Output blocks change; they remain valid LZO1X
  (lzo#19).
- `BenchmarkWriter`: the whole `Writer` over each corpus, with a ratio metric.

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
