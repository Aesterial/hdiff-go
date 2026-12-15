//go:build amd64 && !purego

package patch

import "golang.org/x/sys/cpu"

func addBytes(dst []byte, src []byte) {
	if len(dst) < 32 {
		addBytesGo(dst, src)
		return
	}
	_ = src[len(dst)-1]
	n := len(dst) &^ 15
	if cpu.X86.HasAVX2 && len(dst) >= 64 {
		n = len(dst) &^ 31
		addBytesAVX2(&dst[0], &src[0], uintptr(n))
	} else {
		addBytesSSE2(&dst[0], &src[0], uintptr(n))
	}
	addBytesGo(dst[n:], src[n:])
}

func addByte(dst []byte, value byte) {
	if len(dst) < 32 {
		addByteGo(dst, value)
		return
	}
	word := uint64(value) * 0x0101010101010101
	n := len(dst) &^ 15
	if cpu.X86.HasAVX2 && len(dst) >= 64 {
		n = len(dst) &^ 31
		addByteAVX2(&dst[0], word, uintptr(n))
	} else {
		addByteSSE2(&dst[0], word, uintptr(n))
	}
	addByteGo(dst[n:], value)
}

//go:noescape
func addBytesSSE2(dst *byte, src *byte, n uintptr)

//go:noescape
func addBytesAVX2(dst *byte, src *byte, n uintptr)

//go:noescape
func addByteSSE2(dst *byte, word uint64, n uintptr)

//go:noescape
func addByteAVX2(dst *byte, word uint64, n uintptr)
