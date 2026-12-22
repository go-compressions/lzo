<p align="center"><img src="https://raw.githubusercontent.com/go-compressions/brand/main/social/go-compressions-lzo.png" alt="go-compressions/lzo" width="720"></p>

# lzo

[![ci](https://github.com/go-compressions/lzo/actions/workflows/ci.yml/badge.svg)](https://github.com/go-compressions/lzo/actions/workflows/ci.yml)
![coverage](https://img.shields.io/badge/coverage-100%25-brightgreen)
[![Go Reference](https://pkg.go.dev/badge/github.com/go-compressions/lzo.svg)](https://pkg.go.dev/github.com/go-compressions/lzo)
[![License](https://img.shields.io/badge/License-BSD--3--Clause-blue.svg)](LICENSE)

A pure-Go (`CGO_ENABLED=0`) **decoder and encoder** for the **LZO1X**
compressed bytestream and the **lzop** (`.lzo`) container. The encoder is
described under *Compressing*; the decoder API is:

```go
func Decompress(src []byte, uncompressedLen int) ([]byte, error) // one LZO1X block
func DecodeBlock(dst, src []byte) (int, error)                   // into your own buffer
func NewReader(r io.Reader, opts ...Option) (io.Reader, error)   // an lzop stream
```

`DecodeBlock` allocates nothing and never reads or writes outside `src` and `dst`:
for a filesystem block whose exact size is known (SquashFS, btrfs). A block that
would write past `len(dst)` is `ErrShortDst`; a malformed one, or bytes left after
the end-of-stream marker, `ErrCorrupt`. `Decompress` is built on it. Common
instructions are decoded with 8- and 16-byte moves while both buffers are far
from their ends, exact paths otherwise.

Checked against blocks written by liblzo2 2.10 (`lzo1x_1_compress`, the encoder
the Linux kernel's squashfs and btrfs use; `testdata/liblzo2`, the raw corpora
regenerated in the test), fuzzed against the instrumented reference decoder in
this package (25M and 105M executions, no difference), and run against
`PROT_NONE` guard pages on both buffers. liblzo2 is used only as a black box: to
write those blocks and as the speed bar of a separate benchmark program, never
read or copied.

Single core, 128 KiB blocks, output MB/s (liblzo2 2.10 -O2, anchore/go-lzo
v0.1.1): Apple M4 Max text 2000 (liblzo2 1110, anchore 640), runs 16100 (4200,
1790), mixed 58000 (19600, 2210); 4 KiB blocks of text 10900 (5300, 1610). AMD
Ryzen 9 7950X: text 2000 (1150, 690), runs 12000 (4400, 1570), mixed 58000
(22500, 1670), 4 KiB 9400 (6000, 1410).

The btrfs read workload, 1024 pages of 4 KiB of a text-like corpus (200-word
vocabulary, ratio 1.88) compressed by liblzo2's `lzo1x_1_compress`, decoded by
`DecodeBlock` and by `lzo1x_decompress_safe` (through cgo, one call per
whole batch; `go test -tags liblzo2 -bench BtrfsPages`): Apple M4 Max, one core,
12 interleaved rounds, 1-minute load 23 (above the fleet's 8, so indicative),
liblzo2 1.06 GiB/s, `DecodeBlock` 1.85 GiB/s (1.7x liblzo2; 1.48 GiB/s before
the branch-reduced fast loop, 1.4x). On amd64 and arm64 the common
instructions run in an unchecked loop (`fast_unsafe.go`) that stays 32 bytes
of input and 64 of output away from the buffers' ends, so the proof that no
access leaves the buffers is the loop condition; other architectures, and the
`purego` build tag, use the same loop with ordinary indexing
(`fast_generic.go`). Opcode dispatch is the cost: the short match forms take
their length from `1 + t>>5` and the trailing literals are moved without
branching on their count.

## Licence, and why this was written from scratch

liblzo2 — the reference LZO implementation — is **GPL-2.0**. This package is
**BSD-3-Clause**, so no liblzo2 code, and no port or translation of liblzo2
code, was read, consulted or adapted.

It was written instead from a published prose description of the bytestream:

- **["LZO stream format as understood by Linux's LZO decompressor"](https://docs.kernel.org/staging/lzo.html)**
  by Willy Tarreau and Dave Rodgman — `Documentation/staging/lzo.rst` in the
  Linux tree. It gives the instruction table, the variable-length encoding, the
  distance formulas, the meaning of the *state* variable and the end-of-stream
  marker. Every rule in `lzo1x.go` comes from that table.
- the **`lzop(1)` command-line tool, used as a black box**: `lzop -c` writes the
  fixtures, `lzop -dc` reads them back, and every hand-built corner case in
  `testdata/crafted.json` had to be decompressed by lzop to exactly the expected
  bytes before it was allowed to become a fixture.

Reading a format description and checking the result against a black-box
reference is the whole method. The container layout was pinned down the same
way — field by field, then confirmed against real `.lzo` files, which is how
two mistakes in the working notes were caught (see *Two things worth
knowing*, below).

## Install

```sh
go get github.com/go-compressions/lzo
```

## Usage

```go
f, _ := os.Open("firmware.lzo")
r, err := lzo.NewReader(f)
if err != nil {
	log.Fatal(err) // not lzop, a filtered stream, a bad header checksum...
}
data, err := io.ReadAll(r)
```

```go
// A bare LZO1X block, whose output length the caller already knows.
plain, err := lzo.Decompress(block, 4096)
```

Errors are sentinel-wrapped, so a caller can tell the cases apart with
`errors.Is`: `ErrMagic` (not an lzop stream), `ErrHeader` (malformed or
truncated), `ErrChecksum`, `ErrUnsupported` (a filter, an extra field, a
non-LZO1X method, a stream needing a newer lzop), `ErrCorrupt` (a bad LZO1X
block), `ErrBitstreamVersion` (LZO-RLE) and `ErrTooLarge` (a requested output
above `DefaultMaxOutput`).

## Untrusted input

Lengths come from a container header somebody else wrote, and LZO1X expands up
to 255:1 (each extra length byte adds 255 — the kernel document says "the
compression ratio cannot exceed around 255:1"). Before v0.3.0:

- `Decompress(src, n)` allocated `n` as given: three bytes asking for 1 GiB
  allocated 1 GiB (measured with `TotalAlloc`).
- `NewReader` sized its buffers from the block header before reading the
  payload: a block claiming 64 MiB followed by 10 bytes allocated 64 MiB, and a
  100-byte block claiming 64 MiB allocated 64 MiB for output that could never be
  produced.

Now:

| bound | where | result |
| --- | --- | --- |
| `n > DefaultMaxOutput` (1 GiB) | `Decompress` | `ErrTooLarge`, before allocating |
| `n > MaxExpansion (255) × len(src)` | `Decompress` | `ErrCorrupt`, before allocating — such a block cannot exist |
| uncompressed length `> 255 ×` compressed length | `NewReader`, per block | `ErrHeader`, before any buffer is sized |
| compressed length claim | `NewReader`, per block | the payload buffer grows with the bytes that actually arrive (64 KiB, then doubling) |
| block size `> 64 MiB` | `NewReader` | `ErrHeader` (lzop's own maximum, unchanged) |

`FuzzExpansion` decodes into an output far above the bound and asserts that no
accepted block exceeds it, so the 255 is checked rather than trusted, and
`FuzzDecompress` no longer skips large lengths.

## Compressing

```go
func Compress(dst, src []byte) []byte                        // append one LZO1X block
func MaxCompressedLen(n int) int                             // worst case, -1 if it overflows int
func NewWriter(w io.Writer, opts ...Option) *Writer          // an lzop stream, 256 KiB blocks
func NewWriterSize(w io.Writer, size int, opts ...Option) (*Writer, error) // 1 byte .. 64 MiB blocks
func WithConcurrency(n int) Option                           // blocks in flight, see "Several cores"
```

This package was decoder-only at first. The reason it now writes is one
consumer: U-Boot uImage headers carry `IH_COMP=lzo`, whose payload is an lzop
container (magic `89 4c 5a 4f`), and `go-binfmt/fwimg` has to produce such
images, not only read them.

`Compress` is a fast, single-probe compressor in the role of LZO1X-1: a 12-bit
hash of four bytes (a 16 KiB table, resident in L1), one candidate per position, matches extended both ways, a
skip step through incompressible data. It emits literal runs and the M2, M3 and
M4 matches. Its output is **a valid LZO1X stream, not liblzo2's byte-for-byte
output**; it is accepted by `Decompress`, `DecodeBlock` and `lzop -d`, and
deterministic. The worst case is `n + n/16 + 67` bytes (`MaxCompressedLen`),
asserted by the tests. A `dst` with `MaxCompressedLen(len(src))` spare bytes is
never reallocated (0 allocations; the block lands in it), and the bytes of that
region past the returned slice are scratch the encoder may overwrite; nothing
beyond it is touched. `src` must not change while `Compress` runs.

On amd64 and arm64 the encoder is an unchecked loop (`compress_unsafe.go`):
raw loads and stores, the common literal and match shapes written in place, a
16-byte literal copy taken only while it fits under the bound, the next probe
issued before the current candidate is tested. Every load is inside `src` by
the loop condition and every store inside `dst`'s bound (tests run both ends
against `PROT_NONE` pages, with exact-capacity buffers and with a bound forced
to the output length). Other architectures and the `purego` tag use the
portable encoder (`compress.go`), which is also the byte-for-byte oracle of
the differential test and the fuzz target. Speed, AMD EPYC 7702, one core,
Go 1.27.5, 128 KiB blocks, `BenchmarkCompressImpl` -count 10, host load 1,
median: portable 346 and 256 MB/s, unchecked 447 and 328 MB/s on Go source and
an executable (1.29x and 1.28x; ratio unchanged, 3.81 and 1.84). `lzop -1`, a
black box, read 467 and 344 MB/s on the same two inputs in an earlier run
(lzo#19), and 351 and 236 MB/s in a later piped run by the security review of
#26, whose setup differs; against the earlier figures the encoder is at about
0.96x and 0.95x of `lzop -1`, against the later ones above it. The gap is not
closed (the variants were run one after the other, not round by round).
`Writer` stores a block verbatim when compressing does
not shrink it, writes the Adler-32 of each block's data, and refuses to write
after `Close` (`ErrClosed`). `lzop -d` rejects blocks above 256 KiB ("block size
too small"), so the default is exactly that; larger sizes are for readers that
are not lzop.

It was written from the same prose description as the decoder; the container
header values (method 1, level 5, the version fields) were read off a stream
lzop 1.04 wrote with no option, used as a black box; the flags word is our own
choice (Unix, Adler-32 of each block's data).
liblzo2, lzop's sources and Linux `lib/lzo/*.c` are GPL and were **not** opened.
Speed and ratio against `lzop -1` and `lzop -3` are in the pull request that
added it (`LZO_COMPARE_LZOP=1 go test -run TestCompareLzop` regenerates the
table).

## Several cores

lzop blocks are independent, so `NewWriter`, `NewWriterSize` and `NewReader`
take `WithConcurrency(n)`: up to `n` blocks are compressed, or checked and
decoded, at the same time and handed on in order. The default is
`runtime.GOMAXPROCS(0)`; `WithConcurrency(1)` is the plain serial path; values
below 1 mean the default and values above 256 are clamped.

- The stream written is **byte-identical** for every `n` (tested for several
  block sizes and write chunkings), and every checksum of the stream read is
  still verified: a damaged stream gives the same bytes and the same error as
  the serial reader (tested by flipping every byte and truncating at every
  length).
- Memory is bounded by `n` and the block size, not by the stream. The writer
  holds at most `n+1` jobs, each a block of input plus a block of output, so
  about `(n+1) × (B + MaxCompressedLen(B))` for block size `B`. The reader
  admits at most `max(n × 256 KiB, B)` of uncompressed bytes in flight (one
  block is always admitted, whatever its claimed size), with compressed bytes
  no larger than that. Buffers kept for reuse are at most 256 KiB each, two
  per job, so a stream that mixes 1 MiB blocks and small ones retains at most
  `(n+1) × 512 KiB` (`TestReaderRetentionIsBounded`). The previous block's output is released before the next one is decoded.
  Measured peak live heap decoding six valid 64 MiB blocks of zeros (the
  largest expansion), sampled after a forced collection
  (`TestConcurrentReaderPeakHeapUnderLimit`, under a 320 MiB limit): about
  64.5 MiB, one block, at `n=1`, 4, 32 and 256 (CI under `-race` saw 128.8
  MiB, two blocks, once at `n=256`). Without the forced collection a late
  collection shows as a third. The test allows one block at `n=1` and two
  above. The plain bytes held at each return of `Read` are checked on the
  structure, at `n` = 2, 4, 32 and 256 over blocks of 256 KiB to 16 MiB: never
  more than the larger of `n` x 256 KiB and one block
  (`TestConcurrentReaderHeldBytesBound`). A header
  that claims 64 MiB for a stream that then ends still costs only the bytes
  that arrived (`TestConcurrentReaderRefusesClaimBombs`), and 40 such blocks
  are refused at every `n` under a 200 MiB limit
  (`TestConcurrentReaderRefusesBombsUnderLimit`). The limits are set with
  `debug.SetMemoryLimit` in the tests, which is what `GOMEMLIMIT` sets; the
  address-space limit (`ulimit -v`) was exercised by the review of this
  change, not by a test.
- The concurrent reader reads up to `n` blocks ahead of the one being
  returned. The source is read on a goroutine of its own, so the reader never
  waits on a live source when it holds a block to hand out: a pipe that
  delivers one block and then pauses returns that block, as at `n=1`
  (`TestConcurrentReaderDoesNotWaitOnLiveSource`, and with half a header
  pending `TestReaderDoesNotHangOnPartialNextHeader`). Exactly the bytes of the
  stream are read, never past the end marker, at every `n`: what follows is
  left in the source (`TestReaderLeavesWhatFollowsTheStream`). A failure of the source or
  of the stream is returned when the reader reaches the block concerned, never
  earlier. **Ownership of the source** (a change from v0.6.0, where the source
  was read only inside `Read`): above `n=1`, between two `Read` calls the source
  belongs to the reader, which may be reading it; once `Read` has returned an
  error, `io.EOF` included, no read of the source is under way and none is
  started again (the error is returned after the source has answered the read
  in flight, so a block error is withheld until that read returns), so the
  source is the caller's again, without a race
  (`TestReaderLeavesTheSourceAfterAnError`, under `-race`, at `n` = 1, 2, 4,
  32 and the default). After a failure the source stands where `n=1` leaves
  it for a failure of the source itself; after a decode or checksum error
  above `n=1` its position is **unspecified**: it varies from run to run and
  can fall between a block header and its payload. A panic while decoding a block on a worker goroutine is returned
  as an error (`ErrCorrupt`); the same holds for the writer.
  The concurrent writer writes every finished block, in order, at the next
  `Write` and at `Flush`, so at most `n` blocks wait in the writer without
  having been compressed; it reports a failure of its destination at a later
  `Write`, `Flush` or `Close`, and writes nothing after it; the serial writer
  reports it at the call that failed. `Flush` writes the pending bytes as a
  shorter block and every block in flight; a stream flushed other than at a
  block boundary is a different, valid, stream. (A fault of the runtime
  itself, such as a bad access in an assembly kernel, cannot be recovered and
  ends the process; the tests run both ends of the encoder against
  `PROT_NONE` pages to exclude it.)
- Incompressible data, which the writer stores as is, does not speed up: the
  work per block is smaller than the cost of handing it to another core.

Measured on a 32-core amd64 VM (`offload-ccdps-4`, 8 cores granted, 1-minute
load 2.6 at the start), median of 11 interleaved rounds, MB/s of uncompressed
data, 256 KiB blocks. `lzop` 1.04 is the distro binary run as a process, on
one core: **lzop has no multi-thread mode**, so the rows with `n > 1` compare
this package on several cores with lzop on one, which is a throughput table and
not a parity claim. Issue #19 (the single-core compressor, 0.70x of `lzop -1`)
stays open.

| corpus (MB) | | lzop -1 / -d | n=1 | n=2 | n=4 | n=8 |
|---|---|---|---|---|---|---|
| Go source (33.6) | compress | 256 | 179 | 332 | 577 | 613 |
| | decompress | 263 | 649 | 854 | 1588 | 1330 |
| `go` binary (17.3) | compress | 194 | 132 | 251 | 465 | 473 |
| | decompress | 222 | 520 | 701 | 1258 | 1215 |
| random (16.8) | compress | 962 | 4006 | 3191 | 2850 | 3147 |
| | decompress | 1054 | 4067 | 3510 | 2584 | 2435 |

Single core (`n=1`, the first column of numbers): decompression is 2.5x lzop,
compression 0.70x (Go source) and 0.68x (binary), the figure #19 tracks; the
ratio is 3.81 against lzop's 3.53 (Go source) and 1.84 against 1.78. Random
data is stored by both and is a copy. Scaling stops at about 4 cores here; the
producer goroutine's copy of the input into the job buffers and, on decoding,
the source's own reads are serial, and no profile of that limit has been taken
yet. `LZO_MEASURE_PARALLEL=1 go test -run TestMeasureParallel -v` regenerates
the table (`LZO_CONCS=1,2,4,8` picks the values of `n`).

## How it works

**LZO1X.** The bytestream is a sequence of one-byte opcodes, each carrying a
match length, part of a distance and the number of literals that follow it. Five
instruction shapes cover the space:

| opcode | shape | meaning |
| --- | --- | --- |
| `0..15` | `0000LLLL` / `0000DDSS` | a literal run of 4 or more, **or** a 2-byte match within 1 KiB, **or** a 3-byte match 2..3 KiB back — which one depends on how many literals the previous instruction copied |
| `16..31` | `0001HLLL` + LE16 | a match 16..48 KiB back; distance 16384 means **end of stream** |
| `32..63` | `001LLLLL` + LE16 | a match within 16 KiB |
| `64..127` | `01LDDDSS` + byte | 3..4 bytes within 2 KiB |
| `128..255` | `1LLDDDSS` + byte | 5..8 bytes within 2 KiB |

A length field of zero switches to a continuation encoding: any number of `0x00`
bytes each adding 255, then one non-zero byte adding its value. The opening byte
of a block follows its own rule, because there is no output behind it to copy
from: above 17 it means a literal run of *byte*−17, and it is the only way a run
of 1 to 3 literals can be spelled.

**The container.** Nine magic bytes, then a big-endian header whose shape
depends on its own version field, then an Adler-32 or CRC-32 over that header,
then blocks: uncompressed length, compressed length, up to four optional
checksums, payload. A zero uncompressed length ends the stream.

**Methods 1, 2 and 3 are one format.** LZO1X_1, LZO1X_1_15 and LZO1X_999 differ
only in how hard the *compressor* searches; all three emit the same instruction
grammar and all three decode with the same decoder. It looks like three formats
and it is one.

## Two things worth knowing

**A block whose compressed length equals its uncompressed length is stored, not
compressed.** lzop falls back to storing whenever LZO1X would make a block
bigger, which incompressible input always does. A decoder that hands every block
to the LZO1X decompressor fails on the first random-bytes file it meets — and a
corpus without such a file will never say so. `rand.lzo` and `mixedstore.lzo`
exist for that, and the tests count the stored blocks they produce and fail if
the count is zero.

**lzop refuses a block whose compressed length is not *strictly* less than its
uncompressed length.** That is the same rule seen from the writer's side, and it
is why every hand-crafted block in `testdata/crafted.json` ends with cheap
padding: without it, lzop declines to read the fixture at all and cannot act as
a judge.

## Not supported

- **LZO-RLE** (bitstream version 1, the zram zero-run extension). No witness for
  it is available here, and a decoder that silently mis-decodes is worse than one
  that says no. `ErrBitstreamVersion`.
- **lzop's delta filters** (`lzop --filter=N`) and its **header extra field**.
  `ErrUnsupported`, with `testdata/text-filter1.lzo` as the real-world fixture.

## Tests

- **Every fixture's premise is asserted before it is judged.** `testdata/gen.sh`
  makes each `.lzo` with real lzop and requires `lzop -dc` to reproduce the
  source byte-for-byte before the fixture is kept. A generator that reports
  success without doing the work is worse than no generator.
- **The corpus is proved to reach the grammar, not assumed to.** The decoder
  counts each instruction class it decodes, and a test fails if any class was
  never reached. That is how the one class lzop's compressors never emit — the
  state-4 short match, 3 bytes from 2..3 KiB back — was found, and why
  `testdata/gen_crafted.py` exists.
- **The crafted cases are judged by lzop, not by this package.** Each is built by
  hand from the published description, wrapped in a container carrying the
  Adler-32 of the expected output, and handed to `lzop -dc`. A case lzop refuses,
  or decodes differently, fails the generator and never becomes a fixture.
- **Ablation.** Each rule of the encoding, the stored-block shortcut, the
  end-of-stream zero, the checksum choice and the big-endian reads were broken
  one at a time to confirm the suite notices. That sweep found a test that only
  looked like it tested the compressed-length guard.
- **100 % statement coverage**, gated in CI on four native and four emulated
  architectures (riscv64, loong64, ppc64le, s390x). Fixtures are embedded with
  `//go:embed`, because the emulated lanes run a cross-compiled test binary with
  no `testdata` beside it.

## Regenerating the corpus

```sh
sh testdata/gen.sh      # needs lzop(1) and python3
```
