package hdiffgo

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/bzip2"
	"compress/flate"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
	"strings"

	tinyuzgo "github.com/aesterial/tinyuz-go"
	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz/lzma"
)

type CompressionMode byte

const (
	NoComp CompressionMode = iota
	Zstd
	Zlib
	Bz2
	Lzma
	Lzma2
	Lz4
	Brotli
	TinyUZ
	CompressionUnsupported
)

func ParseCompression(str string) CompressionMode {
	switch strings.TrimSpace(strings.ToLower(str)) {
	case "", "nocomp", "none":
		return NoComp
	case "zstd", "ztd":
		return Zstd
	case "zlib", "pzlib":
		return Zlib
	case "bz2", "bzip2", "pbz2", "pbzip2":
		return Bz2
	case "lzma":
		return Lzma
	case "lzma2":
		return Lzma2
	case "lz4", "lz4hc":
		return Lz4
	case "brotli":
		return Brotli
	case "tuz", "tinyuz":
		return TinyUZ
	default:
		return CompressionUnsupported
	}
}

func (c CompressionMode) String() string {
	switch c {
	case NoComp:
		return ""
	case Zstd:
		return "zstd"
	case Zlib:
		return "zlib"
	case Lz4:
		return "lz4"
	case Brotli:
		return "brotli"
	case Bz2:
		return "bz2"
	case Lzma:
		return "lzma"
	case Lzma2:
		return "lzma2"
	case TinyUZ:
		return "tuz"
	default:
		return "unsupported"
	}
}

type clipStream struct {
	reader io.Reader
	close  func() error
	left   int64
	strict bool
	final  error
}

func (r *clipStream) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.left == 0 {
		if !r.strict {
			return 0, io.EOF
		}
		return 0, r.finish()
	}
	if r.strict && r.final != nil {
		return 0, r.final
	}
	if int64(len(p)) > r.left {
		p = p[:int(r.left)]
	}
	n, err := r.reader.Read(p)
	r.left -= int64(n)
	if err == io.EOF && r.left > 0 {
		err = io.ErrUnexpectedEOF
	}
	if r.strict {
		if err != nil {
			r.final = err
		}
		if r.left == 0 && err == nil {
			end_err := r.finish()
			if end_err != io.EOF {
				err = end_err
			}
		}
	}
	return n, err
}

func (r *clipStream) finish() error {
	if r.final == nil {
		var extra [1]byte
		n, err := io.ReadFull(r.reader, extra[:])
		if n != 0 {
			err = fmt.Errorf("decompressed output exceeds declared size: %w", ErrInvalidArgument)
		}
		r.final = err
	}
	return r.final
}

func (r *clipStream) Close() error {
	if r.close == nil {
		return nil
	}
	close := r.close
	r.close = nil
	return close()
}

