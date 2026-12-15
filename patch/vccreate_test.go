package patch

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	hdiffgo "github.com/aesterial/hdiff-go"
)

func TestCreateVCDiffVariants(t *testing.T) {
	old := createTestData(16384)
	shifted := append([]byte("new prefix"), old[1024:12001]...)
	shifted = append(shifted, bytes.Repeat([]byte{199}, 113)...)
	shifted = append(shifted, old[301:12901]...)
	for _, options := range []CreateOptions{
		{Format: VCDIFF},
		{Format: Xdelta3},
		{Format: Xdelta3, AppHeader: "new.bin//old.bin/"},
		{Format: OpenVCDIFF},
		{Format: OpenVCDIFF, Checksum: hdiffgo.CheckAdler32},
		{Format: OpenVCDIFF, Interleaved: true},
		{Format: OpenVCDIFF, Interleaved: true, Checksum: hdiffgo.CheckAdler32},
	} {
		options.WindowSize = 4096
		for _, test := range []struct {
			name    string
			old     []byte
			newData []byte
		}{
			{"empty", nil, nil},
			{"removed", old, nil},
			{"identical", old, old},
			{"shifted", old, shifted},
			{"self copies", nil, bytes.Repeat([]byte("abcDEFGH"), 8192)},
			{"runs", nil, bytes.Repeat([]byte{42}, 65536)},
			{"literals", nil, createTestData(65537)},
		} {
			t.Run(string(options.Format)+"/"+test.name, func(t *testing.T) {
				diff, err := Create(test.old, test.newData, options)
				if err != nil {
					t.Fatal(err)
				}
				got, err := Apply(test.old, diff)
				if err != nil || !bytes.Equal(got, test.newData) {
					t.Fatalf("round trip got %d bytes, want %d: %v", len(got), len(test.newData), err)
				}
				info, err := hdiffgo.ParseHeaderInfo(bytes.NewReader(diff), "")
				if err != nil {
					t.Fatal(err)
				}
				windows := max(1, (len(test.newData)+options.WindowSize-1)/options.WindowSize)
				if info.VCDiff == nil || info.VCDiff.WindowCount != int64(windows) || info.NewSize != int64(len(test.newData)) {
					t.Fatalf("invalid window metadata: %+v", info)
				}
				want_checksum := hdiffgo.CheckNone
				if options.Format == Xdelta3 || options.Checksum == hdiffgo.CheckAdler32 {
					want_checksum = hdiffgo.CheckAdler32
				}
				if info.Checksum != want_checksum {
					t.Fatalf("checksum=%v, want %v", info.Checksum, want_checksum)
				}
			})
		}
	}
}

func TestCreateVCDiffCompactCopiesAndRuns(t *testing.T) {
	old := createTestData(2 << 20)
	for _, test := range []struct {
		old     []byte
		newData []byte
	}{
		{old, old},
		{nil, bytes.Repeat([]byte("abcdefgh"), 1<<18)},
		{nil, bytes.Repeat([]byte{99}, 2<<20)},
	} {
		diff, err := Create(test.old, test.newData, CreateOptions{Format: VCDIFF})
		if err != nil {
			t.Fatal(err)
		}
		if len(diff) > 1024 {
			t.Fatalf("expected compact COPY/RUN encoding, got %d bytes", len(diff))
		}
		got, err := Apply(test.old, diff)
		if err != nil || !bytes.Equal(got, test.newData) {
			t.Fatalf("large round trip: %v", err)
		}
	}
}

func TestCreateVCDiffSecondary(t *testing.T) {
	old := createTestData(100003)
	new_data := createTestData(200003)
	for i := range new_data {
		new_data[i] %= 7
	}
	new_data = append(new_data[:130003], old[153:99123]...)
	for _, secondary := range []string{"none", "djw", "fgk", "lzma"} {
		t.Run(secondary, func(t *testing.T) {
			diff, err := Create(old, new_data, CreateOptions{Format: Xdelta3, Secondary: secondary, WindowSize: 16384, AppHeader: "output.bin//source.bin/"})
			if err != nil {
				t.Fatal(err)
			}
			got, err := Apply(old, diff)
			if err != nil || !bytes.Equal(got, new_data) {
				t.Fatalf("secondary round trip: %v", err)
			}
			info, err := hdiffgo.ParseHeaderInfo(bytes.NewReader(diff), "")
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]byte{"none": 0, "djw": 1, "lzma": 2, "fgk": 16}[secondary]
			if info.VCDiff.Secondary != want {
				t.Fatalf("secondary ID=%d, want %d", info.VCDiff.Secondary, want)
			}
		})
	}
}

