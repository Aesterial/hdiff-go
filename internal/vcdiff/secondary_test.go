package vcdiff

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"testing"

	"github.com/ulikunitz/xz"
)

func makeLZMAStream(t *testing.T, data []byte, config xz.WriterConfig) ([]byte, int) {
	t.Helper()
	var buffer bytes.Buffer
	writer, err := config.NewWriter(&buffer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	stream := buffer.Bytes()
	index_size := (int(binary.LittleEndian.Uint32(stream[len(stream)-8:])) + 1) * 4
	return stream, len(stream) - 12 - index_size
}

func TestLZMASections(t *testing.T) {
	for _, check := range []byte{xz.None, xz.CRC32, xz.CRC64, xz.SHA256} {
		for _, finished := range []bool{false, true} {
			var decoder secondaryDecoder
			for i := range 3 {
				data := bytes.Repeat([]byte{byte(i), 'a', 'b', 'c'}, 257+i)
				stream, block_end := makeLZMAStream(t, data, xz.WriterConfig{DictCap: 4096, BlockSize: 97, CheckSum: check, NoCheckSum: check == xz.None})
				if !finished {
					stream = stream[:block_end]
					if i != 0 {
						stream = stream[xz.HeaderLen:]
					}
				}
				encoded := append(appendUint(nil, int64(len(data))), stream...)
				decoded, err := decoder.decode(2, encoded, int64(len(data)))
				if err != nil || !bytes.Equal(decoded, data) {
					t.Fatalf("check=%d finished=%t section=%d: %v", check, finished, i, err)
				}
			}
		}
	}
}

func TestLZMATails(t *testing.T) {
	data := bytes.Repeat([]byte("tail validation"), 73)
	stream, block_end := makeLZMAStream(t, data, xz.WriterConfig{DictCap: 4096})
	reject := func(encoded []byte, size int64) {
		t.Helper()
		var decoder secondaryDecoder
		encoded = append(appendUint(nil, size), encoded...)
		if _, err := decoder.decode(2, encoded, int64(len(data)+1)); err == nil {
			t.Fatal("invalid LZMA section accepted")
		}
	}
	for _, encoded := range [][]byte{stream, stream[:block_end]} {
		for _, size := range []int{len(data) - 1, len(data) + 1} {
			reject(encoded, int64(size))
		}
	}
	for length := block_end + 1; length < len(stream); length++ {
		reject(stream[:length], int64(len(data)))
	}
	for position := block_end - 8; position < len(stream); position++ {
		corrupt := bytes.Clone(stream)
		corrupt[position] ^= 1
		reject(corrupt, int64(len(data)))
	}
	for _, suffix := range [][]byte{{1}, {0}, {0, 0, 0}, stream} {
		reject(append(bytes.Clone(stream), suffix...), int64(len(data)))
	}
	stream_header := []byte{0xfd, '7', 'z', 'X', 'Z', 0, 0, 0}
	stream_header = binary.LittleEndian.AppendUint32(stream_header, crc32.ChecksumIEEE(stream_header[6:]))
	block_header := []byte{2, 0, 0x21, 1, 0, 0, 0, 0}
	block_header = binary.LittleEndian.AppendUint32(block_header, crc32.ChecksumIEEE(block_header))
	literal := []byte("abcdefg")
	block := append(bytes.Clone(block_header), 1, 0, byte(len(literal)-1))
	block = append(block, literal...)
	flushed_size := len(block)
	block = append(block, 0)
	for len(block)%4 != 0 {
		block = append(block, 0)
	}
	for length := 1; length < len(block); length++ {
		if length == flushed_size {
			continue
		}
		reject(append(bytes.Clone(stream_header), block[:length]...), int64(len(literal)))
	}
	for position := flushed_size; position < len(block); position++ {
		corrupt := append(bytes.Clone(stream_header), block...)
		corrupt[len(stream_header)+position] = 1
		reject(corrupt, int64(len(literal)))
	}
	var decoder secondaryDecoder
	for _, section := range [][]byte{append(bytes.Clone(stream_header), block[:flushed_size]...), append(bytes.Clone(block[flushed_size:]), block...)} {
		encoded := append(appendUint(nil, int64(len(literal))), section...)
		decoded, err := decoder.decode(2, encoded, int64(len(literal)))
		if err != nil || !bytes.Equal(decoded, literal) {
			t.Fatalf("sync-flushed LZMA section: %v", err)
		}
	}
}
