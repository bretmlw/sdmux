package sdmux

import "unsafe"

// alignedBuffer returns a size-byte slice whose start is aligned to align
// bytes, for unbuffered (O_DIRECT, FILE_FLAG_NO_BUFFERING) I/O. The Go heap
// does not move objects, so the alignment holds for the slice's lifetime.
func alignedBuffer(size, align int) []byte {
	raw := make([]byte, size+align)
	off := 0
	if r := int(uintptr(unsafe.Pointer(&raw[0])) % uintptr(align)); r != 0 {
		off = align - r
	}
	return raw[off : off+size]
}
