//go:build (amd64 || arm64) && !purego && unix

package lzo

import (
	"bytes"
	"syscall"
	"testing"
)

// guardedMem returns size bytes (rounded up to a page) that end flush against a
// PROT_NONE page.
func guardedMem(t testing.TB, size int) []byte {
	t.Helper()
	page := syscall.Getpagesize()
	size = (size + page - 1) / page * page
	m, err := syscall.Mmap(-1, 0, size+page, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	if err != nil {
		t.Skip("mmap:", err)
	}
	if err := syscall.Mprotect(m[size:], syscall.PROT_NONE); err != nil {
		t.Skip("mprotect:", err)
	}
	t.Cleanup(func() { syscall.Munmap(m) })
	return m[:size]
}

// The unchecked encoder reads src through raw pointers and writes dst 16 bytes
// at a time: with src and dst each ending flush against a PROT_NONE page, one
// byte read past src or written past cap(dst) is a SIGSEGV. dst has exactly
// MaxCompressedLen spare bytes, the documented size, and no slack.
func TestCompressUnsafeStaysInsideBuffers(t *testing.T) {
	srcMem, dstMem := guardedMem(t, 1<<17), guardedMem(t, MaxCompressedLen(1<<17)+64)
	edgeInputs(func(name string, b []byte) {
		n := len(b)
		src := srcMem[len(srcMem)-n : len(srcMem) : len(srcMem)]
		copy(src, b)
		room := MaxCompressedLen(n)
		dst := dstMem[len(dstMem)-room : len(dstMem)-room : len(dstMem)]
		got := compress(dst, src)
		if &got[0] != &dstMem[len(dstMem)-room] {
			t.Fatalf("%s/%d: reallocated", name, n)
		}
		if !bytes.Equal(got, compressGo(nil, b)) {
			t.Fatalf("%s/%d: differs from the portable encoder", name, n)
		}
	})
}

// The same with a bound that is exactly the output size: the end of the block
// sits on the guard page, so the wide literal copy must not run there.
func TestCompressUnsafeTightBoundStaysInsideBuffers(t *testing.T) {
	srcMem, dstMem := guardedMem(t, 1<<17), guardedMem(t, MaxCompressedLen(1<<17)+64)
	old := compressBound
	defer func() { compressBound = old }()
	edgeInputs(func(name string, b []byte) {
		n := len(b)
		want := compressGo(nil, b)
		compressBound = func(int) int { return len(want) }
		src := srcMem[len(srcMem)-n : len(srcMem) : len(srcMem)]
		copy(src, b)
		dst := dstMem[len(dstMem)-len(want) : len(dstMem)-len(want) : len(dstMem)]
		if got := compress(dst, src); !bytes.Equal(got, want) {
			t.Fatalf("%s/%d: differs under a tight bound", name, n)
		}
	})
}
