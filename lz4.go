package hdiffgo

import (
	"encoding/binary"
	"io"

	"github.com/pierrec/lz4/v4"
)

type lz4Reader struct {
	reader io.Reader
	code   []byte
	data   []byte
	dict   []byte
	offset int
	end    int
	left   int64
}

func newLz4(reader io.Reader, size int64) (*lz4Reader, error) {
	var header [4]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return nil, err
	}
	block := binary.LittleEndian.Uint32(header[:])
	if block == 0 || block >= 64<<20 {
		return nil, ErrInvalidArgument
	}
	return &lz4Reader{reader: reader, code: make([]byte, lz4.CompressBlockBound(int(block))), data: make([]byte, int(block)), dict: make([]byte, 0, 64<<10), left: size}, nil
}

func (r *lz4Reader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.offset == r.end {
		if r.left == 0 {
			return 0, io.EOF
		}
		if err := r.next(); err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return 0, err
		}
	}
	n := copy(p, r.data[r.offset:r.end])
	r.offset += n
	return n, nil
}

func (r *lz4Reader) next() error {
	var header [4]byte
	if _, err := io.ReadFull(r.reader, header[:]); err != nil {
		return err
	}
	code := binary.LittleEndian.Uint32(header[:])
	if code == 0 || uint64(code) > uint64(len(r.code)) {
		return ErrInvalidArgument
	}
	c := r.code[:int(code)]
	if _, err := io.ReadFull(r.reader, c); err != nil {
		return err
	}
	n, err := lz4.UncompressBlockWithDict(c, r.data, r.dict)
	if err != nil {
		return err
	}
	if n <= 0 || int64(n) > r.left {
		return ErrInvalidArgument
	}
	if n >= 64<<10 {
		r.dict = append(r.dict[:0], r.data[n-64<<10:n]...)
	} else {
		overflow := len(r.dict) + n - 64<<10
		if overflow > 0 {
			copy(r.dict, r.dict[overflow:])
			r.dict = r.dict[:len(r.dict)-overflow]
		}
		r.dict = append(r.dict, r.data[:n]...)
	}
	r.offset = 0
	r.end = n
	r.left -= int64(n)
	return nil
}