func TestXdelta3External(t *testing.T) {
	command := os.Getenv("HDIFFPATCH_XDELTA3")
	if command == "" {
		t.Skip("set HDIFFPATCH_XDELTA3 to an upstream xdelta3 executable")
	}
	old := createTestData(16384)
	new_data := createTestData(65536)
	for i := range new_data {
		new_data[i] %= 7
	}
	for _, secondary := range []struct {
		name string
		id   byte
	}{
		{"none", 0},
		{"lzma", 2},
		{"djw", 1},
		{"fgk", 16},
	} {
		t.Run(secondary.name, func(t *testing.T) {
			root := t.TempDir()
			old_path := filepath.Join(root, "old")
			new_path := filepath.Join(root, "new")
			diff_path := filepath.Join(root, "go.diff")
			output_path := filepath.Join(root, "output")
			diff, err := Create(old, new_data, CreateOptions{Format: Xdelta3, Secondary: secondary.name, WindowSize: 16384, AppHeader: "new//old/"})
			if err != nil {
				t.Fatal(err)
			}
			for path, data := range map[string][]byte{old_path: old, new_path: new_data, diff_path: diff} {
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			runReference(t, command, "-f", "-d", "-s", old_path, diff_path, output_path)
			got, err := os.ReadFile(output_path)
			if err != nil || !bytes.Equal(got, new_data) {
				t.Fatalf("native decode returned %d bytes, want %d: %v", len(got), len(new_data), err)
			}
			diff_path = filepath.Join(root, "xdelta3.diff")
			args := []string{"-e", "-S", secondary.name, "-W", "16384", "-s", old_path}
			if secondary.name == "fgk" {
				args = append(args, "-N")
			}
			runReference(t, command, append(args, new_path, diff_path)...)
			diff, err = os.ReadFile(diff_path)
			if err != nil {
				t.Fatal(err)
			}
			info, err := hdiffgo.ParseHeaderInfo(bytes.NewReader(diff), diff_path)
			if err != nil {
				t.Fatal(err)
			}
			if info.VCDiff == nil || info.VCDiff.Secondary != secondary.id || info.VCDiff.WindowCount != 4 {
				t.Fatalf("unexpected xdelta3 header %+v", info.VCDiff)
			}
			got, err = Apply(old, diff)
			if err != nil || !bytes.Equal(got, new_data) {
				t.Fatalf("Go decode returned %d bytes, want %d: %v", len(got), len(new_data), err)
			}
		})
	}
}

func TestEncodeVCDiffCombinedInstructions(t *testing.T) {
	old := []byte("0123456789abcdefgh")
	new_data := []byte("x0123y0123")
	operations := []vcdiffOperation{
		{kind: 1, position: 0, length: 1},
		{kind: 3, source: true, position: 1, length: 4, address: 0},
		{kind: 1, position: 5, length: 1},
		{kind: 3, source: true, position: 6, length: 4, address: 0},
	}
	for _, interleaved := range []bool{false, true} {
		sections, source_position, source_size, err := encodeVCDiffWindow(new_data, operations, 0, interleaved)
		if err != nil || source_position != 0 || source_size != 4 {
			t.Fatalf("invalid encoding: %d %d %v", source_position, source_size, err)
		}
		version := byte(0)
		if interleaved {
			version = 'S'
		}
		body := appendPackedUint(nil, uint64(len(new_data)))
		body = append(body, 0)
		for _, section := range sections {
			body = appendPackedUint(body, uint64(len(section)))
		}
		for _, section := range sections {
			body = append(body, section...)
		}
		diff := []byte{0xd6, 0xc3, 0xc4, version, 0, 1, 4, 0}
		diff = appendPackedUint(diff, uint64(len(body)))
		diff = append(diff, body...)
		got, err := Apply(old, diff)
		if err != nil || !bytes.Equal(got, new_data) {
			t.Fatalf("combined instructions: %v", err)
		}
	}
}
