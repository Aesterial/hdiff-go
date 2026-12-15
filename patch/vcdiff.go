package patch

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/adler32"
	"io"
	"math"

	hdiffgo "github.com/aesterial/hdiff-go"
	"github.com/aesterial/hdiff-go/internal/vcdiff"
)

func applyVCDiff(diff io.ReaderAt, info *hdiffgo.HeaderInfo, old io.ReaderAt, out io.Writer) error {
	meta := info.VCDiff
	if meta == nil || meta.PatchSize < 5 {
		return hdiffgo.ErrInvalidArgument
	}
	err := vcdiff.Apply(diff, meta.PatchSize, old, info.OldSize, out, meta.UsesTarget, info.NewSize)
	if errors.Is(err, vcdiff.ErrUnsupported) {
		return fmt.Errorf("%w: %w", err, hdiffgo.ErrUnsupported)
	}
	if errors.Is(err, vcdiff.ErrInvalid) {
		return fmt.Errorf("%w: %w", err, hdiffgo.ErrInvalidArgument)
	}
	return err
}

type vcdiffOperation struct {
	kind     byte
	source   bool
	position int
	length   int
	address  int
	mode     byte
	value    int
}

func createVCDiff(old []byte, new_data []byte, options CreateOptions) ([]byte, error) {
	var secondary byte
	switch options.Secondary {
	case "", "none":
	case "djw":
		secondary = 1
	case "lzma":
		secondary = 2
	case "fgk":
		secondary = 16
	default:
		return nil, fmt.Errorf("VCDIFF secondary %q: %w", options.Secondary, hdiffgo.ErrUnsupported)
	}
	checksum := options.Format == Xdelta3 || options.Checksum == hdiffgo.CheckAdler32
	version := byte(0)
	if options.Format == OpenVCDIFF && (options.Interleaved || checksum) {
		version = 'S'
	}
	out := []byte{0xd6, 0xc3, 0xc4, version, 0}
	if secondary != 0 {
		out[4] |= 1
		out = append(out, secondary)
	}
	if options.AppHeader != "" {
		out[4] |= 4
		out = appendPackedUint(out, uint64(len(options.AppHeader)))
		out = append(out, options.AppHeader...)
	}
	window_size := options.WindowSize
	if window_size == 0 {
		window_size = 1 << 20
	}
	matches := findMatches(old, new_data)
	match_index := 0
	var table [1 << 16]int
	var encoders [3]vcdiff.SecondaryEncoder
	for start := 0; start < len(new_data) || start == 0; {
		end := start + min(window_size, len(new_data)-start)
		operations := vcdiffOperations(new_data, matches, &match_index, start, end, table[:])
		sections, source_position, source_size, err := encodeVCDiffWindow(new_data, operations, start, options.Interleaved)
		if err != nil {
			return nil, err
		}
		var delta_indicator byte
		if secondary != 0 {
			for i := range sections {
				if len(sections[i]) == 0 {
					continue
				}
				compressed, err := encoders[i].Encode(secondary, sections[i])
				if err != nil {
					return nil, err
				}
				if compressed != nil {
					sections[i] = compressed
					delta_indicator |= 1 << i
				}
			}
		}
		body := appendPackedUint(nil, uint64(end-start))
		body = append(body, delta_indicator)
		for _, section := range sections {
			body = appendPackedUint(body, uint64(len(section)))
		}
		indicator := byte(0)
		if source_size > 0 {
			indicator |= 1
		}
		if checksum {
			indicator |= 4
			value := adler32.Checksum(new_data[start:end])
			if version == 'S' {
				a := ((value & 65535) + 65520) % 65521
				b := ((value >> 16) + 65521 - uint32((end-start)%65521)) % 65521
				body = appendPackedUint(body, uint64(b<<16|a))
			} else {
				body = binary.BigEndian.AppendUint32(body, value)
			}
		}
		body_size := len(body)
		for _, section := range sections {
			if len(section) > math.MaxInt-body_size {
				return nil, hdiffgo.ErrIntOverflow
			}
			body_size += len(section)
		}
		out = append(out, indicator)
		if source_size > 0 {
			out = appendPackedUint(out, uint64(source_size))
			out = appendPackedUint(out, uint64(source_position))
		}
		out = appendPackedUint(out, uint64(body_size))
		out = append(out, body...)
		for _, section := range sections {
			out = append(out, section...)
		}
		if end == len(new_data) {
			break
		}
		start = end
	}
	return out, nil
}

