package patch

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	hdiffgo "github.com/aesterial/hdiff-go"
	"github.com/aesterial/hdiff-go/routines"
)

func readFixture(tb testing.TB, filename string) []byte {
	tb.Helper()
	data, err := os.ReadFile("testdata/" + filename)
	if err != nil {
		tb.Fatal(err)
	}
	return data
}

func editInputs() ([]byte, []byte) {
	old := make([]byte, 0, 128<<10)
	for i := 0; i < 4096; i++ {
		sum := sha256.Sum256([]byte(strconv.Itoa(i)))
		old = append(old, sum[:]...)
	}
	want := bytes.Clone(old)
	for i := 13; i < len(want); i += 41 {
		want[i] += 3
	}
	return old, want
}

func TestOfficialEditPatches(t *testing.T) {
	old, want := editInputs()
	for _, format := range []string{"H13", "SF20", "W26", "H13_tuz", "SF20_tuz", "W26_tuz"} {
		t.Run(format, func(t *testing.T) {
			diff := readFixture(t, "edits_"+format+".hdiff")
			for _, threads := range []uint{1, 4} {
				got, err := Apply(old, diff, routines.Options{Threads: threads, Budget: 2 << 20})
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got, want) {
					t.Fatal("patched bytes differ")
				}
			}
		})
	}
}

func testPacked(value uint64, bits byte, tag byte) []byte {
	var tail [10]byte
	i := len(tail)
	for value >= 1<<(7-bits) {
		i--
		tail[i] = byte(value & 127)
		value >>= 7
	}
	out := []byte{byte(value) | tag<<(8-bits)}
	if i < len(tail) {
		out[0] |= 1 << (7 - bits)
	}
	for ; i < len(tail); i++ {
		b := tail[i]
		if i+1 < len(tail) {
			b |= 128
		}
		out = append(out, b)
	}
	return out
}

func testStep(cover []byte, rle []byte, literal []byte) []byte {
	body := testPacked(uint64(len(cover)), 0, 0)
	body = append(body, testPacked(uint64(len(rle)), 0, 0)...)
	body = append(body, cover...)
	body = append(body, rle...)
	return append(body, literal...)
}

func TestStepPositionsPersistAcrossSteps(t *testing.T) {
	body := testStep([]byte{0, 1, 3}, []byte{0, 3, 1, 2, 3}, []byte("!"))
	body = append(body, testStep([]byte{2, 2, 2, 0x87, 1, 0}, []byte{2}, []byte("??$"))...)
	var out bytes.Buffer
	var written uint64
	err := PatchStepLoop(bytes.NewReader(body), &out, &MemOld{Data: []byte("abcdefgh")}, 3, make([]byte, 64), make([]byte, 2), &written)
	if err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "!bdf??fg$" || written != 9 {
		t.Fatalf("got %q (%d bytes)", got, written)
	}
}

func TestH13SkipsRLEForLiterals(t *testing.T) {
	body := []byte{0, 2, 2, 0xc1, 0xc1, 0x80, 99, 88, 1, 2, 7, 'X', 'Y', 'Z'}
	info := &hdiffgo.HeaderInfo{HeaderMagic: "HDIFF13", OldSize: 2, NewSize: 5,
		ChunkInfo: hdiffgo.ChunkInfo{CoverCount: 1, CoverBufSize: 3, RleCtrlBufSize: 3, RleCodeBufSize: 5, NewDataDiffSize: 3}}
	var out bytes.Buffer
	if err := ApplyPayload(bytes.NewReader(body), info, bytes.NewReader([]byte("ab")), &out, *routines.SingleThreaded()); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "XYbdZ" {
		t.Fatalf("got %q", got)
	}
}

func TestStepRejectsMalformedData(t *testing.T) {
	cases := map[string]struct {
		body  []byte
		count uint64
	}{
		"empty covers":          {testStep(nil, []byte{0}, nil), 1},
		"truncated cover":       {testStep([]byte{0, 0}, []byte{0}, nil), 1},
		"old underflow":         {testStep([]byte{0x81, 0, 1}, []byte{1}, nil), 1},
		"old overflow":          {testStep([]byte{3, 0, 2}, []byte{2}, nil), 1},
		"extra cover":           {testStep([]byte{0, 0, 1, 0, 0, 1}, []byte{2}, nil), 1},
		"early sentinel":        {testStep([]byte{0, 0, 0}, []byte{0}, nil), 2},
		"RLE overrun":           {testStep([]byte{0, 0, 1}, []byte{2}, nil), 1},
		"RLE truncated literal": {testStep([]byte{0, 0, 2}, []byte{0, 2, 7}, nil), 1},
		"RLE missing":           {testStep([]byte{0, 0, 1}, nil, nil), 1},
		"step too large":        {[]byte{127, 127}, 1},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var written uint64
			err := PatchStepLoop(bytes.NewReader(tc.body), io.Discard, &MemOld{Data: []byte("abcd")}, tc.count, make([]byte, 64), make([]byte, 2), &written)
			if err == nil {
				t.Fatal("malformed step accepted")
			}
		})
	}
}

