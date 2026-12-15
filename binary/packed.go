package binary

import (
	"errors"
	"io"
	"math"
	"strings"
)

var (
	ErrInvalidTagBits  = errors.New("invalid tag bits provided")
	ErrIntOverflow     = errors.New("integer overflow")
	ErrInvalidArgument = errors.New("invalid argument")
)

func ReadTagged(reader io.Reader, bits byte) (value int64, tag byte, err error) {
	if bits > 7 {
		return 0, 0, ErrInvalidTagBits
	}
	b, err := ReadByte(reader)
	if err != nil {
		return 0, 0, err
	}
	tag = b >> (8 - bits)
	flag := byte(1 << (7 - bits))
	value = int64(b & (flag - 1))
	more := b&flag != 0
	for more {
		b, err = ReadByte(reader)
		if err != nil {
			return 0, 0, err
		}
		if value > math.MaxInt64>>7 {
			return 0, 0, ErrIntOverflow
		}
		value = (value << 7) | int64(b&0x7F)
		more = b&0x80 != 0
	}
	return value, tag, nil
}

func ReadTaggedSlice(buffer []byte, offset *int, bits byte) (int64, byte, error) {
	if offset == nil || *offset < 0 || *offset > len(buffer) {
		return 0, 0, ErrInvalidArgument
	}
	if bits > 7 {
		return 0, 0, ErrInvalidTagBits
	}
	if *offset == len(buffer) {
		return 0, 0, io.EOF
	}
	b := buffer[*offset]
	*offset++
	tag := b >> (8 - bits)
	flag := byte(1 << (7 - bits))
	value := int64(b & (flag - 1))
	for more := b&flag != 0; more; more = b&0x80 != 0 {
		if *offset == len(buffer) {
			return 0, 0, io.ErrUnexpectedEOF
		}
		b = buffer[*offset]
		*offset++
		if value > math.MaxInt64>>7 {
			return 0, 0, ErrIntOverflow
		}
		value = (value << 7) | int64(b&0x7f)
	}
	return value, tag, nil
}

func ReadLong7Bit(reader io.Reader) (int64, error) {
	value, _, err := ReadTagged(reader, 0)
	return value, err
}

func ReadInt7Bit(reader io.Reader) (int32, error) {
	value, err := ReadLong7Bit(reader)
	if err != nil {
		return 0, err
	}
	if value > math.MaxInt32 {
		return 0, ErrIntOverflow
	}
	return int32(value), nil
}

func ReadBoolean(reader io.Reader) (bool, error) {
	out, err := ReadByte(reader)
	return out != 0, err
}

func ReadStringToNull(reader io.Reader) (string, error) {
	buffer := make([]byte, 0, 64)
	for {
		b, err := ReadByte(reader)
		if err == nil && b == 0 {
			return strings.ToValidUTF8(string(buffer), "\uFFFD"), nil
		}
		if err != nil {
			return "", err
		}
		buffer = append(buffer, b)
	}
}

func ReadLongStream(reader io.Reader, count int, check *int64) ([]int64, error) {
	if count < 0 {
		return nil, ErrInvalidArgument
	}
	result := make([]int64, count)
	back := int64(-1)
	for i := range result {
		n, err := ReadLong7Bit(reader)
		if err != nil {
			return nil, err
		}
		if back == math.MaxInt64 || n > math.MaxInt64-(back+1) {
			return nil, ErrIntOverflow
		}
		back = (back + 1) + n
		if check != nil && back > *check {
			return nil, ErrInvalidArgument
		}
		result[i] = back
	}
	return result, nil
}

func ReadLongStreamAbsolute(reader io.Reader, count int) ([]int64, error) {
	if count < 0 {
		return nil, ErrInvalidArgument
	}
	result := make([]int64, count)
	for i := range result {
		value, err := ReadLong7Bit(reader)
		if err != nil {
			return nil, err
		}
		result[i] = value
	}
	return result, nil
}

func addRelative(value int64, inc int64, neg bool) (int64, error) {
	if inc < 0 || value == math.MaxInt64 {
		return 0, ErrIntOverflow
	}
	value++
	if neg {
		if value < math.MinInt64+inc {
			return 0, ErrIntOverflow
		}
		return value - inc, nil
	}
	if value > math.MaxInt64-inc {
		return 0, ErrIntOverflow
	}
	return value + inc, nil
}

func ReadPairIndex(reader io.Reader, count int, check_new int64, check_old int64) ([]PairIndex, error) {
	if count < 0 {
		return nil, ErrInvalidArgument
	}
	result := make([]PairIndex, count)
	bn := int64(-1)
	bo := int64(-1)
	for i := range result {
		inc, err := ReadLong7Bit(reader)
		if err != nil {
			return nil, err
		}
		bn, err = addRelative(bn, inc, false)
		if err != nil {
			return nil, err
		}
		if bn < 0 || bn > check_new {
			return nil, ErrInvalidArgument
		}
		inc_old, sign, err := ReadTagged(reader, 1)
		if err != nil {
			return nil, err
		}
		bo, err = addRelative(bo, inc_old, sign != 0)
		if err != nil {
			return nil, err
		}
		if bo < 0 || bo > check_old {
			return nil, ErrInvalidArgument
		}
		result[i] = PairIndex{New: bn, Old: bo}
	}
	return result, nil
}

func ReadPaths(reader io.Reader, size int, count int) ([]string, error) {
	if size < 0 || count < 0 {
		return nil, ErrInvalidArgument
	}
	buffer := make([]byte, size)
	if _, err := io.ReadFull(reader, buffer); err != nil {
		return nil, err
	}
	paths := make([]string, count)
	start := 0
	index := 0
	for i, b := range buffer {
		if index == count {
			break
		}
		if b == 0 {
			paths[index] = string(buffer[start:i])
			start = i + 1
			index++
		}
	}
	if index != count {
		return nil, io.ErrUnexpectedEOF
	}
	return paths, nil
}

func ReadLong7BitSlice(buffer []byte, offset *int) (int64, error) {
	value, _, err := ReadTaggedSlice(buffer, offset, 0)
	return value, err
}
