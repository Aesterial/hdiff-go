package hdiffgo

import (
	"bytes"
	"encoding/binary"
	"io"
	"testing"
)

func appendPacked(out []byte, n uint64) []byte {
	var b [10]byte
	i := len(b) - 1
	b[i] = byte(n & 127)
	for n >>= 7; n != 0; n >>= 7 {
		i--
		b[i] = byte(n&127) | 128
	}
	return append(out, b[i:]...)
}

func makePayload(magic string, fields ...uint64) []byte {
	data := append([]byte(magic+"&"), 0)
	for _, n := range fields {
		data = appendPacked(data, n)
	}
	return data
}

func makeDirectory(payload []byte) ([]byte, int) {
	diff := []byte("HDIFF19&zstd&fadler64\x00\x01\x01")
	for _, n := range []uint64{1, 2, 1, 2, 0, 0, 0, 0, 0, 0, 0, 0, 2, 3, 4, 0, 8} {
		diff = appendPacked(diff, n)
	}
	diff = append(diff, make([]byte, 32)...)
	diff = append(diff, []byte("headprEXT")...)
	pos := len(diff)
	return append(diff, payload...), pos
}

func TestParseHeaderFormats(t *testing.T) {
	h13 := makePayload("HDIFF13", 3, 2, 0, 0, 0, 0, 0, 0, 0, 3, 0)
	h13 = append(h13, "new"...)
	sf20 := makePayload("HDIFFSF20", 3, 2, 0, 64, 3, 0)
	sf20 = append(sf20, "new"...)
	for _, payload := range [][]byte{h13, sf20} {
		for _, embedded := range []bool{false, true} {
			diff, pos := payload, 0
			if embedded {
				diff, pos = makeDirectory(payload)
			}
			reader := bytes.NewReader(diff)
			info, err := ParseHeaderInfo(reader, "test.diff")
			if err != nil {
				t.Fatal(err)
			}
			if info.Offset != int64(pos) || info.OldSize != 2 || info.NewSize != 3 || info.PatchLocation != "test.diff" {
				t.Fatalf("unexpected header %+v", info)
			}
			if (info.Reference != nil) != embedded {
				t.Fatalf("reference embedded=%v", embedded)
			}
			if embedded && (info.Checksum != CheckFadler64 || info.Compression != Zstd || info.Reference.HeadDataSize != 4) {
				t.Fatalf("outer header lost: %+v", info)
			}
			if info.IsSingleCompressed {
				if info.SingleChunkInfo.DataPosition != int64(len(diff)-3) {
					t.Fatal("single clip offset is not absolute")
				}
			} else if info.ChunkInfo.HeadEndPos != int64(len(diff)-3) {
				t.Fatal("classic clip offset is not absolute")
			}
		}
	}
}

func makeWindow() []byte {
	head := []byte("&\x00")
	for _, n := range []uint64{0, 3, 3, 2, 0, 0, 2, 64, 0, 0, 0, 0} {
		head = appendPacked(head, n)
	}
	out := append([]byte("HDIFFW26"), 0, 0)
	binary.LittleEndian.PutUint16(out[8:], uint16(len(head)))
	out = append(out, head...)
	return append(out, "new"...)
}

func TestParseWindowHeader(t *testing.T) {
	window := makeWindow()
	diff, pos := makeDirectory(window)
	info, err := ParseHeaderInfo(bytes.NewReader(diff), "")
	if err != nil {
		t.Fatal(err)
	}
	if info.Window == nil || info.HeaderMagic != "HDIFFW26" || info.Window.WindowDataPosition != uint64(len(window)-3) || info.Offset != int64(pos) {
		t.Fatalf("unexpected window %+v", info)
	}
	if info.Checksum != CheckFadler64 {
		t.Fatal("outer checksum overwritten")
	}
	for i := 8; i < len(window)-3; i++ {
		if _, err := ParseHeaderInfo(bytes.NewReader(window[:i]), ""); err == nil {
			t.Fatalf("accepted truncated window at %d", i)
		}
	}
}

func TestHeaderTruncationAndOverflow(t *testing.T) {
	payload := makePayload("HDIFF13", 3, 2, 0, 0, 0, 0, 0, 0, 0, 3, 0)
	if _, err := ParseHeaderInfo(bytes.NewReader(payload), ""); err != io.ErrUnexpectedEOF {
		t.Fatalf("got %v", err)
	}
	for _, data := range [][]byte{[]byte("HDIFF13&"), []byte("HDIFF19&zstd&fadler64\x00"), []byte("HDIFF99&\x00")} {
		if _, err := ParseHeaderInfo(bytes.NewReader(data), ""); err == nil {
			t.Fatalf("accepted %q", data)
		}
	}
}
