package patch

import (
	"bytes"
	"cmp"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	hdiffgo "github.com/aesterial/hdiff-go"
)

func TestHDiffPatchDirectories(t *testing.T) {
	hdiffz, hpatchz := referenceTools(t)
	help := runReference(t, hdiffz, "-h")
	data := createTestData(32768)
	changed := append([]byte("new prefix"), data[8192:]...)
	changed = append(changed, data[:8192]...)
	changed = append(changed, "new suffix"...)
	old := Directory{
		"change.bin": data,
		"rename.bin": data[:4096],
		"copy.bin":   bytes.Repeat([]byte("copied data\n"), 256),
		"remove.bin": []byte("removed file\n"),
		"old-empty/": nil,
		"bin/tool":   []byte("#!/bin/sh\necho old\n"),
	}
	want := Directory{
		"change.bin":        changed,
		"renamed.bin":       old["rename.bin"],
		"copy.bin":          old["copy.bin"],
		"nested/copied.bin": old["copy.bin"],
		"added.bin":         bytes.Repeat([]byte("new file data\n"), 1024),
		"zero":              {},
		"empty/":            nil,
		"bin/tool":          []byte("#!/bin/sh\necho new\n"),
	}
	root := t.TempDir()
	old_path, new_path := filepath.Join(root, "old"), filepath.Join(root, "new")
	writeTestDirectory(t, old_path, old)
	writeTestDirectory(t, new_path, want)
	if err := os.Chmod(filepath.Join(new_path, "bin/tool"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		format      Format
		compression hdiffgo.CompressionMode
		args        []string
	}{
		{HDIFF13, hdiffgo.Zstd, []string{"-c-zstd"}},
		{HDIFFSF20, hdiffgo.Zstd, []string{"-c-zstd", "-SD-4k"}},
		{HDIFFW26, hdiffgo.Zstd, []string{"-c-zstd", "-WD-4k"}},
		{HDIFF13, hdiffgo.TinyUZ, []string{"-c-tuz-4k"}},
		{HDIFFSF20, hdiffgo.TinyUZ, []string{"-c-tuz-4k", "-SD-4k"}},
		{HDIFFW26, hdiffgo.TinyUZ, []string{"-c-tuz-4k", "-WD-4k"}},
		{HDIFF13, hdiffgo.NoComp, []string{"-c-no"}},
	} {
		name := cmp.Or(tc.compression.String(), "none")
		t.Run(string(tc.format)+"/"+name, func(t *testing.T) {
			if tc.compression == hdiffgo.TinyUZ && !bytes.Contains(help, []byte("-c-tuz")) {
				t.Skip("hdiffz built without tuz")
			}
			for _, source := range []string{"hdiffz", "go"} {
				t.Run(source, func(t *testing.T) {
					root := t.TempDir()
					diff_path, out_path := filepath.Join(root, "update.hdiff"), filepath.Join(root, "out")
					if source == "hdiffz" {
						args := append([]string{"-p-1", "-C-fadler64"}, tc.args...)
						runReference(t, hdiffz, append(args, old_path, new_path, diff_path)...)
					} else {
						settings := CreateOptions{
							Format:      tc.format,
							Compression: tc.compression,
							Checksum:    hdiffgo.CheckFadler64,
							WindowSize:  4096,
						}
						if err := CreateDirectoryFiles(old_path, new_path, diff_path, settings); err != nil {
							t.Fatal(err)
						}
					}
					diff, err := os.ReadFile(diff_path)
					if err != nil {
						t.Fatal(err)
					}
					info, err := hdiffgo.ParseHeaderInfo(bytes.NewReader(diff), "")
					if err != nil {
						t.Fatal(err)
					}
					if !bytes.HasPrefix(diff, []byte("HDIFF19&")) || info.HeaderMagic != string(tc.format) || info.Reference == nil || !info.IsInput || !info.IsOutput || info.Compression != tc.compression || info.Checksum != hdiffgo.CheckFadler64 {
						t.Fatalf("unexpected directory header: %+v", info)
					}
					if info.Reference.SameFilePairCount != 3 || info.Reference.OutputRefFileCount != 3 || info.Reference.Compression != tc.compression || runtime.GOOS != "windows" && info.Reference.NewExecuteCount != 1 {
						t.Fatalf("unexpected directory metadata: %+v", info.Reference)
					}
					if source == "hdiffz" {
						if err := ApplyDirectoryFiles(old_path, diff_path, out_path); err != nil {
							t.Fatal(err)
						}
					} else {
						runReference(t, hpatchz, "-C-all", old_path, diff_path, out_path)
					}
					assertDirectoryEqual(t, readTestDirectory(t, out_path), want)
					stat, err := os.Stat(filepath.Join(out_path, "bin/tool"))
					if err != nil || runtime.GOOS != "windows" && stat.Mode().Perm()&0111 == 0 {
						t.Fatalf("executable bit not preserved: %v", err)
					}
				})
			}
		})
	}
	assertDirectoryEqual(t, readTestDirectory(t, old_path), old)
}
