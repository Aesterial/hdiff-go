package patch

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

type directoryEntry struct {
	path string
	size int64
}

type directoryReadFile interface {
	io.ReaderAt
	io.Closer
}

type directoryInput interface {
	open(string) (directoryReadFile, error)
	size(string) (int64, error)
}

type directoryOutput interface {
	mkdir(string) error
	create(string, int64) (io.WriteCloser, error)
	executable(string) error
}

func directoryTotal(entries []directoryEntry) (int64, error) {
	var total int64
	for _, e := range entries {
		if e.size < 0 || e.size > math.MaxInt64-total {
			return 0, fmt.Errorf("directory size overflow")
		}
		total += e.size
	}
	return total, nil
}

type memoryDirectory struct {
	data Directory
}

type memoryReadFile struct {
	*bytes.Reader
}

func (memoryReadFile) Close() error {
	return nil
}

func (m memoryDirectory) open(name string) (directoryReadFile, error) {
	b, ok := m.data[name]
	if !ok {
		return nil, fmt.Errorf("file %q: %w", name, os.ErrNotExist)
	}
	return memoryReadFile{bytes.NewReader(b)}, nil
}

func (m memoryDirectory) size(name string) (int64, error) {
	b, ok := m.data[name]
	if !ok {
		return 0, fmt.Errorf("file %q: %w", name, os.ErrNotExist)
	}
	return int64(len(b)), nil
}

func (m memoryDirectory) mkdir(name string) error {
	if name != "" {
		m.data[name+"/"] = nil
	}
	return nil
}

func (m memoryDirectory) executable(string) error {
	return nil
}

func (m memoryDirectory) create(name string, size int64) (io.WriteCloser, error) {
	if size < 0 || uint64(size) > uint64(^uint(0)>>1) {
		return nil, fmt.Errorf("file size overflow")
	}
	m.data[name] = []byte{}
	return &memoryDirectoryWriter{data: m.data, name: name, remaining: size}, nil
}

type memoryDirectoryWriter struct {
	data      Directory
	name      string
	remaining int64
}

func (w *memoryDirectoryWriter) Write(p []byte) (int, error) {
	n := len(p)
	if int64(n) > w.remaining {
		n = int(w.remaining)
	}
	w.data[w.name] = append(w.data[w.name], p[:n]...)
	w.remaining -= int64(n)
	if n < len(p) {
		return n, io.ErrShortWrite
	}
	return n, nil
}

func (w *memoryDirectoryWriter) Close() error {
	return nil
}

type diskDirectory struct {
	root *os.Root
}

func (d diskDirectory) open(name string) (directoryReadFile, error) {
	f, err := d.root.Open(name)
	if err != nil {
		return nil, err
	}
	s, err := f.Stat()
	if err != nil || !s.Mode().IsRegular() {
		f.Close()
		if err == nil {
			err = fmt.Errorf("not a regular file: %q", name)
		}
		return nil, err
	}
	return f, nil
}

func (d diskDirectory) size(name string) (int64, error) {
	s, err := d.root.Stat(name)
	if err != nil {
		return 0, err
	}
	if !s.Mode().IsRegular() {
		return 0, fmt.Errorf("not a regular file: %q", name)
	}
	return s.Size(), nil
}

func (d diskDirectory) mkdir(name string) error {
	return d.root.MkdirAll(filepath.FromSlash(name), 0755)
}

