package patch

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"

	hdiffgo "github.com/aesterial/hdiff-go"
	vcdiffgo "github.com/aesterial/vcdiff-go"
)

type Format string

const (
	HDIFF13    Format = "HDIFF13"
	HDIFFSF20  Format = "HDIFFSF20"
	HDIFFW26   Format = "HDIFFW26"
	HDIFF19    Format = "HDIFF19"
	KrDiff     Format = "KrDiff"
	BSDIFF40   Format = "BSDIFF40"
	BSDIFF43   Format = "ENDSLEY/BSDIFF43"
	VCDIFF     Format = "VCDIFF"
	Xdelta3    Format = "Xdelta3"
	OpenVCDIFF Format = "Open-VCDIFF"
)

type CreateOptions struct {
	Format      Format
	Compression hdiffgo.CompressionMode
	Checksum    hdiffgo.CheckMode
	WindowSize  int
	Interleaved bool
	AppHeader   string
	Secondary   string
	Raw         bool
}

func createOptions(options []CreateOptions, directory bool) (CreateOptions, error) {
	settings := CreateOptions{Format: HDIFF13, Compression: hdiffgo.Zstd}
	if len(options) != 0 {
		settings = options[len(options)-1]
	} else if directory {
		settings.Checksum = hdiffgo.CheckFadler64
	}
	if settings.Format == "" || directory && settings.Format == HDIFF19 {
		settings.Format = HDIFF13
	}
	if settings.WindowSize < 0 || settings.Checksum >= hdiffgo.CheckUnsupported || settings.Compression >= hdiffgo.CompressionUnsupported {
		return settings, hdiffgo.ErrInvalidConfig
	}
	if settings.Raw && settings.Format != BSDIFF43 || settings.Interleaved && settings.Format != OpenVCDIFF {
		return settings, hdiffgo.ErrInvalidConfig
	}
	settings.Secondary = strings.ToLower(strings.TrimSpace(settings.Secondary))
	if settings.Format != Xdelta3 && (settings.Secondary != "" && settings.Secondary != "none" || settings.AppHeader != "") {
		return settings, hdiffgo.ErrInvalidConfig
	}
	if directory && settings.Format != HDIFF13 && settings.Format != HDIFFSF20 && settings.Format != HDIFFW26 && settings.Format != KrDiff {
		return settings, fmt.Errorf("unsupported directory format %q: %w", settings.Format, hdiffgo.ErrUnsupported)
	}
	switch settings.Format {
	case HDIFF13, HDIFFSF20:
		if !directory && settings.Checksum != hdiffgo.CheckNone {
			return settings, hdiffgo.ErrInvalidConfig
		}
	case HDIFFW26:
	case BSDIFF40, BSDIFF43:
		if settings.Checksum != hdiffgo.CheckNone || settings.Compression != hdiffgo.NoComp && settings.Compression != hdiffgo.Bz2 || settings.Raw && settings.Compression == hdiffgo.Bz2 {
			return settings, hdiffgo.ErrInvalidConfig
		}
	case VCDIFF, Xdelta3, OpenVCDIFF:
		if settings.Compression != hdiffgo.NoComp || settings.Checksum != hdiffgo.CheckNone && (settings.Format == VCDIFF || settings.Checksum != hdiffgo.CheckAdler32) {
			return settings, hdiffgo.ErrInvalidConfig
		}
	case HDIFF19, KrDiff:
		if !directory {
			return settings, fmt.Errorf("directory patch requires CreateDirectory: %w", hdiffgo.ErrInvalidArgument)
		}
		if settings.WindowSize != 0 || settings.Compression != hdiffgo.NoComp && settings.Compression != hdiffgo.Zstd || settings.Checksum != hdiffgo.CheckNone && settings.Checksum != hdiffgo.CheckFadler64 {
			return settings, hdiffgo.ErrInvalidConfig
		}
	default:
		return settings, fmt.Errorf("patch format %q: %w", settings.Format, hdiffgo.ErrUnsupported)
	}
	return settings, nil
}

