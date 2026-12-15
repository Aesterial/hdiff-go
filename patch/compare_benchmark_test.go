package patch

import (
	"bytes"
	"cmp"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
)

func BenchmarkHDiffPatch(b *testing.B) {
	hdiffz, hpatchz := referenceTools(b)
	root := b.TempDir()
	cli := filepath.Join(root, "hdiff")
	if runtime.GOOS == "windows" {
		cli += ".exe"
	}
	runReference(b, "go", "build", "-o", cli, "../cmd/hdiff")
	old, new_data := comparisonData(2 << 20)
	old_path := filepath.Join(root, "old")
	new_path := filepath.Join(root, "new")
	for path, data := range map[string][]byte{old_path: old, new_path: new_data} {
		if err := os.WriteFile(path, data, 0600); err != nil {
			b.Fatal(err)
		}
	}
	for _, format := range referenceFormats() {
		switch format.name {
		case "HDIFF13-none", "HDIFF13-zstd", "HDIFF13-bz2", "HDIFFSF20-zstd", "HDIFFW26-zstd", "BSDIFF40", "BSDIFF43", "VCDIFF", "VCDIFF-lzma":
		default:
			continue
		}
		b.Run(format.name, func(b *testing.B) {
			settings := format.options
			native := append([]string{"-f", "-m", "-d", "-p-1"}, format.flags...)
			mode := cmp.Or(settings.Compression.String(), "none")
			golang := []string{"-create", "-format", string(settings.Format), "-compression", mode, "-window", strconv.Itoa(settings.WindowSize), "-secondary", settings.Secondary}
			for _, encoder := range []struct {
				name    string
				command string
				args    []string
			}{
				{"hdiffz", hdiffz, native},
				{"go", cli, golang},
			} {
				diff_path := filepath.Join(b.TempDir(), encoder.name+".diff")
				args := append(encoder.args, old_path, new_path, diff_path)
				runReference(b, encoder.command, args...)
				b.Run("create/"+encoder.name, func(b *testing.B) {
					for b.Loop() {
						runReference(b, encoder.command, args...)
					}
					stat, err := os.Stat(diff_path)
					if err != nil {
						b.Fatal(err)
					}
					b.SetBytes(int64(len(new_data)))
					b.ReportMetric(float64(stat.Size()), "patch-B")
				})
				diff, err := os.ReadFile(diff_path)
				if err != nil {
					b.Fatal(err)
				}
				format.checkHeader(b, diff, len(old), len(new_data))
				for _, decoder := range []struct {
					name    string
					command string
					args    []string
				}{
					{"hpatchz", hpatchz, []string{"-f", "-p-1"}},
					{"go", cli, []string{"-threads", "1"}},
				} {
					b.Run("apply-"+encoder.name+"/"+decoder.name, func(b *testing.B) {
						out_path := filepath.Join(b.TempDir(), "out")
						args := append(decoder.args, old_path, diff_path, out_path)
						for b.Loop() {
							runReference(b, decoder.command, args...)
						}
						got, err := os.ReadFile(out_path)
						if err != nil || !bytes.Equal(got, new_data) {
							b.Fatalf("restored %d bytes, want %d: %v", len(got), len(new_data), err)
						}
						b.SetBytes(int64(len(new_data)))
					})
				}
			}
		})
	}
}
