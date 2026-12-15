package patch

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func directoryTestPatch(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile("../examples/directory/update.hdiff")
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func directoryTestOld() Directory {
	return Directory{"version.txt": []byte("Release 1\n"), "assets/logo.txt": []byte("Reused data\n")}
}

func directoryTestNew() Directory {
	return Directory{"version.txt": []byte("Release 2\n"), "assets/logo.txt": []byte("Reused data\n"), "assets/data.txt": []byte("New data\n"), "empty/": nil}
}

func TestDirectoryMemoryAndFiles(t *testing.T) {
	old := directoryTestOld()
	diff := directoryTestPatch(t)
	got, err := ApplyDirectory(old, diff)
	if err != nil {
		t.Fatal(err)
	}
	assertDirectoryEqual(t, got, directoryTestNew())
	assertDirectoryEqual(t, old, directoryTestOld())
	root := t.TempDir()
	old_path, out_path := filepath.Join(root, "old"), filepath.Join(root, "out")
	writeTestDirectory(t, old_path, old)
	diff_path := filepath.Join(root, "update.hdiff")
	if err := os.WriteFile(diff_path, diff, 0644); err != nil {
		t.Fatal(err)
	}
	if err := ApplyDirectoryFiles(old_path, diff_path, out_path); err != nil {
		t.Fatal(err)
	}
	assertDirectoryEqual(t, readTestDirectory(t, out_path), directoryTestNew())
	if err := ApplyDirectoryFiles(old_path, diff_path, old_path); err == nil {
		t.Fatal("overlapping trees accepted")
	}
	assertDirectoryEqual(t, readTestDirectory(t, old_path), old)
	nested := filepath.Join(old_path, "new", "nested")
	if err := ApplyDirectoryFiles(old_path, diff_path, nested); err == nil {
		t.Fatal("nested output accepted")
	}
	if _, err := os.Stat(filepath.Join(old_path, "new")); !os.IsNotExist(err) {
		t.Fatalf("rejected nested output changed input: %v", err)
	}
}

func TestDirectoryChecksums(t *testing.T) {
	t.Run("same file", func(t *testing.T) {
		old := directoryTestOld()
		old["assets/logo.txt"] = []byte("Changed txt\n")
		_, err := ApplyDirectory(old, directoryTestPatch(t))
		if err == nil || !strings.Contains(err.Error(), "same-file checksum") {
			t.Fatalf("want same-file checksum error, got %v", err)
		}
	})
	t.Run("new reference", func(t *testing.T) {
		diff := directoryTestPatch(t)
		diff[len(diff)-2] ^= 1
		_, err := ApplyDirectory(directoryTestOld(), diff)
		if err == nil || !strings.Contains(err.Error(), "new reference checksum") {
			t.Fatalf("want new reference checksum error, got %v", err)
		}
	})
}

func TestDirectoryPathSafety(t *testing.T) {
	for _, name := range []string{".", "./", "..", "../", "../escape", "/absolute", "a//b", "a/../b", "a/./b", "a\\b", "C:/drive", "bad\x00name"} {
		t.Run(name, func(t *testing.T) {
			if _, err := CreateKrDirectory(Directory{}, Directory{name: {}}); err == nil {
				t.Fatalf("unsafe path accepted: %q", name)
			}
		})
	}
	for _, d := range []Directory{{"a": {}, "a/b": {}}, {"a": {}, "a/": nil}} {
		if _, err := CreateKrDirectory(Directory{}, d); err == nil {
			t.Fatal("conflicting paths accepted")
		}
	}
	diff := directoryTestPatch(t)
	diff = bytes.Replace(diff, []byte("assets/\x00"), []byte("../bad/\x00"), 1)
	if _, err := ApplyDirectory(directoryTestOld(), diff); err == nil {
		t.Fatal("unsafe patch path accepted")
	}
	root := t.TempDir()
	old_path, out_path, outside := filepath.Join(root, "old"), filepath.Join(root, "out"), filepath.Join(root, "outside")
	writeTestDirectory(t, old_path, directoryTestOld())
	writeTestDirectory(t, outside, Directory{"sentinel": []byte("preserve")})
	if err := os.MkdirAll(out_path, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(out_path, "assets")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	diff_path := filepath.Join(root, "update.hdiff")
	if err := os.WriteFile(diff_path, directoryTestPatch(t), 0644); err != nil {
		t.Fatal(err)
	}
	if err := ApplyDirectoryFiles(old_path, diff_path, out_path); err == nil {
		t.Fatal("output symlink escaped root")
	}
	assertDirectoryEqual(t, readTestDirectory(t, outside), Directory{"sentinel": []byte("preserve")})
}

func TestDirectoryMemoryGrowsWithWrites(t *testing.T) {
	out := Directory{}
	writer, err := (memoryDirectory{out}).create("large", int64(^uint(0)>>1))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if string(out["large"]) != "abc" {
		t.Fatal("unexpected buffered output")
	}
}
