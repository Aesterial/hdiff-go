package vcdiff

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"math/bits"

	"github.com/ulikunitz/xz/lzma"
)

type SecondaryEncoder struct {
	fgk         fgkDecoder
	lzmaStarted bool
}

type secondaryBitWriter struct {
	data []byte
	bit  uint
}

func (w *secondaryBitWriter) write(count uint, value uint64) {
	for count > 0 {
		if w.bit == 0 {
			w.data = append(w.data, 0)
		}
		count--
		w.data[len(w.data)-1] |= byte(value>>count&1) << w.bit
		w.bit = (w.bit + 1) & 7
	}
}

func encodeFGK(state *fgkDecoder, data []byte) []byte {
	if state.next == 0 {
		state.nodes[0] = fgkNode{parent: -1, left: -1, right: -1, order: 510, symbol: -1}
		state.next = 1
		state.remaining = 256
	}
	var writer secondaryBitWriter
	var path [511]byte
	for _, value := range data {
		node := state.leaves[value]
		unseen := node == 0
		if unseen {
			node = state.zero
		}
		depth := 0
		for current := node; current != 0; current = state.nodes[current].parent {
			parent := state.nodes[current].parent
			path[depth] = 0
			if state.nodes[parent].right == current {
				path[depth] = 1
			}
			depth++
		}
		for depth > 0 {
			depth--
			writer.write(1, uint64(path[depth]))
		}
		if unseen {
			var index uint64
			for symbol := 0; symbol < int(value); symbol++ {
				if state.leaves[symbol] == 0 {
					index++
				}
			}
			writer.write(uint(bits.Len(uint(state.remaining-1))), index)
			node = state.introduce(int(value))
		}
		state.update(node)
	}
	return writer.data
}

func (e *SecondaryEncoder) Encode(id byte, data []byte) ([]byte, error) {
	if e == nil {
		return nil, ErrInvalid
	}
	if id != 1 && id != 2 && id != 16 {
		return nil, fmt.Errorf("VCDIFF secondary compressor %d: %w", id, ErrUnsupported)
	}
	if len(data) == 0 {
		return nil, nil
	}
	var header [10]byte
	position := len(header) - 1
	size := uint64(len(data))
	header[position] = byte(size & 127)
	for size >>= 7; size != 0; size >>= 7 {
		position--
		header[position] = byte(size&127) | 128
	}
	var encoded []byte
	var next_fgk fgkDecoder
	switch id {
	case 1:
		encoded = encodeDJW(data)
	case 2:
		var buffer bytes.Buffer
		if !e.lzmaStarted {
			stream_header := []byte{0xfd, '7', 'z', 'X', 'Z', 0, 0, 0}
			stream_header = binary.LittleEndian.AppendUint32(stream_header, crc32.ChecksumIEEE(stream_header[6:]))
			block_header := []byte{2, 0, 0x21, 1, 16, 0, 0, 0}
			block_header = binary.LittleEndian.AppendUint32(block_header, crc32.ChecksumIEEE(block_header))
			buffer.Write(stream_header)
			buffer.Write(block_header)
		}
		writer, err := (lzma.Writer2Config{DictCap: 1 << 20}).NewWriter2(&buffer)
		if err != nil {
			return nil, err
		}
		if _, err = writer.Write(data); err != nil {
			return nil, err
		}
		if err = writer.Flush(); err != nil {
			return nil, err
		}
		encoded = buffer.Bytes()
	case 16:
		next_fgk = e.fgk
		encoded = encodeFGK(&next_fgk, data)
	}
	if len(encoded) >= len(data) || len(header)-position >= len(data)-len(encoded) {
		return nil, nil
	}
	if id == 16 {
		e.fgk = next_fgk
	} else if id == 2 {
		e.lzmaStarted = true
	}
	out := make([]byte, 0, len(header)-position+len(encoded))
	out = append(out, header[position:]...)
	return append(out, encoded...), nil
}