func (c CompressionMode) decoder(reader io.Reader, raw_size int64) (io.ReadCloser, error) {
	if raw_size < 0 || reader == nil {
		return nil, ErrInvalidArgument
	}
	result := &clipStream{reader: reader, left: raw_size}
	switch c {
	case NoComp:
	case Zstd:
		decoder, err := zstd.NewReader(reader, zstd.WithDecoderMaxWindow(uint64(1)<<31), zstd.WithDecoderConcurrency(1))
		if err != nil {
			return nil, err
		}
		result.reader = decoder
		result.close = func() error {
			decoder.Close()
			return nil
		}
	case Zlib:
		var window_bits [1]byte
		if _, err := io.ReadFull(reader, window_bits[:]); err != nil {
			return nil, err
		}
		bits := int8(window_bits[0])
		if bits < -15 || bits >= 0 {
			return nil, fmt.Errorf("zlib window bits %d: %w", bits, ErrInvalidArgument)
		}
		decoder := flate.NewReader(reader)
		result.reader, result.close = decoder, decoder.Close
	case Bz2:
		result.reader = bzip2.NewReader(reader)
		result.strict = true
	case Lzma:
		var size [1]byte
		if _, err := io.ReadFull(reader, size[:]); err != nil {
			return nil, err
		}
		if size[0] != 5 {
			return nil, fmt.Errorf("lzma properties size %d: %w", size[0], ErrInvalidArgument)
		}
		var header [13]byte
		if _, err := io.ReadFull(reader, header[:5]); err != nil {
			return nil, err
		}
		binary.LittleEndian.PutUint64(header[5:], uint64(raw_size))
		decoder, err := lzma.NewReader(io.MultiReader(bytes.NewReader(header[:]), reader))
		if err != nil {
			return nil, err
		}
		result.reader = decoder
	case Lzma2:
		var prop [1]byte
		if _, err := io.ReadFull(reader, prop[:]); err != nil {
			return nil, err
		}
		dict_cap, err := lzma.DecodeDictCap(prop[0])
		if err != nil {
			return nil, err
		}
		dict_cap = min(dict_cap, max(int64(lzma.MinDictCap), raw_size))
		if uint64(dict_cap) > uint64(math.MaxInt) {
			return nil, ErrIntOverflow
		}
		decoder, err := (lzma.Reader2Config{DictCap: int(dict_cap)}).NewReader2(reader)
		if err != nil {
			return nil, err
		}
		result.reader = decoder
	case Brotli:
		result.reader = brotli.NewReader(reader)
	case Lz4:
		decoder, err := newLz4(reader, raw_size)
		if err != nil {
			return nil, err
		}
		result.reader = decoder
	case TinyUZ:
		const cache_size = 32 << 10
		dict_size, err := tinyuzgo.ReadDictSize(reader)
		if err != nil {
			return nil, err
		}
		dict_size = uint32(min(int64(dict_size), max(raw_size, 1)))
		decoder := &tinyuzgo.Stream{}
		if status := decoder.Open(reader, make([]byte, dict_size+cache_size), dict_size, cache_size); status != tinyuzgo.OkResult {
			return nil, status
		}
		result.reader = decoder
		result.strict = true
	default:
		return nil, fmt.Errorf("compression mode %d: %w", c, ErrUnsupported)
	}
	return result, nil
}

func (c CompressionMode) Decomp(reader io.Reader, length int64) (io.Reader, error) {
	return c.decoder(reader, length)
}

func OpenClip(diff io.ReaderAt, mode CompressionMode, offset int64, raw_size int64, compressed_size int64) (io.ReadCloser, error) {
	if diff == nil || offset < 0 || raw_size < 0 || compressed_size < 0 {
		return nil, ErrInvalidArgument
	}
	size := cmp.Or(compressed_size, raw_size)
	if size > math.MaxInt64-offset {
		return nil, ErrIntOverflow
	}
	section := io.NewSectionReader(diff, offset, size)
	if compressed_size == 0 {
		return NoComp.decoder(section, raw_size)
	}
	if mode == NoComp {
		return nil, fmt.Errorf("compressed clip has no compression plugin: %w", ErrInvalidArgument)
	}
	if mode == TinyUZ {
		return mode.decoder(section, raw_size)
	}
	buffer_size := int(max(int64(4*1024), min(compressed_size, int64(256*1024))))
	return mode.decoder(bufio.NewReaderSize(section, buffer_size), raw_size)
}

func GetClipStream(file *os.File, mode CompressionMode, start int64, length int64, compression_length int64, buffered bool) (io.Reader, int64, error) {
	reader, err := OpenClip(file, mode, start, length, compression_length)
	if err != nil {
		return nil, 0, err
	}
	size := cmp.Or(compression_length, length)
	if !buffered {
		return reader, size, nil
	}
	defer reader.Close()
	if uint64(length) > uint64(math.MaxInt) {
		return nil, 0, ErrIntOverflow
	}
	buffer := make([]byte, int(length))
	if _, err := io.ReadFull(reader, buffer); err != nil {
		return nil, 0, err
	}
	if compression_length > 0 {
		var extra [1]byte
		if _, err := reader.Read(extra[:]); err != io.EOF {
			return nil, 0, err
		}
	}
	return bytes.NewReader(buffer), size, nil
}
