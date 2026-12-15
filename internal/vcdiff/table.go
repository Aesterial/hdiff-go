package vcdiff

import (
	"bytes"
	"fmt"
	"io"
)

func (p *parser) readCodeTable(info Info) error {
	position := p.position
	if err := p.readSizedCodeTable(info); err == nil {
		return nil
	}
	if _, err := p.reader.Seek(position, io.SeekStart); err != nil {
		return err
	}
	p.position = position
	p.buffer.Reset(p.reader)
	near_size, err := readUint(p)
	if err != nil {
		return err
	}
	same_size, err := readUint(p)
	if err != nil {
		return err
	}
	if near_size > 254 || same_size > 254-near_size {
		return fmt.Errorf("VCDIFF code table cache sizes: %w", ErrInvalid)
	}
	start := p.position
	encoded, err := io.ReadAll(io.LimitReader(p.buffer, min(int64(64*1024), p.size-p.position)))
	if err != nil {
		return err
	}
	child := parser{reader: bytes.NewReader(encoded), size: int64(len(encoded)), nested: true}
	child_info, err := child.header()
	if err != nil {
		return err
	}
	var produced int64
	for produced < 1536 {
		window, err := child.next(child_info, produced)
		if err != nil {
			return err
		}
		if window.targetSize > 1536-produced {
			return fmt.Errorf("VCDIFF code table target size: %w", ErrInvalid)
		}
		produced += window.targetSize
		if err := child.skip(window.end - child.position); err != nil {
			return err
		}
	}
	if err := p.setCodeTable(encoded[:child.position], byte(near_size), byte(same_size), info); err != nil {
		return err
	}
	position = start + child.position
	if _, err := p.reader.Seek(position, io.SeekStart); err != nil {
		return err
	}
	p.position = position
	p.buffer.Reset(p.reader)
	return nil
}

func (p *parser) readSizedCodeTable(info Info) error {
	length, err := readUint(p)
	if err != nil {
		return err
	}
	if length < 2 || length > p.size-p.position {
		return io.ErrUnexpectedEOF
	}
	if length > 64*1024 {
		return fmt.Errorf("VCDIFF code table encoding exceeds 64 KiB: %w", ErrInvalid)
	}
	near_size, err := p.ReadByte()
	if err != nil {
		return err
	}
	same_size, err := p.ReadByte()
	if err != nil {
		return err
	}
	if int(near_size)+int(same_size) > 254 {
		return fmt.Errorf("VCDIFF code table cache sizes: %w", ErrInvalid)
	}
	encoded := make([]byte, int(length-2))
	n, err := io.ReadFull(p.buffer, encoded)
	p.position += int64(n)
	if err != nil {
		return err
	}
	return p.setCodeTable(encoded, near_size, same_size, info)
}

func (p *parser) setCodeTable(encoded []byte, near_size byte, same_size byte, info Info) error {
	standard := defaultTable()
	var dictionary [1536]byte
	for i, pair := range standard {
		dictionary[i] = pair[0].kind
		dictionary[256+i] = pair[1].kind
		dictionary[512+i] = pair[0].size
		dictionary[768+i] = pair[1].size
		dictionary[1024+i] = pair[0].mode
		dictionary[1280+i] = pair[1].mode
	}
	if len(encoded) < 3 || !bytes.Equal(encoded[:3], []byte{0xd6, 0xc3, 0xc4}) {
		prefix := []byte{0xd6, 0xc3, 0xc4, info.Version, 0}
		if info.Secondary != 0 {
			prefix[4] = 1
			prefix = append(prefix, info.Secondary)
		}
		if len(encoded) == 0 || encoded[0] > 7 {
			prefix = append(prefix, 1, 0x8c, 0, 0)
		}
		encoded = append(prefix, encoded...)
	}
	var decoded bytes.Buffer
	if err := apply(bytes.NewReader(encoded), int64(len(encoded)), bytes.NewReader(dictionary[:]), int64(len(dictionary)), &decoded, true, int64(len(dictionary)), true); err != nil {
		return fmt.Errorf("VCDIFF code table: %w", err)
	}
	data := decoded.Bytes()
	for i := range p.table {
		for j := range p.table[i] {
			entry := instruction{kind: data[j*256+i], size: data[512+j*256+i], mode: data[1024+j*256+i]}
			if entry.kind > 3 || entry.kind == 0 && (entry.size != 0 || entry.mode != 0) || entry.kind != 3 && entry.mode != 0 || entry.kind == 3 && int(entry.mode) >= 2+int(near_size)+int(same_size) {
				return fmt.Errorf("VCDIFF custom instruction: %w", ErrInvalid)
			}
			p.table[i][j] = entry
		}
	}
	p.nearSize = int(near_size)
	p.sameSize = int(same_size)
	return nil
}