func TestWindowOverlap(t *testing.T) {
	cases := []struct {
		a    uint64
		b    uint64
		c    uint64
		d    uint64
		want [3]uint64
	}{
		{10, 20, 20, 30, [3]uint64{}}, {10, 20, 30, 40, [3]uint64{}},
		{10, 20, 15, 18, [3]uint64{3, 5, 0}}, {10, 20, 15, 25, [3]uint64{5, 5, 0}},
		{10, 20, 5, 15, [3]uint64{5, 0, 5}}, {10, 20, 5, 25, [3]uint64{10, 0, 5}},
		{10, 20, 10, 20, [3]uint64{10, 0, 0}}, {10, 10, 5, 15, [3]uint64{}},
	}
	for _, tc := range cases {
		if got := WindowOverlap(tc.a, tc.b, tc.c, tc.d); got != tc.want {
			t.Fatalf("%+v: got %v", tc, got)
		}
	}
}

func TestWindowRingOverlapAndChecksum(t *testing.T) {
	old := []byte("abcdefghijklmnop")
	windows := []windowInfo{{0, 4}, {2, 4}, {1, 2}, {6, 5}, {4, 4}, {0, 6}, {9, 3}, {3, 8}, {10, 2}}
	var body, want []byte
	var last uint64
	meta := func(begin int, end int) {
		for _, w := range windows[begin:end] {
			body = append(body, testPacked(w.Len, 0, 0)...)
			delta, sign := w.OldPosition-last, byte(0)
			if w.OldPosition < last {
				delta, sign = last-w.OldPosition, 1
			}
			body = append(body, testPacked(delta, 1, sign)...)
			last = w.OldPosition + w.Len
		}
	}
	win := func(index int) {
		w := windows[index]
		body = append(body, 1)
		body = append(body, testStep([]byte{0, 0, byte(w.Len)}, []byte{byte(w.Len)}, nil)...)
		want = append(want, old[w.OldPosition:w.OldPosition+w.Len]...)
	}
	meta(0, 4)
	win(0)
	win(1)
	meta(4, 6)
	win(2)
	win(3)
	meta(6, 8)
	win(4)
	win(5)
	meta(8, 9)
	win(6)
	win(7)
	win(8)
	head := make([]byte, 12)
	binary.LittleEndian.PutUint32(head[4:], crc32.ChecksumIEEE(want))
	payload := append(bytes.Clone(head), body...)
	wi := &WindowDiffInfo{
		OldDataSize:        uint64(len(old)),
		NewDataSize:        uint64(len(want)),
		WindowCount:        9,
		WindowMetaCount:    4,
		MaxWindowOldSize:   8,
		MaxStepMemSize:     64,
		MaxSubCoverCount:   1,
		UncompressedSize:   uint64(len(body)),
		WindowDataPosition: 12,
		ChecksumType:       "crc32",
		ChecksumByteSize:   4,
		Head:               head,
	}
	hi := &hdiffgo.HeaderInfo{HeaderMagic: "HDIFFW26", OldSize: int64(len(old)), NewSize: int64(len(want)), Window: wi}
	var out bytes.Buffer
	if err := ApplyPayload(bytes.NewReader(payload), hi, bytes.NewReader(old), &out, *routines.DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out.Bytes(), want) {
		t.Fatal("window output differs")
	}
	wi.Head[4] ^= 1
	if err := ApplyPayload(bytes.NewReader(payload), hi, bytes.NewReader(old), io.Discard, *routines.DefaultOptions()); err == nil {
		t.Fatal("wrong new-data checksum accepted")
	}
}

