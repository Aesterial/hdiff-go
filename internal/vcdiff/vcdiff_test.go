package vcdiff

import (
	"bytes"
	"errors"
	"hash/adler32"
	"io"
	"math"
	"testing"
)

func appendUint(data []byte, value int64) []byte {
	var encoded [9]byte
	position := len(encoded) - 1
	encoded[position] = byte(value & 127)
	for value >>= 7; value > 0; value >>= 7 {
		position--
		encoded[position] = byte(value&127) | 128
	}
	return append(data, encoded[position:]...)
}

func makeWindow(indicator byte, source_size int64, source_position int64, target_size int64, data []byte, instructions []byte, addresses []byte) []byte {
	body := appendUint(nil, target_size)
	body = append(body, 0)
	for _, size := range []int{len(data), len(instructions), len(addresses)} {
		body = appendUint(body, int64(size))
	}
	body = append(body, data...)
	body = append(body, instructions...)
	body = append(body, addresses...)
	window := []byte{indicator}
	if indicator&3 != 0 {
		window = appendUint(window, source_size)
		window = appendUint(window, source_position)
	}
	window = appendUint(window, int64(len(body)))
	return append(window, body...)
}

func applyTest(t *testing.T, data []byte, old []byte, want []byte, wrapped bool) {
	t.Helper()
	reader := bytes.NewReader(data)
	info, err := Inspect(reader, int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	position, err := reader.Seek(0, io.SeekCurrent)
	if err != nil || position != 0 {
		t.Fatalf("inspection changed position: %d %v", position, err)
	}
	if info.NewSize != int64(len(want)) {
		t.Fatalf("target size %d, want %d", info.NewSize, len(want))
	}
	var output bytes.Buffer
	var writer io.Writer = &output
	if wrapped {
		writer = struct{ io.Writer }{writer}
	}
	if err := Apply(bytes.NewReader(data), int64(len(data)), bytes.NewReader(old), int64(len(old)), writer, info.UsesTarget, info.NewSize); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(output.Bytes(), want) {
		t.Fatalf("output differs: got %d bytes, want %d", output.Len(), len(want))
	}
}

func TestTargetWindowsAndOverlap(t *testing.T) {
	data := []byte{0xd6, 0xc3, 0xc4, 0, 0}
	data = append(data, makeWindow(0, 0, 0, 3, []byte("abc"), []byte{4}, nil)...)
	instructions := appendUint([]byte{19}, 300000)
	data = append(data, makeWindow(2, 3, 0, 300000, nil, instructions, []byte{0})...)
	want := bytes.Repeat([]byte("abc"), 100001)
	for _, wrapped := range []bool{false, true} {
		applyTest(t, data, nil, want, wrapped)
	}
	info, err := Inspect(bytes.NewReader(data), int64(len(data)))
	if err != nil || !info.UsesTarget || info.WindowCount != 2 {
		t.Fatalf("target metadata: %+v %v", info, err)
	}
}

func TestAddressModes(t *testing.T) {
	old := make([]byte, 768)
	for i := range old {
		old[i] = byte(i*71 + i/256)
	}
	positions := []int{10, 266, 522, 267, 523, 268, 10, 266, 522}
	values := []int64{10, 768 + 4 - 266, 512, 1, 1, 1}
	var instructions, addresses, want []byte
	for mode, position := range positions {
		instructions = append(instructions, byte(20+16*mode))
		if mode < 6 {
			addresses = appendUint(addresses, values[mode])
		} else {
			addresses = append(addresses, 10)
		}
		want = append(want, old[position:position+4]...)
	}
	data := append([]byte{0xd6, 0xc3, 0xc4, 0, 0}, makeWindow(1, int64(len(old)), 0, int64(len(want)), nil, instructions, addresses)...)
	applyTest(t, data, old, want, false)
}

func TestInterleavedAndChecksums(t *testing.T) {
	want := []byte("abcabcabcabc")
	interleaved := []byte{4, 'a', 'b', 'c', 19, 9, 0}
	body := appendUint(nil, int64(len(want)))
	body = append(body, 0, 0)
	body = appendUint(body, int64(len(interleaved)))
	body = append(body, 0)
	checksum := adler32.Checksum(want)
	a := ((checksum & 65535) + 65520) % 65521
	b := ((checksum >> 16) + 65521 - uint32(len(want)%65521)) % 65521
	body = appendUint(body, int64(b<<16|a))
	body = append(body, interleaved...)
	data := []byte{0xd6, 0xc3, 0xc4, 'S', 0, 4}
	data = appendUint(data, int64(len(body)))
	data = append(data, body...)
	applyTest(t, data, nil, want, false)
	data[len(data)-1] = 1
	var output bytes.Buffer
	if err := Apply(bytes.NewReader(data), int64(len(data)), bytes.NewReader(nil), 0, &output, false, int64(len(want))); err == nil {
		t.Fatal("corrupt interleaved address accepted")
	}
}

func serializeTable(table [256][2]instruction) []byte {
	data := make([]byte, 1536)
	for i, pair := range table {
		for j, entry := range pair {
			data[j*256+i] = entry.kind
			data[512+j*256+i] = entry.size
			data[1024+j*256+i] = entry.mode
		}
	}
	return data
}

func TestCustomTables(t *testing.T) {
	table := defaultTable()
	table[0] = [2]instruction{{kind: 1, size: 3}, {kind: 3, size: 4}}
	for i := range table {
		for j := range table[i] {
			table[i][j].mode = 0
		}
	}
	serialized := serializeTable(table)
	instructions := appendUint([]byte{1}, 1536)
	window := makeWindow(0, 0, 0, 1536, serialized, instructions, nil)
	for _, complete := range []bool{false, true} {
		encoded := window
		if complete {
			encoded = append([]byte{0xd6, 0xc3, 0xc4, 0, 0}, encoded...)
		}
		data := []byte{0xd6, 0xc3, 0xc4, 0, 2}
		data = appendUint(data, int64(2+len(encoded)))
		data = append(data, 0, 0)
		data = append(data, encoded...)
		data = append(data, makeWindow(1, 4, 0, 7, []byte("XYZ"), []byte{0}, []byte{0})...)
		applyTest(t, data, []byte("abcd"), []byte("XYZabcd"), false)
		for length := 5; length < len(data); length++ {
			var output bytes.Buffer
			if err := Apply(bytes.NewReader(data[:length]), int64(length), bytes.NewReader([]byte("abcd")), 4, &output, false, 7); err == nil {
				t.Fatalf("truncated custom table accepted at %d", length)
			}
		}
	}
}

func TestCustomTableBareDelta(t *testing.T) {
	table := serializeTable(defaultTable())
	instructions := appendUint([]byte{19}, 1536)
	window := makeWindow(1, 1536, 0, 1536, nil, instructions, []byte{0})
	encoded := window[4:]
	data := []byte{0xd6, 0xc3, 0xc4, 0, 2}
	data = appendUint(data, int64(2+len(encoded)))
	data = append(data, 4, 3)
	data = append(data, encoded...)
	data = append(data, makeWindow(0, 0, 0, 1, []byte{'x'}, []byte{2}, nil)...)
	applyTest(t, data, table, []byte{'x'}, false)
}

type shortWriter struct{}

func (shortWriter) Write(data []byte) (int, error) {
	return max(len(data)-1, 0), nil
}

func TestRejectInvalidAndTruncated(t *testing.T) {
	data := append([]byte{0xd6, 0xc3, 0xc4, 0, 0}, makeWindow(0, 0, 0, 1, []byte{'a'}, []byte{2}, nil)...)
	for length := range len(data) {
		var output bytes.Buffer
		if err := Apply(bytes.NewReader(data[:length]), int64(length), bytes.NewReader(nil), 0, &output, false, 1); err == nil {
			t.Fatalf("truncated VCDIFF accepted at %d", length)
		}
	}
	if err := Apply(bytes.NewReader(data), int64(len(data)), bytes.NewReader(nil), 0, shortWriter{}, false, 1); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("short output: %v", err)
	}
	for _, malformed := range [][]byte{
		{0xd6, 0xc3, 0xc4, 0, 0, 3},
		{0xd6, 0xc3, 0xc4, 0, 2, 1},
		{0xd6, 0xc3, 0xc4, 0, 0, 0, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0},
	} {
		if _, err := Inspect(bytes.NewReader(malformed), int64(len(malformed))); err == nil {
			t.Fatal("malformed header accepted")
		}
	}
	huge := append([]byte{0xd6, 0xc3, 0xc4, 0, 0}, makeWindow(0, 0, 0, math.MaxInt64, nil, nil, nil)...)
	if err := Apply(bytes.NewReader(huge), int64(len(huge)), bytes.NewReader(nil), 0, io.Discard, false, math.MaxInt64); err == nil {
		t.Fatal("missing enormous target accepted")
	}
}

