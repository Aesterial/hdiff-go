package vcdiff

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/adler32"
	"io"
	"math"
	"slices"
)

var ErrUnsupported = errors.New("unsupported VCDIFF feature")
var ErrInvalid = errors.New("invalid VCDIFF data")

type Info struct {
	HeaderSize  int64
	NewSize     int64
	WindowCount int64
	Version     byte
	Secondary   byte
	Checksum    bool
	UsesTarget  bool
}

type parser struct {
	reader   io.ReadSeeker
	size     int64
	position int64
	buffer   *bufio.Reader
	table    [256][2]instruction
	nearSize int
	sameSize int
	nested   bool
}

type window struct {
	indicator        byte
	deltaIndicator   byte
	sourceSize       int64
	sourcePosition   int64
	targetSize       int64
	sectionPositions [3]int64
	sectionSizes     [3]int64
	checksum         uint32
	end              int64
}

func readUint(reader io.ByteReader) (int64, error) {
	var value int64
	for range 9 {
		b, err := reader.ReadByte()
		if err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return 0, err
		}
		if value > math.MaxInt64>>7 {
			return 0, fmt.Errorf("VCDIFF integer overflow: %w", ErrInvalid)
		}
		value = value<<7 | int64(b&127)
		if b&128 == 0 {
			return value, nil
		}
	}
	return 0, fmt.Errorf("VCDIFF integer overflow: %w", ErrInvalid)
}

func (p *parser) ReadByte() (byte, error) {
	if p.position >= p.size {
		return 0, io.EOF
	}
	if p.buffer == nil {
		p.buffer = bufio.NewReaderSize(p.reader, 4096)
	}
	value, err := p.buffer.ReadByte()
	if err == nil {
		p.position++
	}
	return value, err
}

func (p *parser) skip(length int64) error {
	if length < 0 || length > p.size-p.position {
		return io.ErrUnexpectedEOF
	}
	position, err := p.reader.Seek(p.position+length, io.SeekStart)
	if err != nil {
		return err
	}
	if position != p.position+length {
		return ErrInvalid
	}
	p.position = position
	if p.buffer != nil {
		p.buffer.Reset(p.reader)
	}
	return nil
}

func (p *parser) header() (Info, error) {
	var info Info
	p.table = defaultTable()
	p.nearSize = 4
	p.sameSize = 3
	for _, want := range [3]byte{0xd6, 0xc3, 0xc4} {
		value, err := p.ReadByte()
		if err != nil {
			return info, io.ErrUnexpectedEOF
		}
		if value != want {
			return info, fmt.Errorf("VCDIFF magic: %w", ErrInvalid)
		}
	}
	version, err := p.ReadByte()
	if err != nil {
		return info, io.ErrUnexpectedEOF
	}
	if version != 0 && version != 'S' {
		return info, fmt.Errorf("VCDIFF version %d: %w", version, ErrUnsupported)
	}
	info.Version = version
	indicator, err := p.ReadByte()
	if err != nil {
		return info, io.ErrUnexpectedEOF
	}
	if indicator & ^byte(7) != 0 {
		return info, fmt.Errorf("VCDIFF header flags: %w", ErrInvalid)
	}
	if indicator&1 != 0 {
		info.Secondary, err = p.ReadByte()
		if err != nil {
			return info, io.ErrUnexpectedEOF
		}
	}
	if indicator&2 != 0 {
		if p.nested {
			return info, fmt.Errorf("nested VCDIFF custom code table: %w", ErrInvalid)
		}
		if err := p.readCodeTable(info); err != nil {
			return info, err
		}
	}
	if indicator&4 != 0 {
		length, err := readUint(p)
		if err != nil {
			return info, err
		}
		if err := p.skip(length); err != nil {
			return info, err
		}
	}
	return info, nil
}