func Create(old []byte, new_data []byte, options ...CreateOptions) ([]byte, error) {
	settings, err := createOptions(options, false)
	if err != nil {
		return nil, err
	}
	switch settings.Format {
	case BSDIFF40, BSDIFF43:
		return createBSDiff(old, new_data, settings)
	case VCDIFF, Xdelta3, OpenVCDIFF:
		opts := vcdiffgo.CreateOptions{
			Format:      vcdiffgo.VCDIFF,
			WindowSize:  settings.WindowSize,
			Checksum:    settings.Checksum != hdiffgo.CheckNone,
			Interleaved: settings.Interleaved,
			AppHeader:   settings.AppHeader,
		}
		switch settings.Format {
		case Xdelta3:
			opts.Format = vcdiffgo.Xdelta3
		case OpenVCDIFF:
			opts.Format = vcdiffgo.OpenVCDIFF
		}
		switch strings.ToLower(strings.TrimSpace(settings.Secondary)) {
		case "lzma":
			opts.Secondary = vcdiffgo.SecondaryLZMA
		case "fgk":
			opts.Secondary = vcdiffgo.SecondaryFGK
		case "djw":
			opts.Secondary = vcdiffgo.SecondaryDJW
		case "", "none":
			opts.Secondary = vcdiffgo.SecondaryNone
		default:
			return nil, hdiffgo.ErrInvalidArgument
		}
		return vcdiffgo.Create(old, new_data, opts)
	default:
		return createHDiff(old, new_data, settings)
	}
}

func CreateTo(old io.ReaderAt, old_size int64, new_data io.ReaderAt, new_size int64, out io.Writer, options ...CreateOptions) error {
	if old == nil || new_data == nil || out == nil || old_size < 0 || new_size < 0 {
		return hdiffgo.ErrInvalidArgument
	}
	if old_size > math.MaxInt || new_size > math.MaxInt {
		return hdiffgo.ErrIntOverflow
	}
	var inputs [2]bytes.Buffer
	for i, source := range []io.ReaderAt{old, new_data} {
		size := old_size
		if i == 1 {
			size = new_size
		}
		inputs[i].Grow(int(min(size, 8<<20)))
		n, err := inputs[i].ReadFrom(io.NewSectionReader(source, 0, size))
		if err != nil {
			return err
		}
		if n != size {
			return io.ErrUnexpectedEOF
		}
	}
	diff, err := Create(inputs[0].Bytes(), inputs[1].Bytes(), options...)
	if err != nil {
		return err
	}
	return writeFull(out, diff)
}

func CreateFile(old_path string, new_path string, diff_path string, options ...CreateOptions) error {
	old, err := os.ReadFile(old_path)
	if err != nil {
		return err
	}
	new_data, err := os.ReadFile(new_path)
	if err != nil {
		return err
	}
	diff, err := Create(old, new_data, options...)
	if err != nil {
		return err
	}
	return writePatchFile(old_path, new_path, diff_path, func(out io.Writer) error {
		return writeFull(out, diff)
	})
}

func writePatchFile(old_path string, new_path string, diff_path string, write func(io.Writer) error) error {
	if diff_path == "" {
		return hdiffgo.ErrInvalidArgument
	}
	mode := os.FileMode(0600)
	if dest, err := os.Stat(diff_path); err == nil {
		if !dest.Mode().IsRegular() {
			return hdiffgo.ErrInvalidArgument
		}
		for _, name := range []string{old_path, new_path} {
			info, err := os.Stat(name)
			if err != nil {
				return err
			}
			if info.IsDir() {
				root, err := resolveDirectoryPath(name)
				if err != nil {
					return err
				}
				output, err := resolveDirectoryPath(diff_path)
				if err != nil {
					return err
				}
				if relative, err := filepath.Rel(root, output); err == nil && filepath.IsLocal(relative) {
					return fmt.Errorf("patch would overwrite input %q: %w", diff_path, hdiffgo.ErrInvalidArgument)
				}
			}
			if os.SameFile(info, dest) {
				return fmt.Errorf("patch would overwrite input %q: %w", name, hdiffgo.ErrInvalidArgument)
			}
		}
		mode = dest.Mode().Perm()
	} else if !os.IsNotExist(err) {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(diff_path), ".hdiff-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if err = temp.Chmod(mode); err == nil {
		err = write(temp)
	}
	close_err := temp.Close()
	if err != nil {
		return err
	}
	if close_err != nil {
		return close_err
	}
	return os.Rename(temp.Name(), diff_path)
}

func appendPackedUint(out []byte, value uint64) []byte {
	return appendPackedTagged(out, value, 0, 0)
}

func appendPackedSigned(out []byte, value int64) []byte {
	if value < 0 {
		return appendPackedTagged(out, uint64(-value), 1, 1)
	}
	return appendPackedTagged(out, uint64(value), 1, 0)
}

func appendPackedTagged(out []byte, value uint64, bits byte, tag byte) []byte {
	var buf [10]byte
	i := len(buf) - 1
	limit := uint64(1) << (7 - bits)
	for value >= limit {
		buf[i] = byte(value & 127)
		if i < len(buf)-1 {
			buf[i] |= 128
		}
		i--
		value >>= 7
	}
	buf[i] = byte(value) | tag<<(8-bits)
	if i < len(buf)-1 {
		buf[i] |= byte(limit)
	}
	return append(out, buf[i:]...)
}
