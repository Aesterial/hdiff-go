package patch

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"io"

	hdiffgo "github.com/aesterial/hdiff-go"
	tinyuzgo "github.com/aesterial/tinyuz-go"
	"github.com/andybalholm/brotli"
	"github.com/dsnet/compress/bzip2"
	"github.com/klauspost/compress/zstd"
	"github.com/pierrec/lz4/v4"
	"github.com/ulikunitz/xz/lzma"
)

func compressSection(data []byte, mode hdiffgo.CompressionMode) ([]byte, error) {
	if mode == hdiffgo.NoComp || len(data) < 16 {
		return data, nil
	}
	var out bytes.Buffer
	var writer io.WriteCloser
	var err error
	switch mode {
	case hdiffgo.Zstd:
		writer, err = zstd.NewWriter(&out, zstd.WithEncoderConcurrency(1), zstd.WithEncoderLevel(zstd.SpeedDefault))
	case hdiffgo.Zlib:
		out.WriteByte(0xf1)
		writer, err = flate.NewWriter(&out, flate.DefaultCompression)
	case hdiffgo.Bz2:
		writer, err = bzip2.NewWriter(&out, &bzip2.WriterConfig{Level: min(9, len(data)/100000+1)})
	case hdiffgo.Lzma, hdiffgo.Lzma2:
		capacity := min(max(lzma.MinDictCap, len(data)), 8<<20)
		if mode == hdiffgo.Lzma {
			writer, err = (lzma.WriterConfig{DictCap: capacity, Size: int64(len(data))}).NewWriter(&out)
		} else {
			out.WriteByte(lzma.EncodeDictCap(int64(capacity)))
			writer, err = (lzma.Writer2Config{DictCap: capacity}).NewWriter2(&out)
		}
	case hdiffgo.Brotli:
		writer = brotli.NewWriterLevel(&out, 5)
	case hdiffgo.Lz4:
		block_size := min(len(data), 510<<10)
		block := make([]byte, lz4.CompressBlockBound(block_size))
		encoded := binary.LittleEndian.AppendUint32(nil, uint32(block_size))
		var compressor lz4.Compressor
		for pos := 0; pos < len(data); pos += block_size {
			chunk := data[pos : pos+min(block_size, len(data)-pos)]
			n, err := compressor.CompressBlock(chunk, block)
			if err != nil {
				return nil, err
			}
			if n == 0 || n+4 >= len(data)-len(encoded) {
				return data, nil
			}
			encoded = binary.LittleEndian.AppendUint32(encoded, uint32(n))
			encoded = append(encoded, block[:n]...)
		}
		return encoded, nil
	case hdiffgo.TinyUZ:
		writer, err = tinyuzgo.NewWriter(&out, nil)
	default:
		return nil, hdiffgo.ErrUnsupported
	}
	if err != nil {
		return nil, err
	}
	err = writeFull(writer, data)
	close_err := writer.Close()
	if err != nil {
		return nil, err
	}
	if close_err != nil {
		return nil, close_err
	}
	encoded := out.Bytes()
	if mode == hdiffgo.Lzma {
		copy(encoded[8:13], encoded[:5])
		encoded[7] = 5
		encoded = encoded[7:]
	}
	if len(encoded) >= len(data) {
		return data, nil
	}
	return encoded, nil
}
