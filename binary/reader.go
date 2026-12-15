package binary

import "io"

func ReadByte(reader io.Reader) (byte, error) {
	if b, ok := reader.(io.ByteReader); ok {
		return b.ReadByte()
	}
	var b [1]byte
	_, err := io.ReadFull(reader, b[:])
	return b[0], err
}