func vcdiffOperations(new_data []byte, matches []diffMatch, match_index *int, start int, end int, table []int) []vcdiffOperation {
	var operations []vcdiffOperation
	literal := start
	for position := start; position < end; {
		for *match_index < len(matches) && matches[*match_index].newPosition+matches[*match_index].length <= position {
			*match_index += 1
		}
		length := 0
		address := 0
		from_old := false
		if *match_index < len(matches) {
			match := matches[*match_index]
			if match.newPosition <= position {
				length = min(match.newPosition+match.length, end) - position
				address = match.oldPosition + position - match.newPosition
				from_old = true
			}
		}
		if end-position >= 4 {
			key := binary.LittleEndian.Uint32(new_data[position:position+4]) * 0x1e35a7bd >> 16
			previous := table[key] - 1
			if previous >= start && previous < position && binary.LittleEndian.Uint32(new_data[previous:previous+4]) == binary.LittleEndian.Uint32(new_data[position:position+4]) {
				copied := 4
				for copied < end-position && new_data[previous+copied] == new_data[position+copied] {
					copied++
				}
				if copied > length {
					length = copied
					address = previous - start
					from_old = false
				}
			}
		}
		run := 1
		for run < end-position && new_data[position+run] == new_data[position] {
			run++
		}
		kind := byte(3)
		if run >= 4 && run >= length {
			kind = 2
			length = run
			from_old = false
		}
		if length < 4 {
			if end-position >= 4 {
				key := binary.LittleEndian.Uint32(new_data[position:position+4]) * 0x1e35a7bd >> 16
				table[key] = position + 1
			}
			position++
			continue
		}
		if position > literal {
			operations = append(operations, vcdiffOperation{kind: 1, position: literal, length: position - literal})
		}
		operations = append(operations, vcdiffOperation{kind: kind, source: from_old, position: position, length: length, address: address})
		for previous := position; previous < position+length && end-previous >= 4; previous++ {
			key := binary.LittleEndian.Uint32(new_data[previous:previous+4]) * 0x1e35a7bd >> 16
			table[key] = previous + 1
		}
		position += length
		literal = position
	}
	if literal < end {
		operations = append(operations, vcdiffOperation{kind: 1, position: literal, length: end - literal})
	}
	return operations
}

func encodeVCDiffWindow(new_data []byte, operations []vcdiffOperation, start int, interleaved bool) ([3][]byte, int, int, error) {
	var sections [3][]byte
	source_position := math.MaxInt
	source_end := 0
	for _, operation := range operations {
		if operation.kind == 3 && operation.source {
			source_position = min(source_position, operation.address)
			source_end = max(source_end, operation.address+operation.length)
		}
	}
	source_size := 0
	if source_end > 0 {
		source_size = source_end - source_position
	} else {
		source_position = 0
	}
	var near [4]int
	var same [768]int
	next_slot := 0
	for i := range operations {
		operation := &operations[i]
		if operation.kind != 3 {
			continue
		}
		address := operation.address - source_position
		if !operation.source {
			if operation.address > math.MaxInt-source_size {
				return sections, 0, 0, hdiffgo.ErrIntOverflow
			}
			address = source_size + operation.address
		}
		if operation.position-start > math.MaxInt-source_size {
			return sections, 0, 0, hdiffgo.ErrIntOverflow
		}
		here := source_size + operation.position - start
		mode := byte(0)
		value := address
		if here-address < value {
			mode, value = 1, here-address
		}
		for slot, base := range near {
			if base <= address && address-base < value {
				mode, value = byte(2+slot), address-base
			}
		}
		if value >= 128 && same[address%len(same)] == address {
			mode, value = byte(6+address/256%3), address%256
		}
		operation.mode, operation.value = mode, value
		near[next_slot] = address
		next_slot = (next_slot + 1) % len(near)
		same[address%len(same)] = address
	}
	data := &sections[0]
	addresses := &sections[2]
	if interleaved {
		data = &sections[1]
		addresses = &sections[1]
	}
	emit := func(operation vcdiffOperation, fixed bool) {
		if !fixed {
			sections[1] = appendPackedUint(sections[1], uint64(operation.length))
		}
		switch operation.kind {
		case 1:
			*data = append(*data, new_data[operation.position:operation.position+operation.length]...)
		case 2:
			*data = append(*data, new_data[operation.position])
		case 3:
			if operation.mode >= 6 {
				*addresses = append(*addresses, byte(operation.value))
			} else {
				*addresses = appendPackedUint(*addresses, uint64(operation.value))
			}
		}
	}
	for i := 0; i < len(operations); i++ {
		operation := operations[i]
		if i+1 < len(operations) {
			next := operations[i+1]
			opcode := -1
			if operation.kind == 1 && operation.length <= 4 && next.kind == 3 {
				if next.mode < 6 && next.length >= 4 && next.length <= 6 {
					opcode = 163 + int(next.mode)*12 + (operation.length-1)*3 + next.length - 4
				} else if next.mode >= 6 && next.length == 4 {
					opcode = 235 + int(next.mode-6)*4 + operation.length - 1
				}
			} else if operation.kind == 3 && operation.length == 4 && next.kind == 1 && next.length == 1 {
				opcode = 247 + int(operation.mode)
			}
			if opcode >= 0 {
				sections[1] = append(sections[1], byte(opcode))
				emit(operation, true)
				emit(next, true)
				i++
				continue
			}
		}
		opcode := byte(0)
		fixed := false
		switch operation.kind {
		case 1:
			opcode = 1
			if operation.length <= 17 {
				opcode += byte(operation.length)
				fixed = true
			}
		case 3:
			opcode = 19 + 16*operation.mode
			if operation.length >= 4 && operation.length <= 18 {
				opcode += byte(operation.length - 3)
				fixed = true
			}
		}
		sections[1] = append(sections[1], opcode)
		emit(operation, fixed)
	}
	return sections, source_position, source_size, nil
}
