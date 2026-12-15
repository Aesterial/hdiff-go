package vcdiff

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"

	"github.com/ulikunitz/xz"
)

var errLZMASectionEnd = errors.New("VCDIFF LZMA section boundary")

type secondaryInput struct {
	bytes.Reader
	boundary bool
}

func (r *secondaryInput) Read(data []byte) (int, error) {
	if r.boundary && r.Len() == 0 && len(data) != 0 {
		return 0, errLZMASectionEnd
	}
	return r.Reader.Read(data)
}

type secondaryDecoder struct {
	input         secondaryInput
	lzma          *xz.Reader
	lzmaBlock     bool
	lzmaBlockSize int
	lzmaCheckSize int
	data          []byte
	fgk           *fgkDecoder
}

func (d *secondaryDecoder) scanLZMA(src []byte, size int64) (bool, error) {
	for len(src) != 0 {
		if !d.lzmaBlock {
			if src[0] == 0 {
				if size != 0 {
					return false, fmt.Errorf("VCDIFF LZMA section size: %w", ErrInvalid)
				}
				return true, nil
			}
			header_size := (int(src[0]) + 1) * 4
			if header_size > len(src) {
				return false, io.ErrUnexpectedEOF
			}
			src = src[header_size:]
			d.lzmaBlock = true
			d.lzmaBlockSize = 0
			continue
		}
		control := src[0]
		if control == 0 {
			tail_size := 1 + (-(d.lzmaBlockSize + 1) & 3) + d.lzmaCheckSize
			if tail_size > len(src) {
				return false, io.ErrUnexpectedEOF
			}
			src = src[tail_size:]
			d.lzmaBlock = false
			continue
		}
		header_size := 3
		if control >= 0x80 {
			header_size = 5
			if control >= 0xc0 {
				header_size++
			}
		} else if control != 1 && control != 2 {
			return false, fmt.Errorf("VCDIFF LZMA chunk: %w", ErrInvalid)
		}
		if header_size > len(src) {
			return false, io.ErrUnexpectedEOF
		}
		raw_size := int64(src[1])<<8 | int64(src[2])
		compressed_size := int(raw_size) + 1
		if control >= 0x80 {
			raw_size |= int64(control&31) << 16
			compressed_size = int(src[3])<<8 | int(src[4])
			compressed_size++
		}
		raw_size++
		if raw_size > size {
			return false, fmt.Errorf("VCDIFF LZMA section size: %w", ErrInvalid)
		}
		chunk_size := header_size + compressed_size
		if chunk_size > len(src) {
			return false, io.ErrUnexpectedEOF
		}
		size -= raw_size
		d.lzmaBlockSize = (d.lzmaBlockSize + chunk_size) & 3
		src = src[chunk_size:]
	}
	if size != 0 {
		return false, fmt.Errorf("VCDIFF LZMA section size: %w", ErrInvalid)
	}
	return false, nil
}

func (d *secondaryDecoder) decode(id byte, src []byte, raw_limit int64) ([]byte, error) {
	d.input.Reset(src)
	d.input.boundary = false
	size, err := readUint(&d.input)
	if err != nil {
		return nil, err
	}
	if size == 0 || size > raw_limit || size > math.MaxInt || d.input.Len() == 0 {
		return nil, fmt.Errorf("VCDIFF secondary size: %w", ErrInvalid)
	}
	switch id {
	case 1:
		return decodeDJW(src[len(src)-d.input.Len():], size)
	case 2:
		if d.lzma == nil {
			stream_header := src[len(src)-d.input.Len():]
			d.lzma, err = xz.NewReader(&d.input)
			if err != nil {
				return nil, err
			}
			switch stream_header[7] & 15 {
			case xz.CRC32:
				d.lzmaCheckSize = 4
			case xz.CRC64:
				d.lzmaCheckSize = 8
			case xz.SHA256:
				d.lzmaCheckSize = 32
			default:
				d.lzmaCheckSize = 0
			}
		}
		finished, err := d.scanLZMA(src[len(src)-d.input.Len():], size)
		if err != nil {
			return nil, err
		}
		d.input.boundary = !finished && !d.lzmaBlock
		if size <= 8<<20 || size <= int64(cap(d.data)) {
			d.data = slices.Grow(d.data[:0], int(size))[:size]
			_, err = io.ReadFull(d.lzma, d.data)
		} else {
			d.data, err = io.ReadAll(io.LimitReader(d.lzma, size))
		}
		if err != nil {
			return nil, err
		}
		if finished || d.input.boundary {
			var probe [1]byte
			n, tail_err := d.lzma.Read(probe[:])
			if tail_err != io.EOF && tail_err != errLZMASectionEnd && tail_err != nil {
				return nil, tail_err
			}
			if n != 0 || finished && tail_err != io.EOF || !finished && tail_err != errLZMASectionEnd {
				return nil, fmt.Errorf("VCDIFF LZMA section size: %w", ErrInvalid)
			}
			if finished {
				d.lzma = nil
			}
		}
		if int64(len(d.data)) != size || d.input.Len() != 0 {
			return nil, fmt.Errorf("VCDIFF LZMA section size: %w", ErrInvalid)
		}
		return d.data, nil
	case 16:
		if d.fgk == nil {
			d.fgk = &fgkDecoder{}
		}
		return d.fgk.decode(src[len(src)-d.input.Len():], size)
	default:
		return nil, fmt.Errorf("VCDIFF secondary compressor %d: %w", id, ErrUnsupported)
	}
}
