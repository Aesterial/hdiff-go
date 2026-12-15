package patch

import (
	"bytes"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	hdiffgo "github.com/aesterial/hdiff-go"
	"github.com/aesterial/hdiff-go/routines"
)

func TestKrDirectoryRoundTrip(t *testing.T) {
	block := make([]byte, 36000)
	for i := range block {
		block[i] = byte((i*i + i/17) % 251)
	}
	changed := append([]byte(nil), block...)
	copy(changed[16000:16300], bytes.Repeat([]byte{27}, 300))
	cases := []struct {
		name string
		old  Directory
		new  Directory
	}{
		{"empty", Directory{}, Directory{}},
		{"added", Directory{}, Directory{"fresh": []byte("new data"), "empty/": nil, "zero": {}}},
		{"removed", Directory{"gone": block}, Directory{"empty/": nil}},
		{"empty files", Directory{"empty": {}}, Directory{"empty": {}, "second": {}}},
		{"nested edits", Directory{"a": block, "old": []byte("removed")}, Directory{"a": changed, "подкаталог/другой": append([]byte("prefix"), block...), "empty/": nil, "zero": {}}},
		{"rename", Directory{"a": block}, Directory{"renamed": block}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := Directory{}
			for k, v := range tc.old {
				before[k] = append([]byte{}, v...)
			}
			diff, err := CreateKrDirectory(tc.old, tc.new)
			if err != nil {
				t.Fatal(err)
			}
			for _, options := range []routines.Options{*routines.SingleThreaded(), {Threads: 4, Budget: 8 << 20}} {
				got, err := ApplyKrDirectory(tc.old, diff, options)
				if err != nil {
					t.Fatal(err)
				}
				assertDirectoryEqual(t, got, tc.new)
			}
			assertDirectoryEqual(t, tc.old, before)
			root := t.TempDir()
			old_path, new_path, out_path := filepath.Join(root, "old"), filepath.Join(root, "new"), filepath.Join(root, "out")
			writeTestDirectory(t, old_path, tc.old)
			writeTestDirectory(t, new_path, tc.new)
			patch_path := filepath.Join(root, "update.krdiff")
			if err := CreateKrDirectoryFiles(old_path, new_path, patch_path); err != nil {
				t.Fatal(err)
			}
			if err := ApplyKrDirectoryFiles(old_path, patch_path, out_path, routines.Options{Threads: 4, Budget: 8 << 20}); err != nil {
				t.Fatal(err)
			}
			assertDirectoryEqual(t, readTestDirectory(t, out_path), tc.new)
		})
	}
}

func TestKrDirectoryDetectsChangedLiteral(t *testing.T) {
	old := Directory{"a": []byte("old data")}
	new_dir := Directory{"a": []byte("new literal data")}
	diff, err := CreateKrDirectory(old, new_dir)
	if err != nil {
		t.Fatal(err)
	}
	hi, err := hdiffgo.ParseHeaderInfo(bytes.NewReader(diff), "")
	if err != nil {
		t.Fatal(err)
	}
	ri := hi.Reference
	r, err := hdiffgo.OpenClip(bytes.NewReader(diff), ri.Compression, ri.HeadDataOffset, ri.HeadDataSize, ri.HeadDataCompressedSize)
	if err != nil {
		t.Fatal(err)
	}
	head, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
	if ri.HeadDataCompressedSize != 0 {
		t.Fatal("tiny metadata unexpectedly compressed")
	}
	diff[int(ri.HeadDataOffset)+len(head)-1] ^= 1
	if _, err := ApplyKrDirectory(old, diff); err == nil {
		t.Fatal("changed file digest accepted")
	}
}

func TestKrPackedIntegers(t *testing.T) {
	for _, v := range []uint64{0, 1, 63, 64, 127, 128, 16384, math.MaxInt64, 1 << 63, math.MaxUint64} {
		encoded := appendPackedUint(nil, v)
		got, err := krReadUint(bytes.NewReader(encoded))
		if err != nil || got != v {
			t.Fatalf("%d: got %d, %v", v, got, err)
		}
	}
}

func assertDirectoryEqual(t *testing.T, got Directory, want Directory) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("directory entry count: got %d, want %d; got keys %v", len(got), len(want), reflect.ValueOf(got).MapKeys())
	}
	for name, data := range want {
		actual, ok := got[name]
		if !ok || !bytes.Equal(actual, data) {
			t.Fatalf("directory entry mismatch: %q", name)
		}
	}
}

func writeTestDirectory(t *testing.T, root string, d Directory) {
	t.Helper()
	if err := os.MkdirAll(root, 0755); err != nil {
		t.Fatal(err)
	}
	for name, data := range d {
		full := filepath.Join(root, filepath.FromSlash(name))
		if strings.HasSuffix(name, "/") {
			if err := os.MkdirAll(full, 0755); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, data, 0644); err != nil {
			t.Fatal(err)
		}
	}
}

func readTestDirectory(t *testing.T, root string) Directory {
	t.Helper()
	result := Directory{}
	err := filepath.WalkDir(root, func(name string, e os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name == root {
			return nil
		}
		rel, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if e.IsDir() {
			entries, err := os.ReadDir(name)
			if err != nil {
				return err
			}
			if len(entries) == 0 {
				result[rel+"/"] = nil
			}
			return nil
		}
		b, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		result[rel] = b
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}
