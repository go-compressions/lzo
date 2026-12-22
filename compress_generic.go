//go:build !((amd64 || arm64) && !purego)

package lzo

// compress is the portable encoder where the unchecked one is not built.
func compress(dst, src []byte) []byte { return compressGo(dst, src) }
