package patch

import (
	"encoding/binary"
	"math/bits"
)

type diffMatch struct {
	oldPosition int
	newPosition int
	length      int
}

func findMatches(old []byte, new_data []byte) []diffMatch {
	var matches []diffMatch
	size := min(len(old), len(new_data))
	start := 0
	for start <= size-8 && binary.LittleEndian.Uint64(old[start:]) == binary.LittleEndian.Uint64(new_data[start:]) {
		start += 8
	}
	for start < size && old[start] == new_data[start] {
		start++
	}
	if start >= 8 || start == size && size > 0 {
		matches = append(matches, diffMatch{length: start})
	} else {
		start = 0
	}
	tail := 0
	for tail < size-start && old[len(old)-1-tail] == new_data[len(new_data)-1-tail] {
		tail++
	}
	if tail < 8 {
		tail = 0
	}
	end := len(new_data) - tail
	if end-start >= 8 && len(old) >= 16 {
		const prime = 0x9e3779b185ebca87
		stride := max(8, len(old)>>21)
		shift := 64 - bits.Len(uint(len(old)/stride))
		index := make([]int, 1<<(64-shift))
		for pos := (len(old) - 8) / stride * stride; pos >= 0; pos -= stride {
			key := binary.LittleEndian.Uint64(old[pos:]) * prime >> shift
			index[key] = pos + 1
		}
		offset := 0
		for pos := start; pos <= end-8; {
			word := binary.LittleEndian.Uint64(new_data[pos:])
			candidate := pos + offset
			if candidate < 0 || candidate > len(old)-8 || binary.LittleEndian.Uint64(old[candidate:]) != word {
				candidate = index[word*prime>>shift] - 1
				if candidate < 0 || binary.LittleEndian.Uint64(old[candidate:]) != word {
					pos++
					continue
				}
			}
			left := 0
			for left < candidate && pos-left > start && old[candidate-left-1] == new_data[pos-left-1] {
				left++
			}
			limit := min(end-pos, len(old)-candidate)
			length := 8
			for length <= limit-8 && binary.LittleEndian.Uint64(old[candidate+length:]) == binary.LittleEndian.Uint64(new_data[pos+length:]) {
				length += 8
			}
			for length < limit && old[candidate+length] == new_data[pos+length] {
				length++
			}
			matches = append(matches, diffMatch{candidate - left, pos - left, length + left})
			offset = candidate - pos
			pos += length
			start = pos
		}
	}
	if tail > 0 {
		matches = append(matches, diffMatch{len(old) - tail, end, tail})
	}
	return matches
}
