package patch_test

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aesterial/hdiff-go/patch"
	"github.com/aesterial/hdiff-go/routines"
)

func TestVectors(t *testing.T) {
	root := os.Getenv("HDIFFPATCH_TV")
	if root == "" {
		t.Skip("set HDIFFPATCH_TV to an upstream manifest corpus")
	}
	manifest, err := os.ReadFile(filepath.Join(root, "manifest.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, line := range strings.Split(string(manifest), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) < 8 {
			t.Fatalf("malformed manifest row %q", line)
		}
		count++
		t.Run(fields[0], func(t *testing.T) {
			data := filepath.Join(root, "data")
			diff, err := os.ReadFile(filepath.Join(data, fields[0]+".hdiff"))
			if err != nil {
				t.Fatal(err)
			}
			tree := strings.HasSuffix(fields[6], "/")
			corrupt := fields[1] == "corrupt"
			checked := fields[4] != "no" && (tree || fields[2] == "W26")
			for _, options := range []routines.Options{*routines.SingleThreaded(), {Threads: 4, Budget: 8 << 20}} {
				if tree {
					old := vectorReadTree(t, filepath.Join(data, fields[6]))
					got, err := patch.ApplyDirectory(old, diff, options)
					if corrupt {
						if checked && err == nil {
							t.Fatal("integrity-checked corrupt directory patch accepted")
						}
						continue
					}
					if err != nil {
						t.Fatal(err)
					}
					want := vectorReadTree(t, filepath.Join(data, fields[7]))
					if len(got) != len(want) {
						t.Fatalf("tree entry count: got %d, want %d", len(got), len(want))
					}
					for name, expected := range want {
						actual, ok := got[name]
						if !ok || !bytes.Equal(actual, expected) {
							t.Fatalf("output mismatch for %q", name)
						}
					}
				} else {
					old, err := os.ReadFile(filepath.Join(data, fields[6]))
					if err != nil {
						t.Fatal(err)
					}
					got, err := patch.Apply(old, diff, options)
					if corrupt {
						if checked && err == nil {
							t.Fatal("integrity-checked corrupt file patch accepted")
						}
						continue
					}
					if err != nil {
						t.Fatal(err)
					}
					want, err := os.ReadFile(filepath.Join(data, fields[7]))
					if err != nil {
						t.Fatal(err)
					}
					if !bytes.Equal(got, want) {
						t.Fatal("output content mismatch")
					}
				}
			}
		})
	}
	if count == 0 {
		t.Fatal("empty vector manifest")
	}
}

func vectorReadTree(t *testing.T, root string) patch.Directory {
	t.Helper()
	result := patch.Directory{}
	err := filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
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
		if entry.IsDir() {
			children, err := os.ReadDir(name)
			if err != nil {
				return err
			}
			if len(children) == 0 {
				result[rel+"/"] = nil
			}
			return nil
		}
		data, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		result[rel] = data
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}
