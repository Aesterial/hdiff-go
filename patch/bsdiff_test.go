package patch

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"testing"

	hdiffgo "github.com/aesterial/hdiff-go"
	"github.com/aesterial/hdiff-go/routines"
)

func appendBSDiffControl(data []byte, control [3]int64) []byte {
	for _, value := range control {
		magnitude := uint64(value)
		if value < 0 {
			magnitude = uint64(-value) | 1<<63
		}
		data = binary.LittleEndian.AppendUint64(data, magnitude)
	}
	return data
}

func makeBSDiff43(new_size int64, payload []byte) []byte {
	data := []byte("ENDSLEY/BSDIFF43")
	data = binary.LittleEndian.AppendUint64(data, uint64(new_size))
	return append(data, payload...)
}

func TestBSDiffFormats(t *testing.T) {
	old := []byte("0123456789ABCDEFGHIJ")
	want := []byte("13579xy\x80\x81\x82\x8312345zTAILEFGHIJ...!")
	for _, test := range []struct {
		name        string
		magic       string
		offset      int64
		compression hdiffgo.CompressionMode
	}{
		{"bsdiff40.bsdiff", "BSDIFF40", 32, hdiffgo.Bz2},
		{"bsdiff43.bsdiff", "ENDSLEY/BSDIFF43", 24, hdiffgo.NoComp},
		{"bsdiff43.bsdiff.bz2", "ENDSLEY/BSDIFF43", 24, hdiffgo.Bz2},
	} {
		t.Run(test.name, func(t *testing.T) {
			patch := readFixture(t, test.name)
			reader := bytes.NewReader(patch)
			info, err := hdiffgo.ParseHeaderInfo(reader, "")
			if err != nil {
				t.Fatal(err)
			}
			if info.HeaderMagic != test.magic || info.Compression != test.compression || info.NewSize != int64(len(want)) || info.OldSize != -1 || info.Offset != test.offset {
				t.Fatalf("unexpected BSDiff header %+v", info)
			}
			meta := info.BSDiff
			if meta == nil || meta.ControlSize+meta.DiffSize+meta.ExtraSize != int64(reader.Len()) || int64(len(patch)-reader.Len()) != test.offset {
				t.Fatalf("unexpected BSDiff sections %+v", meta)
			}
			for _, options := range []routines.Options{{Threads: 1}, {Threads: 4, Budget: 64 << 20}} {
				got, err := Apply(old, patch, options)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got, want) {
					t.Fatalf("got %q, want %q", got, want)
				}
			}
		})
	}
}

func TestBSDiffEmpty(t *testing.T) {
	for _, name := range []string{"bsdiff40_empty.bsdiff", "bsdiff43_empty.bsdiff.bz2", "hdiffz40_empty.bsdiff", "hdiffz43_empty.bsdiff.bz2"} {
		patch := readFixture(t, name)
		for _, old := range [][]byte{nil, []byte("unused old bytes")} {
			got, err := Apply(old, patch)
			if err != nil || len(got) != 0 {
				t.Fatalf("%s: got %q, error %v", name, got, err)
			}
		}
	}
	if got, err := Apply(nil, makeBSDiff43(0, nil)); err != nil || len(got) != 0 {
		t.Fatalf("empty raw Endsley: got %q, error %v", got, err)
	}
	if got, err := Apply(nil, makeBSDiff43(0, make([]byte, 24))); err != nil || len(got) != 0 {
		t.Fatalf("empty HDiffPatch Endsley: got %q, error %v", got, err)
	}
	for _, control := range [][]byte{make([]byte, 23), make([]byte, 25), make([]byte, 48), appendBSDiffControl(nil, [3]int64{0, 0, 1})} {
		if _, err := Apply(nil, makeBSDiff43(0, control)); err == nil {
			t.Fatal("invalid empty patch control accepted")
		}
	}
	payload := appendBSDiffControl(nil, [3]int64{0, 5, 0})
	if got, err := Apply(nil, makeBSDiff43(5, append(payload, "hello"...))); err != nil || string(got) != "hello" {
		t.Fatalf("empty old file: got %q, error %v", got, err)
	}
}

type bsdiffBoundedWriter struct {
	bytes.Buffer
	largest int
}

func (w *bsdiffBoundedWriter) Write(data []byte) (int, error) {
	w.largest = max(w.largest, len(data))
	return w.Buffer.Write(data)
}

func TestBSDiffLargeStreams(t *testing.T) {
	diff_size := 2*ioBufferSize + 37
	extra_size := ioBufferSize + 31
	old := make([]byte, diff_size)
	want := make([]byte, diff_size+extra_size)
	for index := range old {
		old[index] = byte(index * 73)
		want[index] = old[index] + byte(index*19+5)
	}
	for index := 0; index < extra_size; index++ {
		want[diff_size+index] = byte(index*31 + 7)
	}
	for _, name := range []string{"bsdiff40_large.bsdiff", "bsdiff43_large.bsdiff.bz2"} {
		patch := readFixture(t, name)
		for _, options := range []routines.Options{{Threads: 1}, {Threads: 4, Budget: 64 << 20}} {
			var out bsdiffBoundedWriter
			if err := ApplyTo(bytes.NewReader(old), int64(len(old)), bytes.NewReader(patch), int64(len(patch)), &out, options); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(out.Bytes(), want) {
				t.Fatal("large BSDiff output differs")
			}
			if out.largest > ioBufferSize {
				t.Fatalf("write size %d exceeds buffer size %d", out.largest, ioBufferSize)
			}
		}
	}
}

