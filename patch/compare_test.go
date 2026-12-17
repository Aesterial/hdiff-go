package patch

import (
	"bytes"
	"cmp"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	hdiffgo "github.com/aesterial/hdiff-go"
	"github.com/aesterial/hdiff-go/routines"
)

func referenceTools(t testing.TB) (string, string) {
	t.Helper()
	var paths [2]string
	for i, tool := range []struct {
		name     string
		variable string
	}{
		{"hdiffz", "HDIFFPATCH_HDIFFZ"},
		{"hpatchz", "HDIFFPATCH_HPATCHZ"},
	} {
		name := os.Getenv(tool.variable)
		path, err := exec.LookPath(cmp.Or(name, tool.name))
		if err != nil {
			if name == "" {
				t.Skipf("set %s or install %s in PATH", tool.variable, tool.name)
			}
			t.Fatal(err)
		}
		paths[i] = path
	}
	return paths[0], paths[1]
}

func runReference(t testing.TB, command string, args ...string) []byte {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), command, args...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", cmd, err, output)
	}
	return output
}

type referenceFormat struct {
	name    string
	options CreateOptions
	flags   []string
}

func referenceFormats() []referenceFormat {
	var formats []referenceFormat
	for _, codec := range []struct {
		mode hdiffgo.CompressionMode
		flag string
	}{
		{hdiffgo.NoComp, "no"},
		{hdiffgo.Zstd, "zstd-3"},
		{hdiffgo.Zlib, "zlib-6"},
		{hdiffgo.Bz2, "bz2-9"},
		{hdiffgo.Lzma, "lzma-6-1m"},
		{hdiffgo.Lzma2, "lzma2-6-1m"},
		{hdiffgo.Lz4, "lz4"},
		{hdiffgo.Brotli, "brotli-5"},
		{hdiffgo.TinyUZ, "tuz-1m"},
	} {
		for _, format := range []Format{HDIFF13, HDIFFSF20, HDIFFW26} {
			mode := cmp.Or(codec.mode.String(), "none")
			settings := CreateOptions{Format: format, Compression: codec.mode, WindowSize: 64 << 10}
			flags := []string{"-c-" + codec.flag}
			switch format {
			case HDIFFSF20:
				flags = append(flags, "-SD-64k")
			case HDIFFW26:
				settings.Checksum = hdiffgo.CheckFadler64
				flags = append(flags, "-w-64k-2k", "-WD-64k", "-C-fadler64")
			}
			formats = append(formats, referenceFormat{string(format) + "-" + mode, settings, flags})
		}
	}
	return append(formats,
		referenceFormat{"BSDIFF40", CreateOptions{Format: BSDIFF40}, []string{"-BSD"}},
		referenceFormat{"BSDIFF43", CreateOptions{Format: BSDIFF43}, []string{"-BSD", "-SD"}},
		referenceFormat{"VCDIFF", CreateOptions{Format: VCDIFF, WindowSize: 64 << 10}, []string{"-VCD", "-w-64k-2k-64k"}},
		referenceFormat{"VCDIFF-lzma", CreateOptions{Format: Xdelta3, Secondary: "lzma", WindowSize: 64 << 10}, []string{"-VCD-6-1m", "-w-64k-2k-64k"}},
		referenceFormat{"Xdelta3", CreateOptions{Format: Xdelta3, AppHeader: "new//old/", WindowSize: 64 << 10}, nil},
		referenceFormat{"Open-VCDIFF", CreateOptions{Format: OpenVCDIFF, WindowSize: 64 << 10}, nil},
		referenceFormat{"Open-VCDIFF-adler32", CreateOptions{Format: OpenVCDIFF, Checksum: hdiffgo.CheckAdler32, WindowSize: 64 << 10}, nil},
		referenceFormat{"Open-VCDIFF-interleaved", CreateOptions{Format: OpenVCDIFF, Interleaved: true, WindowSize: 64 << 10}, nil},
		referenceFormat{"Open-VCDIFF-interleaved-adler32", CreateOptions{Format: OpenVCDIFF, Interleaved: true, Checksum: hdiffgo.CheckAdler32, WindowSize: 64 << 10}, nil},
	)
}

func comparisonData(size int) ([]byte, []byte) {
	old := createTestData(size)
	insert := createTestData(size / 4)
	for i := range insert {
		insert[i] &= 31
	}
	new_data := make([]byte, 0, size)
	new_data = append(new_data, old[size/2:]...)
	new_data = append(new_data, insert...)
	new_data = append(new_data, old[:size/4]...)
	for i := 1024; i < len(new_data); i += 8191 {
		new_data[i] ^= 0x96
	}
	return old, new_data
}

