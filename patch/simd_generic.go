//go:build !amd64 || purego

package patch

func addBytes(dst []byte, src []byte) {
	addBytesGo(dst, src)
}

func addByte(dst []byte, value byte) {
	addByteGo(dst, value)
}