func (p *parser) next(info Info, produced int64) (window, error) {
	var result window
	indicator, err := p.ReadByte()
	if err != nil {
		return result, err
	}
	result.indicator = indicator
	if indicator & ^byte(7) != 0 || indicator&3 == 3 {
		return result, fmt.Errorf("VCDIFF window flags: %w", ErrInvalid)
	}
	if indicator&3 != 0 {
		result.sourceSize, err = readUint(p)
		if err != nil {
			return result, err
		}
		result.sourcePosition, err = readUint(p)
		if err != nil {
			return result, err
		}
		if result.sourceSize > math.MaxInt64-result.sourcePosition {
			return result, fmt.Errorf("VCDIFF source range: %w", ErrInvalid)
		}
		if indicator&2 != 0 && (result.sourcePosition > produced || result.sourceSize > produced-result.sourcePosition) {
			return result, fmt.Errorf("VCDIFF target source range: %w", ErrInvalid)
		}
	}
	delta_size, err := readUint(p)
	if err != nil {
		return result, err
	}
	if delta_size > p.size-p.position {
		return result, io.ErrUnexpectedEOF
	}
	result.end = p.position + delta_size
	result.targetSize, err = readUint(p)
	if err != nil {
		return result, err
	}
	if result.targetSize > math.MaxInt64-produced || result.sourceSize > math.MaxInt64-result.targetSize {
		return result, fmt.Errorf("VCDIFF target size overflow: %w", ErrInvalid)
	}
	result.deltaIndicator, err = p.ReadByte()
	if err != nil {
		return result, io.ErrUnexpectedEOF
	}
	if result.deltaIndicator & ^byte(7) != 0 || result.deltaIndicator != 0 && info.Secondary == 0 {
		return result, fmt.Errorf("VCDIFF section compression flags: %w", ErrInvalid)
	}
	for i := range result.sectionSizes {
		result.sectionSizes[i], err = readUint(p)
		if err != nil {
			return result, err
		}
	}
	if indicator&4 != 0 {
		if info.Version == 'S' {
			checksum, err := readUint(p)
			if err != nil {
				return result, err
			}
			if checksum > math.MaxUint32 {
				return result, fmt.Errorf("VCDIFF checksum overflow: %w", ErrInvalid)
			}
			result.checksum = uint32(checksum)
		} else {
			var checksum [4]byte
			for i := range checksum {
				checksum[i], err = p.ReadByte()
				if err != nil {
					return result, io.ErrUnexpectedEOF
				}
			}
			result.checksum = binary.BigEndian.Uint32(checksum[:])
		}
	}
	position := p.position
	for i, size := range result.sectionSizes {
		result.sectionPositions[i] = position
		if position > result.end || size > result.end-position {
			return result, fmt.Errorf("VCDIFF section size: %w", ErrInvalid)
		}
		position += size
	}
	if position != result.end {
		return result, fmt.Errorf("VCDIFF delta size: %w", ErrInvalid)
	}
	return result, nil
}

func Inspect(reader io.ReadSeeker, size int64) (info Info, err error) {
	if reader == nil || size < 0 {
		return info, ErrInvalid
	}
	position, err := reader.Seek(0, io.SeekCurrent)
	if err != nil {
		return info, err
	}
	defer func() {
		_, restore_err := reader.Seek(position, io.SeekStart)
		err = errors.Join(err, restore_err)
	}()
	if _, err := reader.Seek(0, io.SeekStart); err != nil {
		return info, err
	}
	p := parser{reader: reader, size: size}
	info, err = p.header()
	if err != nil {
		return info, err
	}
	info.HeaderSize = p.position
	for p.position < size {
		window, read_err := p.next(info, info.NewSize)
		if read_err != nil {
			return info, read_err
		}
		info.NewSize += window.targetSize
		info.WindowCount++
		info.Checksum = info.Checksum || window.indicator&4 != 0
		info.UsesTarget = info.UsesTarget || window.indicator&2 != 0
		if err := p.skip(window.end - p.position); err != nil {
			return info, err
		}
	}
	return info, nil
}

func Apply(diff io.ReaderAt, diff_size int64, old io.ReaderAt, old_size int64, out io.Writer, uses_target bool, new_size int64) error {
	return apply(diff, diff_size, old, old_size, out, uses_target, new_size, false)
}

