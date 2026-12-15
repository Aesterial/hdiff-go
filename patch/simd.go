package patch

func addBytesGo(dst []byte, src []byte) {
	for i := range dst {
		dst[i] += src[i]
	}
}

func addByteGo(dst []byte, value byte) {
	for i := range dst {
		dst[i] += value
	}
}