func TestOpenCustomTable(t *testing.T) {
	table := defaultTable()
	table[0] = [2]instruction{{kind: 1, size: 2}, {kind: 3, size: 4}}
	encoded := []byte{0xd6, 0xc3, 0xc4, 0, 0}
	encoded = append(encoded, makeWindow(0, 0, 0, 1536, serializeTable(table), appendUint([]byte{1}, 1536), nil)...)
	for _, version := range []byte{0, 'S'} {
		data := []byte{0xd6, 0xc3, 0xc4, version, 2, 4, 3}
		data = append(data, encoded...)
		data = append(data, makeWindow(1, 4, 0, 6, []byte("YZ"), []byte{0}, []byte{0})...)
		applyTest(t, data, []byte("abcd"), []byte("YZabcd"), false)
	}
}

func TestRejectNestedCodeTable(t *testing.T) {
	encoded := []byte{0xd6, 0xc3, 0xc4, 0, 2, 4, 3}
	data := []byte{0xd6, 0xc3, 0xc4, 0, 2}
	data = appendUint(data, int64(len(encoded)+2))
	data = append(data, 4, 3)
	data = append(data, encoded...)
	if _, err := Inspect(bytes.NewReader(data), int64(len(data))); err == nil {
		t.Fatal("recursive code tables accepted")
	}
}
