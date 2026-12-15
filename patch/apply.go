package patch

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	hdiffgo "github.com/aesterial/hdiff-go"
	"github.com/aesterial/hdiff-go/routines"
)

func optionsFor(options []routines.Options) routines.Options {
	if len(options) > 0 {
		return options[len(options)-1]
	}
	return *routines.DefaultOptions()
}

func Apply(old []byte, diff []byte, options ...routines.Options) ([]byte, error) {
	var out bytes.Buffer
	if err := ApplyTo(bytes.NewReader(old), int64(len(old)), bytes.NewReader(diff), int64(len(diff)), &out, options...); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func ApplyTo(old io.ReaderAt, old_size int64, diff io.ReaderAt, diff_size int64, out io.Writer, options ...routines.Options) error {
	if old == nil || diff == nil || out == nil || old_size < 0 || diff_size < 0 {
		return hdiffgo.ErrInvalidArgument
	}
	info, err := hdiffgo.ParseHeaderInfo(io.NewSectionReader(diff, 0, diff_size), "")
	if err != nil {
		return err
	}
	if info.Reference != nil {
		return fmt.Errorf("directory patch requires ApplyDirectory: %w", hdiffgo.ErrInvalidArgument)
	}
	if info.BSDiff != nil || info.VCDiff != nil {
		info.OldSize = old_size
	} else if old_size != info.OldSize {
		return fmt.Errorf("old data size is %d, expected %d: %w", old_size, info.OldSize, hdiffgo.ErrInvalidArgument)
	}
	settings := optionsFor(options)
	if info.Compression == hdiffgo.Bz2 {
		if writer, ok := out.(*routines.AsyncWriter); ok {
			buffers := uint(cap(writer.Free) + 1)
			if writer.BufferSize > settings.Budget/buffers {
				settings.Budget = 0
			} else {
				settings.Budget -= writer.BufferSize * buffers
			}
		}
	}
	return ApplyPayload(io.NewSectionReader(diff, 0, diff_size), info, io.NewSectionReader(old, 0, old_size), out, settings)
}

func ApplyFile(old_path string, diff_path string, out_path string, options ...routines.Options) (err error) {
	if out_path == "" {
		return hdiffgo.ErrInvalidArgument
	}
	old, err := os.Open(old_path)
	if err != nil {
		return err
	}
	defer old.Close()
	old_info, err := old.Stat()
	if err != nil {
		return err
	}
	diff, err := os.Open(diff_path)
	if err != nil {
		return err
	}
	defer diff.Close()
	diff_info, err := diff.Stat()
	if err != nil {
		return err
	}
	mode := old_info.Mode().Perm()
	if existing, stat_err := os.Stat(out_path); stat_err == nil {
		if existing.IsDir() {
			return fmt.Errorf("output is a directory: %w", hdiffgo.ErrInvalidArgument)
		}
		mode = existing.Mode().Perm()
	} else if !os.IsNotExist(stat_err) {
		return stat_err
	}
	temp, err := os.CreateTemp(filepath.Dir(out_path), "."+filepath.Base(out_path)+".hdiff-*")
	if err != nil {
		return err
	}
	defer func() {
		temp.Close()
		os.Remove(temp.Name())
	}()
	if err = temp.Chmod(mode); err != nil {
		return err
	}
	settings := optionsFor(options)
	config := settings.Config(ioBufferSize)
	if config.IsAsync() {
		writer := routines.NewAsyncWriter(temp, *config)
		defer func() {
			err = errors.Join(err, writer.Close())
		}()
		if err = ApplyTo(old, old_info.Size(), diff, diff_info.Size(), writer, options...); err != nil {
			return err
		}
		if err = writer.Finish(); err != nil {
			return err
		}
	} else {
		buffer := bufio.NewWriterSize(temp, ioBufferSize)
		if err = ApplyTo(old, old_info.Size(), diff, diff_info.Size(), buffer, options...); err != nil {
			return err
		}
		if err = buffer.Flush(); err != nil {
			return err
		}
		if err = temp.Close(); err != nil {
			return err
		}
	}
	return os.Rename(temp.Name(), out_path)
}
