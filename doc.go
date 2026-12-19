// Package lzo decodes and encodes the LZO1X compressed bytestream and the lzop
// (.lzo) container, in pure Go, with no cgo.
//
// # Provenance and licence
//
// This is an independent implementation written from a published prose
// description of the LZO1X bytestream — principally "LZO stream format as
// understood by Linux's LZO decompressor" by Willy Tarreau and Dave Rodgman,
// distributed as Documentation/staging/lzo.rst in the Linux source tree and
// published at https://docs.kernel.org/staging/lzo.html — cross-checked
// end-to-end against streams produced by the lzop(1) command-line tool,
// treated purely as a black box.
//
// No liblzo2 code, and no port or translation of liblzo2 code, was read,
// consulted or adapted. liblzo2 is GPL-2.0; this package is BSD-3-Clause, and
// the two must not be mixed. The lzop container layout was likewise derived
// from a field-by-field description plus empirical inspection of real .lzo
// files, not from lzop's sources.
//
// # The compressor
//
// This package used to be decoder-only, on the argument that nothing needs to
// write .lzo. That argument was wrong for one consumer: U-Boot uImage headers
// carry IH_COMP=lzo, whose payload is an lzop container (magic 89 4c 5a 4f),
// and go-binfmt/fwimg must be able to write such images, not only read them.
// So there is now an encoder: [Compress] writes one LZO1X block and [NewWriter]
// an lzop stream.
//
// It is a fast single-probe compressor in the role of LZO1X-1 (one hash of four
// bytes, one candidate per position, no search), written from the same Tarreau
// and Rodgman description as the decoder: the encoder reads the instruction
// table backwards, choosing for each match the instruction whose distance and
// length fields hold it. Its output is a valid LZO1X stream, not a reproduction
// of liblzo2's output, and the two differ byte for byte; the test is that every
// stream decodes, here and in lzop(1), to exactly the input. The lzop container
// header fields it writes (method 1, level 5, the versions) were read off a
// stream that lzop 1.04 wrote with no option, as a black box; its flags word
// is our own choice. Nothing from liblzo2, lzop's sources or the Linux lib/lzo/*.c was
// opened; they are GPL, and this package is BSD-3-Clause.
//
// The worst-case output size is [MaxCompressedLen]. lzop(1) refuses, on
// decompression, a block larger than 256 KiB ("block size too small"), which is
// why [DefaultBlockSize] is 256 KiB; [NewWriterSize] accepts up to the 64 MiB
// that [NewReader] reads, for consumers that do not use lzop to read.
//
// # The two layers
//
// [Decompress] decodes one LZO1X block. LZO1X blocks are not self-delimiting
// in their output length, so the caller must supply it; containers such as
// lzop store it alongside each block.
//
// [NewReader] decodes a whole lzop stream: it parses and checksum-verifies the
// file header, then walks the block list, decompressing each block and
// verifying its checksums.
//
// Methods 1 (LZO1X_1), 2 (LZO1X_1_15) and 3 (LZO1X_999) all decode with the
// same LZO1X decoder. They look like three formats and they are one: only the
// compressor differs — how hard it searches for matches — and every one of
// them emits the same instruction grammar. A decoder that special-cased them
// would be three copies of one thing.
//
// # Untrusted input
//
// An LZO1X length can grow 255-fold ([MaxExpansion]) and the lengths a caller
// passes to [Decompress], like the block lengths [NewReader] reads, come from
// headers an attacker can write. Both are checked against what the input could
// possibly produce, and against [DefaultMaxOutput], before any buffer is sized
// from them; [NewReader] also grows its payload buffer only as bytes arrive.
//
// # What is not supported
//
// LZO-RLE (bitstream version 1, the zram zero-run extension) is rejected
// rather than guessed at: no witness for it is available to verify against
// here, and a decoder that silently mis-decodes is worse than one that says
// no. lzop's delta filters and its extra-field header block are rejected for
// the same reason. Each returns a distinguishable error.
package lzo
