package vcdiff

import (
	"errors"
	"io"
)

type secondaryBits struct {
	data     []byte
	position int
	bit      uint
}

func (r *secondaryBits) read(count uint) (uint64, error) {
	if count > 64 {
		return 0, errors.New("vcdiff: invalid secondary bit count")
	}
	var value uint64
	for range count {
		if r.position >= len(r.data) {
			return 0, io.ErrUnexpectedEOF
		}
		value = value<<1 | uint64(r.data[r.position]>>r.bit&1)
		r.bit++
		if r.bit == 8 {
			r.bit = 0
			r.position++
		}
	}
	return value, nil
}

type djwHuffman struct {
	first     [21]uint32
	counts    [21]uint32
	offsets   [21]int
	symbols   [256]byte
	maxLength int
}

func makeDJWHuffman(lengths []byte, max_length int) (djwHuffman, error) {
	var table djwHuffman
	if len(lengths) > len(table.symbols) || max_length < 1 || max_length >= len(table.counts) {
		return table, errors.New("vcdiff: invalid DJW alphabet")
	}
	for _, length := range lengths {
		if int(length) > max_length {
			return table, errors.New("vcdiff: invalid DJW code length")
		}
		if length != 0 {
			table.counts[length]++
			table.maxLength = max(table.maxLength, int(length))
		}
	}
	if table.maxLength == 0 {
		return table, errors.New("vcdiff: empty DJW alphabet")
	}
	var code uint32
	var offset int
	for length := 1; length <= table.maxLength; length++ {
		code = (code + table.counts[length-1]) << 1
		if code+table.counts[length] > 1<<length {
			return table, errors.New("vcdiff: oversubscribed DJW alphabet")
		}
		table.first[length] = code
		table.offsets[length] = offset
		offset += int(table.counts[length])
	}
	next := table.offsets
	for symbol, length := range lengths {
		if length != 0 {
			table.symbols[next[length]] = byte(symbol)
			next[length]++
		}
	}
	return table, nil
}

func (h *djwHuffman) read(reader *secondaryBits) (byte, error) {
	var code uint32
	for length := 1; length <= h.maxLength; length++ {
		value, err := reader.read(1)
		if err != nil {
			return 0, err
		}
		code = code<<1 | uint32(value)
		if code >= h.first[length] && code-h.first[length] < h.counts[length] {
			return h.symbols[h.offsets[length]+int(code-h.first[length])], nil
		}
	}
	return 0, errors.New("vcdiff: invalid DJW Huffman code")
}

func decodeDJWValues(reader *secondaryBits, table *djwHuffman, mtf []byte, count int, skip int) ([]byte, error) {
	values := make([]byte, 0, min(count, 256))
	var repeat int
	var shift uint
	for len(values) < count {
		if skip != 0 && len(values) >= skip && values[len(values)-skip] == 0 {
			values = append(values, 0)
			continue
		}
		if repeat != 0 {
			values = append(values, mtf[0])
			repeat--
			continue
		}
		symbol, err := table.read(reader)
		if err != nil {
			return nil, err
		}
		if symbol < 2 {
			if shift >= 63 || uint64(symbol+1) > uint64(count-len(values))>>shift {
				return nil, errors.New("vcdiff: invalid DJW repeat length")
			}
			repeat = int(uint64(symbol+1) << shift)
			shift++
			continue
		}
		index := int(symbol) - 1
		if index >= len(mtf) {
			return nil, errors.New("vcdiff: invalid DJW move-to-front index")
		}
		value := mtf[index]
		copy(mtf[1:index+1], mtf[:index])
		mtf[0] = value
		values = append(values, value)
		shift = 0
	}
	if repeat != 0 {
		return nil, errors.New("vcdiff: excess DJW repeat length")
	}
	return values, nil
}

func decodeDJW(src []byte, size int64) ([]byte, error) {
	if size <= 0 || uint64(size) > uint64(^uint(0)>>1) || (size-1)/8 >= int64(len(src)) {
		return nil, errors.New("vcdiff: invalid DJW output size")
	}
	reader := secondaryBits{data: src}
	groups_value, err := reader.read(3)
	if err != nil {
		return nil, err
	}
	groups := int(groups_value) + 1
	sector_size := size
	if groups > 1 {
		value, err := reader.read(5)
		if err != nil {
			return nil, err
		}
		sector_size = (int64(value) + 1) * 5
	}
	sectors := int(1 + (size-1)/sector_size)
	extra, err := reader.read(4)
	if err != nil {
		return nil, err
	}
	var prefix_lengths [22]byte
	for i := 0; i < int(extra)+7; i++ {
		length, err := reader.read(4)
		if err != nil {
			return nil, err
		}
		prefix_lengths[i] = byte(length)
	}
	prefix, err := makeDJWHuffman(prefix_lengths[:], 15)
	if err != nil {
		return nil, err
	}
	mtf := []byte{0, 4, 5, 6, 7, 8, 9, 10, 3, 11, 2, 12, 13, 1, 14, 15, 16, 17, 18, 19, 20}
	lengths, err := decodeDJWValues(&reader, &prefix, mtf, 256*groups, 256)
	if err != nil {
		return nil, err
	}
	var tables [8]djwHuffman
	for group := 0; group < groups; group++ {
		tables[group], err = makeDJWHuffman(lengths[group*256:(group+1)*256], 20)
		if err != nil {
			return nil, err
		}
	}
	var selectors []byte
	if groups > 1 {
		var selector_lengths [9]byte
		var selector_mtf [9]byte
		for i := 0; i <= groups; i++ {
			length, err := reader.read(3)
			if err != nil {
				return nil, err
			}
			selector_lengths[i] = byte(length)
			selector_mtf[i] = byte(i)
		}
		selector_table, err := makeDJWHuffman(selector_lengths[:groups+1], 7)
		if err != nil {
			return nil, err
		}
		selectors, err = decodeDJWValues(&reader, &selector_table, selector_mtf[:groups], sectors, 0)
		if err != nil {
			return nil, err
		}
	}
	out := make([]byte, 0, min(len(src), 64<<10))
	for sector := 0; sector < sectors; sector++ {
		group := 0
		if groups > 1 {
			group = int(selectors[sector])
			if group >= groups {
				return nil, errors.New("vcdiff: invalid DJW group selector")
			}
		}
		length := min(sector_size, size-int64(len(out)))
		for range length {
			value, err := tables[group].read(&reader)
			if err != nil {
				return nil, err
			}
			out = append(out, value)
		}
	}
	if reader.position != len(src) && (reader.position != len(src)-1 || reader.bit == 0) {
		return nil, errors.New("vcdiff: unused DJW input")
	}
	return out, nil
}
