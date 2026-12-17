package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCreate(t *testing.T) {
	root := t.TempDir()
	old_path := filepath.Join(root, "old")
	new_path := filepath.Join(root, "new")
	diff_path := filepath.Join(root, "diff")
	out_path := filepath.Join(root, "out")
	old := bytes.Repeat([]byte("previous version"), 200)
	new_data := append([]byte("prefix"), old...)
	for path, data := range map[string][]byte{old_path: old, new_path: new_data} {
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		flags []string
		info  string
	}{
		{nil, "format=HDIFF13"},
		{[]string{"-compression", "tuz"}, "compression=tuz"},
		{[]string{"-compression", "tinyuz"}, "compression=tuz"},
		{[]string{"-format", "hdiffsf20", "-compression", "bz2"}, "compression=bz2"},
		{[]string{"-format", "HDIFFW26", "-window", "128"}, "checksum=fadler64"},
		{[]string{"-format", "BSDIFF40"}, "format=BSDIFF40"},
		{[]string{"-format", "ENDSLEY/BSDIFF43", "-raw"}, "compression=none"},
		{[]string{"-format", "vcdiff"}, "version=0"},
		{[]string{"-format", "xdelta3", "-secondary", "fgk"}, "compression=fgk"},
		{[]string{"-format", "Open-VCDIFF", "-interleaved", "-checksum", "adler32"}, "version=S"},
	} {
		args := append([]string{"-create"}, test.flags...)
		if err := run(append(args, old_path, new_path, diff_path), io.Discard, io.Discard); err != nil {
			t.Fatalf("create %v: %v", test.flags, err)
		}
		var info bytes.Buffer
		if err := run([]string{"-info", diff_path}, &info, io.Discard); err != nil || !strings.Contains(info.String(), test.info) {
			t.Fatalf("info %q: %v", info.String(), err)
		}
		if err := run([]string{old_path, diff_path, out_path}, io.Discard, io.Discard); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(out_path)
		if err != nil || !bytes.Equal(got, new_data) {
			t.Fatalf("round trip %v: %v", test.flags, err)
		}
	}
	for _, flags := range [][]string{{"-format", "HDIFF13"}, {"-create", "-kr"}, {"-create", "-format", "other"}, {"-create", "-compression", "invalid"}} {
		if err := run(append(flags, old_path, new_path, diff_path), io.Discard, io.Discard); err == nil {
			t.Fatalf("accepted %v", flags)
		}
	}
}