func (d diskDirectory) create(name string, size int64) (io.WriteCloser, error) {
	if size < 0 {
		return nil, fmt.Errorf("negative output size")
	}
	if err := d.root.MkdirAll(filepath.FromSlash(path.Dir(name)), 0755); err != nil {
		return nil, err
	}
	if err := d.root.Remove(filepath.FromSlash(name)); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	return d.root.OpenFile(filepath.FromSlash(name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
}

func (d diskDirectory) executable(name string) error {
	s, err := d.root.Stat(name)
	if err != nil {
		return err
	}
	return d.root.Chmod(name, s.Mode().Perm()|0111)
}

func openDirectoryRoots(old_path string, out_path string) (diskDirectory, diskDirectory, error) {
	var zero diskDirectory
	old_abs, err := filepath.EvalSymlinks(old_path)
	if err != nil {
		return zero, zero, err
	}
	old_abs, err = filepath.Abs(old_abs)
	if err != nil {
		return zero, zero, err
	}
	out_abs, err := resolveDirectoryPath(out_path)
	if err != nil {
		return zero, zero, err
	}
	for _, pair := range [][2]string{{old_abs, out_abs}, {out_abs, old_abs}} {
		if !strings.EqualFold(filepath.VolumeName(pair[0]), filepath.VolumeName(pair[1])) {
			continue
		}
		rel, err := filepath.Rel(pair[0], pair[1])
		if err != nil {
			return zero, zero, err
		}
		if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
			return zero, zero, fmt.Errorf("old and output directories overlap")
		}
	}
	if err := os.MkdirAll(out_abs, 0755); err != nil {
		return zero, zero, err
	}
	a, err := os.OpenRoot(old_abs)
	if err != nil {
		return zero, zero, err
	}
	b, err := os.OpenRoot(out_abs)
	if err != nil {
		a.Close()
		return zero, zero, err
	}
	return diskDirectory{a}, diskDirectory{b}, nil
}

func resolveDirectoryPath(name string) (string, error) {
	abs, err := filepath.Abs(name)
	if err != nil {
		return "", err
	}
	var missing []string
	for {
		resolved, err := filepath.EvalSymlinks(abs)
		if err == nil {
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return resolved, nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(abs)
		if parent == abs {
			return "", err
		}
		missing = append(missing, filepath.Base(abs))
		abs = parent
	}
}

type directoryReader struct {
	source  directoryInput
	entries []directoryEntry
	starts  []int64
	size    int64
	mu      sync.Mutex
	file    directoryReadFile
	index   int
}

func newDirectoryReader(source directoryInput, entries []directoryEntry) (*directoryReader, error) {
	total, err := directoryTotal(entries)
	if err != nil {
		return nil, err
	}
	starts := make([]int64, len(entries))
	for i := 1; i < len(entries); i++ {
		starts[i] = starts[i-1] + entries[i-1].size
	}
	return &directoryReader{source: source, entries: entries, starts: starts, size: total, index: -1}, nil
}

func (r *directoryReader) ReadAt(p []byte, off int64) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if off < 0 {
		return 0, fmt.Errorf("negative read offset")
	}
	if len(p) == 0 {
		return 0, nil
	}
	if off >= r.size {
		return 0, io.EOF
	}
	total := 0
	for len(p) > 0 && off < r.size {
		i := sort.Search(len(r.entries), func(i int) bool {
			return r.starts[i]+r.entries[i].size > off
		})
		if i != r.index {
			if r.file != nil {
				if err := r.file.Close(); err != nil {
					return total, err
				}
				r.file = nil
			}
			f, err := r.source.open(r.entries[i].path)
			if err != nil {
				return total, err
			}
			r.file = f
			r.index = i
		}
		step := int64(len(p))
		if remain := r.entries[i].size - (off - r.starts[i]); step > remain {
			step = remain
		}
		n, err := r.file.ReadAt(p[:int(step)], off-r.starts[i])
		total += n
		off += int64(n)
		p = p[n:]
		if err != nil {
			return total, err
		}
		if int64(n) != step {
			return total, io.ErrUnexpectedEOF
		}
	}
	if len(p) > 0 {
		return total, io.EOF
	}
	return total, nil
}

func (r *directoryReader) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.file != nil {
		err := r.file.Close()
		r.file = nil
		return err
	}
	return nil
}

type directoryWriter struct {
	output   directoryOutput
	entries  []directoryEntry
	index    int
	position int64
	file     io.WriteCloser
}

func (w *directoryWriter) advance() error {
	for w.index < len(w.entries) {
		if w.file == nil {
			f, err := w.output.create(w.entries[w.index].path, w.entries[w.index].size)
			if err != nil {
				return err
			}
			w.file = f
		}
		if w.position < w.entries[w.index].size {
			return nil
		}
		if err := w.file.Close(); err != nil {
			return err
		}
		w.file = nil
		w.index++
		w.position = 0
	}
	return nil
}

func (w *directoryWriter) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		if err := w.advance(); err != nil {
			return total, err
		}
		if w.index == len(w.entries) {
			return total, io.ErrShortWrite
		}
		step := int64(len(p))
		if remain := w.entries[w.index].size - w.position; step > remain {
			step = remain
		}
		n, err := w.file.Write(p[:int(step)])
		w.position += int64(n)
		total += n
		p = p[n:]
		if err != nil {
			return total, err
		}
		if int64(n) != step {
			return total, io.ErrShortWrite
		}
	}
	return total, nil
}

func (w *directoryWriter) Finish() error {
	if err := w.advance(); err != nil {
		return err
	}
	if w.index != len(w.entries) {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func (w *directoryWriter) Close() error {
	if w.file != nil {
		err := w.file.Close()
		w.file = nil
		return err
	}
	return nil
}
