package patch

import (
	"bytes"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	hdiffgo "github.com/aesterial/hdiff-go"
)

func createTestData(size int) []byte {
	data := make([]byte, size)
	state := uint32(19740721)
	for index := range data {
		state = state*1664525 + 1013904223
		data[index] = byte(state >> 24)
	}
	return data
}

func TestCreateShiftedRepetition(t *testing.T) {
	old := bytes.Repeat([]byte("abcd1234"), 1<<15)
	new_data := append([]byte("prefix"), old...)
	new_data = append(new_data, "end"...)
	for _, format := range []Format{HDIFF13, HDIFFSF20, HDIFFW26, BSDIFF40, VCDIFF} {
		diff, err := Create(old, new_data, CreateOptions{Format: format})
		if err != nil || len(diff) > 1024 {
			t.Fatalf("%s produced %d bytes: %v", format, len(diff), err)
		}
		result, err := Apply(old, diff)
		if err != nil || !bytes.Equal(result, new_data) {
			t.Fatalf("%s round trip: %v", format, err)
		}
	}
}

func TestCreateFileAndBuffers(t *testing.T) {
	old, new_data := editInputs()
	root := t.TempDir()
	old_path := filepath.Join(root, "old")
	new_path := filepath.Join(root, "new")
	diff_path := filepath.Join(root, "patch")
	for name, data := range map[string][]byte{old_path: old, new_path: new_data} {
		if err := os.WriteFile(name, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, format := range []Format{HDIFF13, HDIFFSF20, HDIFFW26, BSDIFF40, BSDIFF43, VCDIFF, Xdelta3, OpenVCDIFF} {
		t.Run(string(format), func(t *testing.T) {
			settings := CreateOptions{Format: format}
			diff, err := Create(old, new_data, settings)
			if err != nil {
				t.Fatal(err)
			}
			if len(diff) >= len(new_data)/2 {
				t.Fatalf("patch too large for sparse edits: %d bytes", len(diff))
			}
			var buffer bytes.Buffer
			if err = CreateTo(bytes.NewReader(old), int64(len(old)), bytes.NewReader(new_data), int64(len(new_data)), &buffer, settings); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(buffer.Bytes(), diff) {
				t.Fatal("buffer and writer outputs differ")
			}
			if err = CreateFile(old_path, new_path, diff_path, settings); err != nil {
				t.Fatal(err)
			}
			on_disk, err := os.ReadFile(diff_path)
			if err != nil || !bytes.Equal(on_disk, diff) {
				t.Fatalf("file output differs: %v", err)
			}
			result, err := Apply(old, diff)
			if err != nil || !bytes.Equal(result, new_data) {
				t.Fatalf("round trip failed: %v", err)
			}
		})
	}
	for _, name := range []string{old_path, new_path} {
		if err := CreateFile(old_path, new_path, name); err == nil {
			t.Fatal("overwriting a source file was allowed")
		}
	}
	if err := CreateFile(old_path, new_path, diff_path, CreateOptions{Format: "unknown"}); err == nil {
		t.Fatal("unrecognized format was allowed")
	}
	if diff, err := os.ReadFile(diff_path); err != nil || len(diff) == 0 {
		t.Fatal("previous patch was lost after failed creation")
	}
}

func TestCreateBSDiff(t *testing.T) {
	old := createTestData(24000)
	shifted := append(bytes.Clone(old[11000:]), old[:10000]...)
	shifted = append(shifted, "new tail"...)
	for _, options := range []CreateOptions{{Format: BSDIFF40}, {Format: BSDIFF43}, {Format: BSDIFF43, Raw: true}} {
		for _, data := range [][2][]byte{{nil, nil}, {nil, old}, {old, nil}, {old, old}, {old, shifted}, {[]byte("ab"), []byte("bc")}} {
			diff, err := Create(data[0], data[1], options)
			if err != nil {
				t.Fatal(err)
			}
			info, err := hdiffgo.ParseHeaderInfo(bytes.NewReader(diff), "")
			if err != nil || info.HeaderMagic != string(options.Format) || info.IsCompressed == options.Raw {
				t.Fatalf("unexpected BSDiff header %+v, error %v", info, err)
			}
			result, err := Apply(data[0], diff)
			if err != nil || !bytes.Equal(result, data[1]) {
				t.Fatalf("BSDiff round trip failed for %+v: %v", options, err)
			}
		}
	}
}

func TestCreateDirectory(t *testing.T) {
	old := directoryTestOld()
	old["remove"] = []byte("deleted")
	want := directoryTestNew()
	want["copy"] = old["assets/logo.txt"]
	want["zero"] = []byte{}
	for _, format := range []Format{HDIFF19, HDIFF13, HDIFFSF20, HDIFFW26, KrDiff} {
		t.Run(string(format), func(t *testing.T) {
			settings := CreateOptions{Format: format, Compression: hdiffgo.Zstd, Checksum: hdiffgo.CheckFadler64}
			diff, err := CreateDirectory(old, want, settings)
			if err != nil {
				t.Fatal(err)
			}
			if format == KrDiff {
				got, err := ApplyKrDirectory(old, diff)
				if err != nil {
					t.Fatal(err)
				}
				assertDirectoryEqual(t, got, want)
				return
			}
			info, err := hdiffgo.ParseHeaderInfo(bytes.NewReader(diff), "")
			if err != nil || info.Reference == nil || info.Reference.SameFilePairCount != 2 || info.Checksum != hdiffgo.CheckFadler64 {
				t.Fatalf("unexpected HDIFF19 header %+v, error %v", info, err)
			}
			got, err := ApplyDirectory(old, diff)
			if err != nil {
				t.Fatal(err)
			}
			assertDirectoryEqual(t, got, want)
			bad := directoryTestOld()
			bad["assets/logo.txt"] = []byte("wrong bytes\n")
			bad["remove"] = old["remove"]
			if _, err := ApplyDirectory(bad, diff); err == nil {
				t.Fatal("changed copy source accepted")
			}
		})
	}
	for _, dirs := range [][2]Directory{{nil, nil}, {nil, want}, {old, nil}, {old, old}} {
		diff, err := CreateDirectory(dirs[0], dirs[1])
		if err != nil {
			t.Fatal(err)
		}
		got, err := ApplyDirectory(dirs[0], diff)
		if err != nil {
			t.Fatal(err)
		}
		assertDirectoryEqual(t, got, dirs[1])
	}
	if _, err := CreateDirectory(nil, Directory{"../escape": nil}); err == nil {
		t.Fatal("unsafe name accepted")
	}
}

func TestCreateDirectoryTinyUZ(t *testing.T) {
	old := directoryTestOld()
	new_dir := directoryTestNew()
	new_dir["assets/data.txt"] = bytes.Repeat([]byte("TinyUZ directory literal\n"), 256)
	new_dir["copy.txt"] = old["assets/logo.txt"]
	for _, format := range []Format{HDIFF13, HDIFFSF20, HDIFFW26} {
		t.Run(string(format), func(t *testing.T) {
			diff, err := CreateDirectory(old, new_dir, CreateOptions{
				Format:      format,
				Compression: hdiffgo.TinyUZ,
				Checksum:    hdiffgo.CheckFadler64,
				WindowSize:  1024,
			})
			if err != nil {
				t.Fatal(err)
			}
			info, err := hdiffgo.ParseHeaderInfo(bytes.NewReader(diff), "")
			if err != nil {
				t.Fatal(err)
			}
			ref := info.Reference
			if !bytes.HasPrefix(diff, []byte("HDIFF19&tuz&fadler64\x00")) || ref == nil || ref.Compression != hdiffgo.TinyUZ || ref.HeadDataCompressedSize <= 0 {
				t.Fatalf("unexpected TinyUZ directory header: %+v", ref)
			}
			if info.HeaderMagic != string(format) || info.Compression != hdiffgo.TinyUZ || info.CompressedCount != 1 {
				t.Fatalf("unexpected TinyUZ payload: %+v", info)
			}
			got, err := ApplyDirectory(old, diff)
			if err != nil {
				t.Fatal(err)
			}
			assertDirectoryEqual(t, got, new_dir)
		})
	}
}

func TestCreateDirectoryFiles(t *testing.T) {
	root := t.TempDir()
	old_path := filepath.Join(root, "old")
	new_path := filepath.Join(root, "new")
	out_path := filepath.Join(root, "out")
	diff_path := filepath.Join(root, "patch")
	writeTestDirectory(t, old_path, directoryTestOld())
	writeTestDirectory(t, new_path, directoryTestNew())
	if err := os.Chmod(filepath.Join(new_path, "version.txt"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := CreateDirectoryFiles(old_path, new_path, diff_path); err != nil {
		t.Fatal(err)
	}
	if err := ApplyDirectoryFiles(old_path, diff_path, out_path); err != nil {
		t.Fatal(err)
	}
	assertDirectoryEqual(t, readTestDirectory(t, out_path), directoryTestNew())
	info, err := os.Stat(filepath.Join(out_path, "version.txt"))
	if err != nil || runtime.GOOS != "windows" && info.Mode().Perm()&0111 == 0 {
		t.Fatalf("executable bit not preserved: %v", err)
	}
	if err := CreateDirectoryFiles(old_path, new_path, filepath.Join(old_path, "version.txt")); err == nil {
		t.Fatal("source file overwritten by patch")
	}
}

func TestCreateFailures(t *testing.T) {
	for _, options := range []CreateOptions{
		{Format: HDIFF19}, {Format: KrDiff}, {Format: BSDIFF40, Raw: true},
		{Format: HDIFF13, Checksum: hdiffgo.CheckCRC32}, {Format: HDIFFW26, WindowSize: -1},
		{Format: Xdelta3, Secondary: "unknown"}, {Format: VCDIFF, Interleaved: true},
		{Format: OpenVCDIFF, Compression: hdiffgo.Zstd}, {Compression: hdiffgo.CompressionUnsupported},
	} {
		if _, err := Create(nil, nil, options); err == nil {
			t.Fatalf("invalid settings accepted: %+v", options)
		}
	}
	failure := errors.New("write")
	reader := bytes.NewReader([]byte("abcd"))
	if err := CreateTo(reader, 4, reader, 4, failureWriter{failure}); !errors.Is(err, failure) {
		t.Fatalf("write failure: %v", err)
	}
	for _, size := range []int64{-1, 5, math.MaxInt64} {
		if err := CreateTo(reader, 4, reader, size, io.Discard); err == nil {
			t.Fatalf("invalid size %d accepted", size)
		}
	}
}
