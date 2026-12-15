package vcdiff

import "sort"

type djwEncoding struct {
	lengths []byte
	codes   [256]uint32
}

func newDJWEncoding(frequencies []uint64, max_length byte) djwEncoding {
	encoding := djwEncoding{lengths: make([]byte, len(frequencies))}
	for {
		var weights [511]uint64
		var parents [511]int
		leaves := make([]int, 0, len(frequencies))
		for symbol, frequency := range frequencies {
			if frequency != 0 {
				leaves = append(leaves, symbol)
				weights[symbol] = frequency
			}
		}
		if len(leaves) == 1 {
			fake := 0
			if leaves[0] == 0 {
				fake = len(frequencies) - 1
			}
			frequencies[fake] = 1
			continue
		}
		sort.Slice(leaves, func(first int, second int) bool {
			return weights[leaves[first]] < weights[leaves[second]] || weights[leaves[first]] == weights[leaves[second]] && leaves[first] < leaves[second]
		})
		for i := range parents {
			parents[i] = -1
		}
		next := len(frequencies)
		leaf_position, parent_position := 0, next
		take := func() int {
			if leaf_position < len(leaves) && (parent_position == next || weights[leaves[leaf_position]] <= weights[parent_position]) {
				node := leaves[leaf_position]
				leaf_position++
				return node
			}
			node := parent_position
			parent_position++
			return node
		}
		for remaining := len(leaves); remaining > 1; remaining-- {
			first, second := take(), take()
			parents[first], parents[second] = next, next
			weights[next] = weights[first] + weights[second]
			next++
		}
		overflow := false
		for symbol, frequency := range frequencies {
			length := byte(0)
			if frequency != 0 {
				for node := symbol; parents[node] != -1; node = parents[node] {
					length++
				}
			}
			encoding.lengths[symbol] = length
			overflow = overflow || length > max_length
		}
		if !overflow {
			break
		}
		for symbol, frequency := range frequencies {
			if frequency != 0 {
				frequencies[symbol] = (frequency >> 1) + 1
			}
		}
	}
	var counts [21]uint32
	var next [21]uint32
	for _, length := range encoding.lengths {
		if length != 0 {
			counts[length]++
		}
	}
	for length := 1; length < len(next); length++ {
		next[length] = (next[length-1] + counts[length-1]) << 1
	}
	for symbol, length := range encoding.lengths {
		if length != 0 {
			encoding.codes[symbol] = next[length]
			next[length]++
		}
	}
	return encoding
}

func encodeDJW(data []byte) []byte {
	var frequencies [256]uint64
	for _, symbol := range data {
		frequencies[symbol]++
	}
	encoding := newDJWEncoding(frequencies[:], 20)
	mtf := []byte{0, 4, 5, 6, 7, 8, 9, 10, 3, 11, 2, 12, 13, 1, 14, 15, 16, 17, 18, 19, 20}
	var prefix_symbols []byte
	var repeat int
	flush := func() {
		for repeat != 0 {
			repeat--
			prefix_symbols = append(prefix_symbols, byte(repeat&1))
			repeat >>= 1
		}
	}
	for _, length := range encoding.lengths {
		index := 0
		for mtf[index] != length {
			index++
		}
		if index == 0 {
			repeat++
			continue
		}
		flush()
		prefix_symbols = append(prefix_symbols, byte(index+1))
		copy(mtf[1:index+1], mtf[:index])
		mtf[0] = length
	}
	flush()
	var prefix_frequencies [22]uint64
	for _, symbol := range prefix_symbols {
		prefix_frequencies[symbol]++
	}
	prefix := newDJWEncoding(prefix_frequencies[:], 15)
	last := len(prefix.lengths)
	for last > 7 && prefix.lengths[last-1] == 0 {
		last--
	}
	var writer secondaryBitWriter
	writer.write(3, 0)
	writer.write(4, uint64(last-7))
	for _, length := range prefix.lengths[:last] {
		writer.write(4, uint64(length))
	}
	for _, symbol := range prefix_symbols {
		writer.write(uint(prefix.lengths[symbol]), uint64(prefix.codes[symbol]))
	}
	for _, symbol := range data {
		writer.write(uint(encoding.lengths[symbol]), uint64(encoding.codes[symbol]))
	}
	return writer.data
}
