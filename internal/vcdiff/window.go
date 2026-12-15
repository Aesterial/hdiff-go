package vcdiff

import (
	"bufio"
	"fmt"
	"io"
	"math"
)

type instruction struct {
	kind byte
	size byte
	mode byte
}

type windowDecoder struct {
	window   window
	source   io.ReaderAt
	sections [3]*bufio.Reader
	near     []int64
	same     []int64
	nextSlot int
	target   []byte
	scratch  [64 * 1024]byte
}

func defaultTable() [256][2]instruction {
	var table [256][2]instruction
	table[0][0] = instruction{kind: 2}
	index := 1
	for size := byte(0); size < 18; size++ {
		table[index][0] = instruction{kind: 1, size: size}
		index++
	}
	for mode := byte(0); mode < 9; mode++ {
		table[index][0] = instruction{kind: 3, mode: mode}
		index++
		for size := byte(4); size <= 18; size++ {
			table[index][0] = instruction{kind: 3, size: size, mode: mode}
			index++
		}
	}
	for mode := byte(0); mode < 6; mode++ {
		for add_size := byte(1); add_size <= 4; add_size++ {
			for copy_size := byte(4); copy_size <= 6; copy_size++ {
				table[index][0] = instruction{kind: 1, size: add_size}
				table[index][1] = instruction{kind: 3, size: copy_size, mode: mode}
				index++
			}
		}
	}
	for mode := byte(6); mode < 9; mode++ {
		for add_size := byte(1); add_size <= 4; add_size++ {
			table[index][0] = instruction{kind: 1, size: add_size}
			table[index][1] = instruction{kind: 3, size: 4, mode: mode}
			index++
		}
	}
	for mode := byte(0); mode < 9; mode++ {
		table[index][0] = instruction{kind: 3, size: 4, mode: mode}
		table[index][1] = instruction{kind: 1, size: 1}
		index++
	}
	return table
}

func (d *windowDecoder) address(mode byte) (int64, error) {
	here := d.window.sourceSize + int64(len(d.target))
	var address int64
	if int(mode) < 2+len(d.near) {
		value, err := readUint(d.sections[2])
		if err != nil {
			return 0, err
		}
		switch mode {
		case 0:
			address = value
		case 1:
			if value > here {
				return 0, fmt.Errorf("VCDIFF HERE address: %w", ErrInvalid)
			}
			address = here - value
		default:
			base := d.near[mode-2]
			if value > math.MaxInt64-base {
				return 0, fmt.Errorf("VCDIFF NEAR address overflow: %w", ErrInvalid)
			}
			address = base + value
		}
	} else {
		value, err := d.sections[2].ReadByte()
		if err != nil {
			return 0, err
		}
		index := (int(mode)-2-len(d.near))*256 + int(value)
		if index < 0 || index >= len(d.same) {
			return 0, fmt.Errorf("VCDIFF SAME mode: %w", ErrInvalid)
		}
		address = d.same[index]
	}
	if address >= here {
		return 0, fmt.Errorf("VCDIFF COPY address: %w", ErrInvalid)
	}
	if len(d.near) > 0 {
		d.near[d.nextSlot] = address
		d.nextSlot = (d.nextSlot + 1) % len(d.near)
	}
	if len(d.same) > 0 {
		d.same[address%int64(len(d.same))] = address
	}
	return address, nil
}

func (d *windowDecoder) decode(table [256][2]instruction) ([]byte, error) {
	for int64(len(d.target)) < d.window.targetSize {
		opcode, err := d.sections[1].ReadByte()
		if err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return nil, err
		}
		for _, instruction := range table[opcode] {
			if instruction.kind == 0 {
				continue
			}
			length := int64(instruction.size)
			if length == 0 {
				length, err = readUint(d.sections[1])
				if err != nil {
					return nil, err
				}
			}
			if length == 0 || length > d.window.targetSize-int64(len(d.target)) {
				return nil, fmt.Errorf("VCDIFF instruction size: %w", ErrInvalid)
			}
			var value byte
			var address int64
			if instruction.kind == 2 {
				value, err = d.sections[0].ReadByte()
				if err != nil {
					return nil, err
				}
			} else if instruction.kind == 3 {
				address, err = d.address(instruction.mode)
				if err != nil {
					return nil, err
				}
			}
			for length > 0 {
				take := int(min(length, int64(len(d.scratch))))
				if take > math.MaxInt-len(d.target) {
					return nil, fmt.Errorf("VCDIFF window size overflow: %w", ErrInvalid)
				}
				switch instruction.kind {
				case 1:
					if _, err := io.ReadFull(d.sections[0], d.scratch[:take]); err != nil {
						return nil, err
					}
					d.target = append(d.target, d.scratch[:take]...)
				case 2:
					for i := range d.scratch[:take] {
						d.scratch[i] = value
					}
					d.target = append(d.target, d.scratch[:take]...)
				case 3:
					if address < d.window.sourceSize {
						take = int(min(int64(take), d.window.sourceSize-address))
						n, err := d.source.ReadAt(d.scratch[:take], d.window.sourcePosition+address)
						if n != take {
							if err == nil || err == io.EOF {
								err = io.ErrUnexpectedEOF
							}
							return nil, err
						}
						if err != nil && err != io.EOF {
							return nil, err
						}
						d.target = append(d.target, d.scratch[:take]...)
						address += int64(take)
					} else {
						position := address - d.window.sourceSize
						if position >= int64(len(d.target)) {
							return nil, fmt.Errorf("VCDIFF target COPY range: %w", ErrInvalid)
						}
						take = int(min(length, int64(len(d.target))-position))
						if take > math.MaxInt-len(d.target) {
							return nil, fmt.Errorf("VCDIFF window size overflow: %w", ErrInvalid)
						}
						d.target = append(d.target, d.target[int(position):int(position)+take]...)
					}
				}
				length -= int64(take)
			}
		}
	}
	return d.target, nil
}
