package patch

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	hdiffgo "github.com/aesterial/hdiff-go"
)

func TestCreateHDiffRoundTrip(t *testing.T) {
	old := createTestData(8192)
	changed := append([]byte("literal prefix"), old[4096:]...)
	changed = append(changed, old[:4096]...)
	changed = append(changed, "literal suffix"...)
	cases := []struct {
		name    string
		old     []byte
		newData []byte
	}{
		{"empty", nil, nil},
		{"create", nil, bytes.Repeat([]byte("new data"), 256)},
		{"remove", old, nil},
		{"identical", old, old},
		{"no matches", bytes.Repeat([]byte{0}, 8192), bytes.Repeat([]byte{255}, 8192)},
		{"negative positions", old, changed},
	}
	for _, format := range []Format{HDIFF13, HDIFFSF20, HDIFFW26} {
		for mode := hdiffgo.NoComp; mode < hdiffgo.CompressionUnsupported; mode++ {
			for _, tc := range cases {
				t.Run(string(format)+"/"+mode.String()+"/"+tc.name, func(t *testing.T) {
					settings := CreateOptions{
						Format:      format,
						Compression: mode,
						WindowSize:  1024,
					}
					data, err := createHDiff(tc.old, tc.newData, settings)
					if err != nil {
						t.Fatal(err)
					}
					info, err := hdiffgo.ParseHeaderInfo(bytes.NewReader(data), "")
					if err != nil {
						t.Fatal(err)
					}
					if info.HeaderMagic != string(format) || info.OldSize != int64(len(tc.old)) || info.NewSize != int64(len(tc.newData)) {
						t.Fatalf("unexpected header: %+v", info)
					}
					got, err := Apply(tc.old, data)
					if err != nil {
						t.Fatal(err)
					}
					if !bytes.Equal(got, tc.newData) {
						t.Fatal("created patch output differs")
					}
				})
			}
		}
	}
}

func TestCreateHDiffTinyUZ(t *testing.T) {
	for _, format := range []Format{HDIFF13, HDIFFSF20, HDIFFW26} {
		for _, tc := range []struct {
			name       string
			data       []byte
			compressed int64
		}{
			{"compressed", bytes.Repeat([]byte("TinyUZ literal data\n"), 512), 1},
			{"stored", createTestData(1024), 0},
		} {
			t.Run(string(format)+"/"+tc.name, func(t *testing.T) {
				diff, err := Create(nil, tc.data, CreateOptions{Format: format, Compression: hdiffgo.TinyUZ, WindowSize: 1024})
				if err != nil {
					t.Fatal(err)
				}
				info, err := hdiffgo.ParseHeaderInfo(bytes.NewReader(diff), "")
				if err != nil {
					t.Fatal(err)
				}
				if info.HeaderMagic != string(format) || info.Compression != hdiffgo.TinyUZ || info.CompressedCount != tc.compressed {
					t.Fatalf("unexpected TinyUZ header: %+v", info)
				}
				if tc.compressed > 0 && len(diff) >= len(tc.data) {
					t.Fatalf("compressed patch grew to %d bytes for %d literal bytes", len(diff), len(tc.data))
				}
				got, err := Apply(nil, diff)
				if err != nil || !bytes.Equal(got, tc.data) {
					t.Fatalf("TinyUZ round trip failed: %v", err)
				}
			})
		}
	}
}

func TestCreateHDiffBounds(t *testing.T) {
	old := createTestData(128 << 10)
	var new_data []byte
	for position := len(old) - 64; position >= 0; position -= 64 {
		new_data = append(new_data, old[position:position+64]...)
		new_data = append(new_data, 127)
	}
	for _, format := range []Format{HDIFFSF20, HDIFFW26} {
		for _, limit := range []int{64, 1024, 4096} {
			data, err := createHDiff(old, new_data, CreateOptions{Format: format, WindowSize: limit})
			if err != nil {
				t.Fatal(err)
			}
			info, err := hdiffgo.ParseHeaderInfo(bytes.NewReader(data), "")
			if err != nil {
				t.Fatal(err)
			}
			if info.StepSize > int64(limit) {
				t.Fatalf("%s: step %d exceeds limit %d", format, info.StepSize, limit)
			}
			if info.Window != nil && (info.Window.MaxWindowOldSize > uint64(limit) || info.Window.WindowCount < 2) {
				t.Fatalf("window bounds violated: %+v", info.Window)
			}
			if info.ChunkInfo.CoverCount < 100 {
				t.Fatalf("%s: only %d covers generated", format, info.ChunkInfo.CoverCount)
			}
			got, err := Apply(old, data)
			if err != nil || !bytes.Equal(got, new_data) {
				t.Fatalf("%s: output differs, error %v", format, err)
			}
		}
	}
}