func (format referenceFormat) checkHeader(t testing.TB, diff []byte, old_size int, new_size int) {
	t.Helper()
	info, err := hdiffgo.ParseHeaderInfo(bytes.NewReader(diff), "")
	if err != nil {
		t.Fatal(err)
	}
	settings := format.options
	magic := settings.Format
	if magic == Xdelta3 || magic == OpenVCDIFF {
		magic = VCDIFF
	}
	if info.HeaderMagic != string(magic) || info.NewSize != int64(new_size) || info.Reference != nil {
		t.Fatalf("unexpected header %+v", info)
	}
	switch magic {
	case VCDIFF:
		var version, secondary byte
		if settings.Secondary == "lzma" {
			secondary = 2
		}
		if settings.Format == OpenVCDIFF && (settings.Interleaved || settings.Checksum != hdiffgo.CheckNone) {
			version = 'S'
		}
		if info.VCDiff == nil || info.VCDiff.Secondary != secondary || info.VCDiff.Version != version {
			t.Fatalf("unexpected VCDIFF header %+v", info.VCDiff)
		}
		if settings.Format == OpenVCDIFF && info.Checksum != settings.Checksum {
			t.Fatalf("unexpected Open-VCDIFF checksum %s", info.Checksum)
		}
	case BSDIFF40, BSDIFF43:
		if info.BSDiff == nil || info.Compression != hdiffgo.Bz2 {
			t.Fatalf("unexpected BSDiff header %+v", info)
		}
	default:
		if info.Compression != settings.Compression || info.OldSize != int64(old_size) || info.Checksum != settings.Checksum {
			t.Fatalf("unexpected HDiff settings %+v", info)
		}
	}
}

func TestHDiffPatchFiles(t *testing.T) {
	hdiffz, hpatchz := referenceTools(t)
	help := runReference(t, hdiffz, "-h")
	old, new_data := comparisonData(512 << 10)
	repeated := bytes.Repeat(old[4096:8192], 256)
	for i := 0; i < len(repeated); i += 4096 {
		repeated[i] = byte(i / 4096)
	}
	for _, format := range referenceFormats() {
		mode := format.options.Compression
		if (mode == hdiffgo.Lz4 || mode == hdiffgo.Brotli || mode == hdiffgo.TinyUZ) && !bytes.Contains(help, []byte("-c-"+mode.String())) {
			t.Run(format.name, func(t *testing.T) {
				t.Skipf("hdiffz built without %s", mode)
			})
			continue
		}
		for _, input := range []struct {
			name    string
			old     []byte
			newData []byte
		}{
			{"mixed", old, new_data},
			{"repeated", old[:4096], repeated},
			{"from-empty", nil, new_data[1000:5096]},
			{"to-empty", old[:4096], nil},
			{"same", old[:4096], old[:4096]},
		} {
			t.Run(format.name+"/"+input.name, func(t *testing.T) {
				root := t.TempDir()
				old_path := filepath.Join(root, "old")
				new_path := filepath.Join(root, "new")
				for path, data := range map[string][]byte{old_path: input.old, new_path: input.newData} {
					if err := os.WriteFile(path, data, 0600); err != nil {
						t.Fatal(err)
					}
				}
				if format.flags != nil {
					t.Run("hdiffz", func(t *testing.T) {
						diff_path := filepath.Join(root, "hdiffz.diff")
						args := append([]string{"-m", "-d", "-p-1"}, format.flags...)
						runReference(t, hdiffz, append(args, old_path, new_path, diff_path)...)
						diff, err := os.ReadFile(diff_path)
						if err != nil {
							t.Fatal(err)
						}
						format.checkHeader(t, diff, len(input.old), len(input.newData))
						t.Logf("%d bytes", len(diff))
						for _, threads := range []uint{1, 4} {
							got, err := Apply(input.old, diff, routines.Options{Threads: threads, Budget: 64 << 20})
							if err != nil || !bytes.Equal(got, input.newData) {
								t.Fatalf("Apply with %d threads returned %d bytes, want %d: %v", threads, len(got), len(input.newData), err)
							}
						}
					})
				}
				t.Run("go", func(t *testing.T) {
					diff_path := filepath.Join(root, "go.diff")
					if err := CreateFile(old_path, new_path, diff_path, format.options); err != nil {
						t.Fatal(err)
					}
					diff, err := os.ReadFile(diff_path)
					if err != nil {
						t.Fatal(err)
					}
					format.checkHeader(t, diff, len(input.old), len(input.newData))
					t.Logf("%d bytes", len(diff))
					out_path := filepath.Join(root, "restored")
					runReference(t, hpatchz, "-C-all", old_path, diff_path, out_path)
					got, err := os.ReadFile(out_path)
					if err != nil || !bytes.Equal(got, input.newData) {
						t.Fatalf("hpatchz returned %d bytes, want %d: %v", len(got), len(input.newData), err)
					}
				})
			})
		}
	}
}