func TestOversizedWindowStreamsOldData(t *testing.T) {
	old := bytes.Repeat([]byte{17, 42, 255}, 100000)
	cover := append([]byte{0, 0}, testPacked(uint64(len(old)), 0, 0)...)
	body := testPacked(uint64(len(old)), 0, 0)
	body = append(body, 0, 1)
	body = append(body, testStep(cover, testPacked(uint64(len(old)), 0, 0), nil)...)
	wi := &WindowDiffInfo{
		OldDataSize:      uint64(len(old)),
		NewDataSize:      uint64(len(old)),
		WindowCount:      1,
		WindowMetaCount:  2,
		MaxWindowOldSize: uint64(len(old)),
		MaxStepMemSize:   64,
		MaxSubCoverCount: 1,
		UncompressedSize: uint64(len(body)),
	}
	hi := &hdiffgo.HeaderInfo{HeaderMagic: "HDIFFW26", OldSize: int64(len(old)), NewSize: int64(len(old)), Window: wi}
	var out bytes.Buffer
	if err := ApplyPayload(bytes.NewReader(body), hi, bytes.NewReader(old), &out, routines.Options{}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(old, out.Bytes()) {
		t.Fatal("streamed window differs")
	}
}

type shortReadSeeker struct {
	*bytes.Reader
}

func (r shortReadSeeker) Read(data []byte) (int, error) {
	return r.Reader.Read(data[:min(len(data), 1)])
}

func TestOldSources(t *testing.T) {
	stream, err := NewStreamOld(shortReadSeeker{bytes.NewReader([]byte("abcdef"))}, 6)
	if err != nil {
		t.Fatal(err)
	}
	for _, old := range []OldSource{stream, &MemOld{Data: []byte("abcdef")}} {
		buffer := make([]byte, 3)
		if err := old.ReadAt(2, &buffer); err != nil || string(buffer) != "cde" {
			t.Fatalf("read %q: %v", buffer, err)
		}
		if err := old.ReadAt(4, &buffer); err == nil {
			t.Fatal("out-of-range read accepted")
		}
	}
}

type failureWriter struct {
	err error
}

func (w failureWriter) Write([]byte) (int, error) {
	return 0, w.err
}

func TestApplyErrorsAndAsyncCleanup(t *testing.T) {
	old, _ := editInputs()
	for _, format := range []string{"H13", "SF20", "W26", "H13_tuz", "SF20_tuz", "W26_tuz"} {
		diff := readFixture(t, "edits_"+format+".hdiff")
		sentinel := errors.New("write failed")
		options := routines.Options{Threads: 4, Budget: 2 << 20}
		err := ApplyTo(bytes.NewReader(old), int64(len(old)), bytes.NewReader(diff), int64(len(diff)), failureWriter{sentinel}, options)
		if !errors.Is(err, sentinel) {
			t.Fatalf("%s: %v", format, err)
		}
		if _, err = Apply(old[:len(old)-1], diff); err == nil {
			t.Fatal("old-size mismatch accepted")
		}
		for n := 0; n < len(diff); n++ {
			if _, err = Apply(old, diff[:n], options); err == nil {
				t.Fatalf("%s: accepted truncation at %d", format, n)
			}
		}
	}
}

func TestApplyFilePreservesOutputOnFailure(t *testing.T) {
	old, want := editInputs()
	diff := readFixture(t, "edits_W26.hdiff")
	for _, threads := range []uint{1, 4} {
		dir := t.TempDir()
		old_path, diff_path, out_path := filepath.Join(dir, "old"), filepath.Join(dir, "diff"), filepath.Join(dir, "out")
		for path, data := range map[string][]byte{old_path: old, diff_path: diff, out_path: []byte("keep me")} {
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		options := routines.Options{Threads: threads, Budget: 2 << 20}
		if err := ApplyFile(old_path, diff_path, out_path, options); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(out_path); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("output: %v", err)
		}
		if err := os.WriteFile(diff_path, diff[:len(diff)/2], 0600); err != nil {
			t.Fatal(err)
		}
		if err := ApplyFile(old_path, diff_path, out_path, options); err == nil {
			t.Fatal("truncated file patch accepted")
		}
		if got, _ := os.ReadFile(out_path); !bytes.Equal(got, want) {
			t.Fatal("failed patch replaced output")
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 3 {
			t.Fatalf("temporary file leaked: %v", err)
		}
		if err := os.WriteFile(diff_path, diff, 0600); err != nil {
			t.Fatal(err)
		}
		if err := ApplyFile(old_path, diff_path, old_path, options); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(old_path); !bytes.Equal(got, want) {
			t.Fatal("in-place patch differs")
		}
	}
}

func BenchmarkApplyEdits(b *testing.B) {
	old, _ := editInputs()
	for _, format := range []string{"H13", "SF20", "W26"} {
		diff := readFixture(b, "edits_"+format+".hdiff")
		b.Run(format, func(b *testing.B) {
			b.SetBytes(int64(len(old)))
			b.ReportAllocs()
			for b.Loop() {
				if err := ApplyTo(bytes.NewReader(old), int64(len(old)), bytes.NewReader(diff), int64(len(diff)), io.Discard); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkStepRLELiteral(b *testing.B) {
	const size = 256 << 10
	old := &MemOld{Data: make([]byte, size)}
	cover := append([]byte{0, 0}, testPacked(size, 0, 0)...)
	rle := append([]byte{0}, testPacked(size, 0, 0)...)
	for i := 0; i < size; i++ {
		rle = append(rle, byte(i*73+19))
	}
	body := testStep(cover, rle, nil)
	reader := bytes.NewReader(body)
	step_buffer, io_buffer := make([]byte, len(cover)+len(rle)), make([]byte, size)
	b.SetBytes(size)
	b.ReportAllocs()
	for b.Loop() {
		reader.Reset(body)
		var written uint64
		if err := PatchStepLoop(reader, io.Discard, old, 1, step_buffer, io_buffer, &written); err != nil {
			b.Fatal(err)
		}
	}
}
