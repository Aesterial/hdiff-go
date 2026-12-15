package patch

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	hdiffgo "github.com/aesterial/hdiff-go"
	"github.com/aesterial/hdiff-go/routines"
)

func TestVCDiffFormats(t *testing.T) {
	old := make([]byte, 16384)
	for i := range old {
		old[i] = byte(i*37 + i/151 + i*i/371)
	}
	want := bytes.Clone(old[:15681])
	for i := range 1673 {
		want = append(want, byte((i*37+i/31+i*i/107)%8))
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "old")
	output := filepath.Join(dir, "new")
	if err := os.WriteFile(source, old, 0600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name      string
		version   byte
		secondary byte
		checksum  hdiffgo.CheckMode
		windows   int64
	}{
		{"hdiffz_plain", 0, 0, hdiffgo.CheckNone, 1},
		{"hdiffz_lzma", 0, 2, hdiffgo.CheckNone, 1},
		{"open_plain", 0, 0, hdiffgo.CheckNone, 2},
		{"open_checksum", 'S', 0, hdiffgo.CheckAdler32, 2},
		{"open_interleaved", 'S', 0, hdiffgo.CheckAdler32, 2},
		{"xdelta3_none", 0, 0, hdiffgo.CheckAdler32, 2},
		{"xdelta3_lzma", 0, 2, hdiffgo.CheckAdler32, 2},
		{"xdelta3_djw", 0, 1, hdiffgo.CheckAdler32, 2},
		{"xdelta3_fgk", 0, 16, hdiffgo.CheckAdler32, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := "testdata/" + test.name + ".vcdiff"
			diff, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			reader := bytes.NewReader(diff)
			info, err := hdiffgo.ParseHeaderInfo(reader, path)
			if err != nil {
				t.Fatal(err)
			}
			if info.HeaderMagic != "VCDIFF" || info.OldSize != -1 || info.NewSize != int64(len(want)) || info.Checksum != test.checksum {
				t.Fatalf("unexpected header %+v", info)
			}
			if info.Offset < 5 || int64(len(diff)-reader.Len()) != info.Offset {
				t.Fatalf("invalid first window offset %d", info.Offset)
			}
			meta := info.VCDiff
			if meta == nil || meta.Version != test.version || meta.Secondary != test.secondary || meta.WindowCount != test.windows || meta.PatchSize != int64(len(diff)) {
				t.Fatalf("unexpected VCDIFF details %+v", meta)
			}
			data, err := Apply(old, diff)
			if err != nil || !bytes.Equal(data, want) {
				t.Fatalf("Apply returned %d bytes, error %v", len(data), err)
			}
			var buffer bytes.Buffer
			if err = ApplyPayload(bytes.NewReader(diff), info, bytes.NewReader(old), &buffer, routines.Options{}); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(buffer.Bytes(), want) || info.OldSize != -1 {
				t.Fatal("invalid ApplyPayload result or modified header")
			}
			if err = ApplyFile(source, path, output, routines.Options{Threads: 4, Budget: 64 << 20}); err != nil {
				t.Fatal(err)
			}
			data, err = os.ReadFile(output)
			if err != nil || !bytes.Equal(data, want) {
				t.Fatalf("output file contains %d bytes, error %v", len(data), err)
			}
			if _, err = Apply(old, diff[:len(diff)-1]); err == nil {
				t.Fatal("accepted truncated patch")
			}
			if _, err = Apply(old[:1], diff); err == nil {
				t.Fatal("accepted truncated source")
			}
			if test.checksum != hdiffgo.CheckNone {
				wrong := bytes.Clone(old)
				wrong[2] ^= 1
				if _, err = Apply(wrong, diff); err == nil {
					t.Fatal("accepted an incorrect source despite the target checksum")
				}
			}
		})
	}
}

func TestVCDiffEmpty(t *testing.T) {
	for _, version := range []byte{0, 'S'} {
		diff := []byte{0xd6, 0xc3, 0xc4, version, 0}
		data, err := Apply(nil, diff)
		if err != nil || len(data) != 0 {
			t.Fatalf("empty patch returned %d bytes, error %v", len(data), err)
		}
	}
}

func TestVCDiffPublicErrors(t *testing.T) {
	if _, err := Apply(nil, []byte{0xd6, 0xc3, 0xc4, 2, 0}); !errors.Is(err, hdiffgo.ErrUnsupported) {
		t.Fatalf("unknown version: %v", err)
	}
	diff := []byte{0xd6, 0xc3, 0xc4, 0, 0, 0, 7, 4, 0, 0, 1, 1, 20, 0}
	if _, err := Apply(nil, diff); !errors.Is(err, hdiffgo.ErrInvalidArgument) {
		t.Fatalf("invalid COPY: %v", err)
	}
}