func TestBSDiffInvalidControls(t *testing.T) {
	cases := []struct {
		name     string
		newSize  int64
		controls [][3]int64
		payload  []byte
		want     error
	}{
		{"negative diff", 1, [][3]int64{{-1, 0, 0}}, nil, hdiffgo.ErrInvalidArgument},
		{"negative extra", 1, [][3]int64{{0, -1, 0}}, nil, hdiffgo.ErrInvalidArgument},
		{"diff exceeds output", 1, [][3]int64{{2, 0, 0}}, []byte("xy"), hdiffgo.ErrOutOfBounds},
		{"extra exceeds output", 1, [][3]int64{{0, 2, 0}}, []byte("xy"), hdiffgo.ErrOutOfBounds},
		{"diff position overflow", 1, [][3]int64{{0, 0, math.MaxInt64}, {1, 0, 0}}, []byte("x"), hdiffgo.ErrIntOverflow},
		{"positive seek overflow", 1, [][3]int64{{0, 0, math.MaxInt64}, {0, 0, 1}}, nil, hdiffgo.ErrIntOverflow},
		{"negative seek overflow", 1, [][3]int64{{0, 0, -math.MaxInt64}, {0, 0, -2}}, nil, hdiffgo.ErrIntOverflow},
		{"seek after diff overflow", 1, [][3]int64{{0, 0, math.MaxInt64 - 1}, {1, 0, 1}}, []byte("x"), hdiffgo.ErrIntOverflow},
		{"diff truncated", 2, [][3]int64{{2, 0, 0}}, []byte("x"), io.ErrUnexpectedEOF},
		{"extra truncated", 2, [][3]int64{{0, 2, 0}}, []byte("x"), io.ErrUnexpectedEOF},
		{"unused bytes", 1, [][3]int64{{0, 1, 0}}, []byte("xy"), hdiffgo.ErrInvalidArgument},
		{"unused empty output", 0, nil, []byte("x"), hdiffgo.ErrInvalidArgument},
		{"no output progress", 1, [][3]int64{{0, 0, 0}}, nil, io.EOF},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var payload []byte
			for _, control := range tc.controls {
				payload = appendBSDiffControl(payload, control)
			}
			payload = append(payload, tc.payload...)
			_, err := Apply([]byte("old"), makeBSDiff43(tc.newSize, payload))
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
	control := appendBSDiffControl(nil, [3]int64{0, 1, 0})
	for size := 1; size < len(control); size++ {
		if _, err := Apply(nil, makeBSDiff43(1, control[:size])); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("control size %d: got %v, want unexpected EOF", size, err)
		}
	}
}

func TestBSDiffExtremeOldPositions(t *testing.T) {
	for _, controls := range [][][3]int64{
		{{0, 0, -math.MaxInt64}, {0, 0, -1}, {1, 0, 0}},
		{{0, 0, math.MaxInt64}, {0, 1, 0}},
	} {
		var payload []byte
		for _, control := range controls {
			payload = appendBSDiffControl(payload, control)
		}
		got, err := Apply([]byte("old"), makeBSDiff43(1, append(payload, 'x')))
		if err != nil || string(got) != "x" {
			t.Fatalf("got %q, error %v", got, err)
		}
	}
}

func TestBSDiffIntegrity(t *testing.T) {
	for _, name := range []string{"bsdiff40.bsdiff", "bsdiff43.bsdiff.bz2", "bsdiff40_empty.bsdiff", "bsdiff43_empty.bsdiff.bz2"} {
		patch := readFixture(t, name)
		cases := [][]byte{patch[:len(patch)-1], append(bytes.Clone(patch), 0)}
		if string(patch[:8]) == "BSDIFF40" {
			control_size := int(binary.LittleEndian.Uint64(patch[8:16]))
			diff_size := int(binary.LittleEndian.Uint64(patch[16:24]))
			for _, position := range []int{32 + 10, 32 + control_size + 10, 32 + control_size + diff_size + 10} {
				corrupt := bytes.Clone(patch)
				corrupt[position] ^= 1
				cases = append(cases, corrupt)
			}
		} else {
			corrupt := bytes.Clone(patch)
			corrupt[34] ^= 1
			cases = append(cases, corrupt)
		}
		for index, corrupt := range cases {
			if _, err := Apply([]byte("0123456789ABCDEFGHIJ"), corrupt, routines.Options{Threads: 4, Budget: 64 << 20}); err == nil {
				t.Fatalf("%s corruption %d accepted", name, index)
			}
		}
	}
}

type bsdiffErrorReader struct {
	err error
}

func (r bsdiffErrorReader) ReadAt(data []byte, offset int64) (int, error) {
	return 0, r.err
}

type bsdiffErrorWriter struct {
	err error
}

func (w bsdiffErrorWriter) Write(data []byte) (int, error) {
	return 0, w.err
}

func TestBSDiffIOErrors(t *testing.T) {
	patch := readFixture(t, "bsdiff40.bsdiff")
	info, err := hdiffgo.ParseHeaderInfo(bytes.NewReader(patch), "")
	if err != nil {
		t.Fatal(err)
	}
	info.OldSize = 20
	failure := errors.New("test I/O failure")
	old := bytes.NewReader([]byte("0123456789ABCDEFGHIJ"))
	for _, tc := range []struct {
		diff io.ReaderAt
		old  io.ReaderAt
		out  io.Writer
	}{
		{bsdiffErrorReader{failure}, old, io.Discard},
		{bytes.NewReader(patch), bsdiffErrorReader{failure}, io.Discard},
		{bytes.NewReader(patch), old, bsdiffErrorWriter{failure}},
	} {
		if err := applyBSDiff(tc.diff, info, tc.old, tc.out, routines.Options{Threads: 1}); !errors.Is(err, failure) {
			t.Fatalf("got %v, want I/O failure", err)
		}
	}
}