func TestCreateHDiffChecksums(t *testing.T) {
	old := createTestData(4096)
	new_data := append(bytes.Clone(old[2048:]), old[:2048]...)
	for mode := hdiffgo.CheckNone; mode < hdiffgo.CheckUnsupported; mode++ {
		data, err := createHDiff(old, new_data, CreateOptions{
			Format:      HDIFFW26,
			Compression: hdiffgo.Zstd,
			Checksum:    mode,
			WindowSize:  256,
		})
		if err != nil {
			t.Fatal(err)
		}
		got, err := Apply(old, data)
		if err != nil || !bytes.Equal(got, new_data) {
			t.Fatalf("%s: output differs, error %v", mode, err)
		}
		if mode != hdiffgo.CheckNone {
			info, err := hdiffgo.ParseHeaderInfo(bytes.NewReader(data), "")
			if err != nil {
				t.Fatal(err)
			}
			position := info.Window.WindowDataPosition - 2*info.Window.ChecksumByteSize
			data[position] ^= 1
			if _, err := Apply(old, data); err == nil {
				t.Fatalf("%s: corrupt new checksum accepted", mode)
			}
		}
	}
}

func TestCreateHDiffExternal(t *testing.T) {
	command := os.Getenv("HDIFFPATCH_HPATCHZ")
	if command == "" {
		t.Skip("set HDIFFPATCH_HPATCHZ to an upstream hpatchz executable")
	}
	old := createTestData(8192)
	changed := append([]byte("prefix"), old[4096:]...)
	changed = append(changed, old[:4096]...)
	changed = append(changed, "suffix"...)
	cases := []struct {
		old     []byte
		newData []byte
	}{
		{nil, nil},
		{nil, bytes.Repeat([]byte("new data"), 512)},
		{old, nil},
		{old, old},
		{old, changed},
	}
	root := t.TempDir()
	old_path := filepath.Join(root, "old")
	diff_path := filepath.Join(root, "diff")
	new_path := filepath.Join(root, "new")
	for _, format := range []Format{HDIFF13, HDIFFSF20, HDIFFW26} {
		for _, mode := range []hdiffgo.CompressionMode{hdiffgo.NoComp, hdiffgo.Zstd, hdiffgo.Zlib, hdiffgo.Bz2, hdiffgo.Lzma, hdiffgo.Lzma2} {
			for index, tc := range cases {
				data, err := createHDiff(tc.old, tc.newData, CreateOptions{
					Format:      format,
					Compression: mode,
					WindowSize:  1024,
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(old_path, tc.old, 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(diff_path, data, 0600); err != nil {
					t.Fatal(err)
				}
				output, err := exec.Command(command, "-f", old_path, diff_path, new_path).CombinedOutput()
				if err != nil {
					t.Fatalf("%s/%s/%d: %v\n%s", format, mode, index, err, output)
				}
				got, err := os.ReadFile(new_path)
				if err != nil || !bytes.Equal(got, tc.newData) {
					t.Fatalf("%s/%s/%d: output differs, error %v", format, mode, index, err)
				}
			}
		}
	}
	for mode := hdiffgo.CheckNone; mode < hdiffgo.CheckUnsupported; mode++ {
		data, err := createHDiff(old, changed, CreateOptions{
			Format:     HDIFFW26,
			Checksum:   mode,
			WindowSize: 1024,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(old_path, old, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(diff_path, data, 0600); err != nil {
			t.Fatal(err)
		}
		output, err := exec.Command(command, "-f", "-C-old-diff", old_path, diff_path, new_path).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", mode, err, output)
		}
	}
}