func apply(diff io.ReaderAt, diff_size int64, old io.ReaderAt, old_size int64, out io.Writer, uses_target bool, new_size int64, nested bool) error {
	if diff == nil || old == nil || out == nil || diff_size < 0 || old_size < 0 || new_size < 0 {
		return ErrInvalid
	}
	p := parser{reader: io.NewSectionReader(diff, 0, diff_size), size: diff_size, nested: nested}
	info, err := p.header()
	if err != nil {
		return err
	}
	var codecs [3]secondaryDecoder
	var history []byte
	var output_buffer *bytes.Buffer
	var output_start int
	if uses_target {
		output_buffer, _ = out.(*bytes.Buffer)
		if output_buffer != nil {
			output_start = output_buffer.Len()
		}
	}
	var produced int64
	var section_buffers [3]*bufio.Reader
	decoder := windowDecoder{near: make([]int64, p.nearSize), same: make([]int64, p.sameSize*256)}
	for p.position < diff_size {
		window, err := p.next(info, produced)
		if err != nil {
			return err
		}
		if window.targetSize > new_size-produced {
			return fmt.Errorf("VCDIFF output exceeds declared size: %w", ErrInvalid)
		}
		if window.targetSize > math.MaxInt {
			return fmt.Errorf("VCDIFF window size overflow: %w", ErrInvalid)
		}
		var source io.ReaderAt = old
		if window.indicator&1 != 0 && (window.sourcePosition > old_size || window.sourceSize > old_size-window.sourcePosition) {
			return fmt.Errorf("VCDIFF old source range: %w", ErrInvalid)
		}
		if window.indicator&2 != 0 {
			if !uses_target {
				return fmt.Errorf("VCDIFF target history required: %w", ErrInvalid)
			}
			if output_buffer != nil {
				history = output_buffer.Bytes()[output_start:]
			}
			source = bytes.NewReader(history)
		}
		interleaved := info.Version == 'S' && window.sectionSizes[0] == 0 && window.sectionSizes[2] == 0
		decoder.window = window
		decoder.source = source
		decoder.target = decoder.target[:0]
		decoder.nextSlot = 0
		clear(decoder.near)
		clear(decoder.same)
		for i := range decoder.sections {
			var reader io.Reader = io.NewSectionReader(diff, window.sectionPositions[i], window.sectionSizes[i])
			if window.deltaIndicator&(1<<i) != 0 {
				compressed, err := io.ReadAll(reader)
				if err != nil {
					return err
				}
				multiplier := int64(1)
				if i == 1 {
					multiplier = 10
					if interleaved {
						multiplier = 20
					}
				} else if i == 2 {
					multiplier = 9
				}
				raw_limit := int64(math.MaxInt64)
				if window.targetSize <= math.MaxInt64/multiplier {
					raw_limit = window.targetSize * multiplier
				}
				data, err := codecs[i].decode(info.Secondary, compressed, raw_limit)
				if err != nil {
					return err
				}
				reader = bytes.NewReader(data)
			}
			if section_buffers[i] == nil {
				section_buffers[i] = bufio.NewReaderSize(reader, 4096)
			} else {
				section_buffers[i].Reset(reader)
			}
			decoder.sections[i] = section_buffers[i]
		}
		if interleaved {
			decoder.sections[0] = decoder.sections[1]
			decoder.sections[2] = decoder.sections[1]
		}
		decoder.target = slices.Grow(decoder.target, min(int(window.targetSize), 8<<20))
		data, err := decoder.decode(p.table)
		if err != nil {
			return err
		}
		for i, reader := range decoder.sections {
			if interleaved && i != 1 {
				continue
			}
			if _, err := reader.ReadByte(); err != io.EOF {
				if err == nil {
					return fmt.Errorf("unused VCDIFF section data: %w", ErrInvalid)
				}
				return err
			}
		}
		if window.indicator&4 != 0 {
			checksum := adler32.Checksum(data)
			if info.Version == 'S' {
				a := ((checksum & 65535) + 65520) % 65521
				b := ((checksum >> 16) + 65521 - uint32(len(data)%65521)) % 65521
				checksum = b<<16 | a
			}
			if checksum != window.checksum {
				return fmt.Errorf("VCDIFF Adler32 mismatch: %w", ErrInvalid)
			}
		}
		n, err := out.Write(data)
		if err != nil {
			return err
		}
		if n != len(data) {
			return io.ErrShortWrite
		}
		if uses_target && output_buffer == nil {
			if len(data) > math.MaxInt-len(history) {
				return fmt.Errorf("VCDIFF history size overflow: %w", ErrInvalid)
			}
			history = append(history, data...)
		}
		produced += int64(len(data))
		if err := p.skip(window.end - p.position); err != nil {
			return err
		}
	}
	if produced != new_size {
		return io.ErrUnexpectedEOF
	}
	return nil
}
