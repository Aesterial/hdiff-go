package patch

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"

	hdiffgo "github.com/aesterial/hdiff-go"
	packed "github.com/aesterial/hdiff-go/binary"
	"github.com/aesterial/hdiff-go/routines"
)

type Directory map[string][]byte

func ApplyDirectory(old Directory, diff []byte, options ...routines.Options) (Directory, error) {
	if err := validateDirectory(old); err != nil {
		return nil, err
	}
	out := Directory{}
	src := memoryDirectory{old}
	dst := memoryDirectory{out}
	r := bytes.NewReader(diff)
	hi, err := hdiffgo.ParseHeaderInfo(r, "")
	if err == nil {
		err = applyDirectory(r, hi, src, dst, optionsFor(options))
	}
	if err != nil {
		return nil, err
	}
	pruneDirectoryEntries(out)
	return out, nil
}

func ApplyDirectoryFiles(old_path string, diff_path string, out_path string, options ...routines.Options) error {
	f, err := os.Open(diff_path)
	if err != nil {
		return err
	}
	defer f.Close()
	hi, err := hdiffgo.ParseHeaderInfo(f, diff_path)
	if err != nil {
		return err
	}
	src, dst, err := openDirectoryRoots(old_path, out_path)
	if err != nil {
		return err
	}
	defer src.root.Close()
	defer dst.root.Close()
	return applyDirectory(f, hi, src, dst, optionsFor(options))
}

type directoryData struct {
	oldPaths   []string
	newPaths   []string
	oldRefs    []int64
	newRefs    []int64
	newSizes   []int64
	executable []int64
	same       []packed.PairIndex
}

func applyDirectory(diff io.ReaderAt, hi *hdiffgo.HeaderInfo, old directoryInput, out directoryOutput, options routines.Options) error {
	if hi == nil || hi.Reference == nil || !hi.IsInput || !hi.IsOutput {
		return fmt.Errorf("HDIFF19 directory diff required")
	}
	ri := hi.Reference
	head_options := options
	if ri.Compression != hdiffgo.Bz2 {
		head_options.Threads = 1
	}
	head, err := openPayloadReader(diff, ri.Compression, ri.HeadDataOffset, ri.HeadDataSize, ri.HeadDataCompressedSize, head_options, nil)
	if err != nil {
		return err
	}
	data, err := parseDirectoryData(head, ri)
	close_err := head.Close()
	if err != nil {
		return err
	}
	if close_err != nil {
		return close_err
	}
	old_entries := make([]directoryEntry, len(data.oldRefs))
	for i, idx := range data.oldRefs {
		name := data.oldPaths[idx]
		size, err := old.size(name)
		if err != nil {
			return fmt.Errorf("old reference %q: %w", name, err)
		}
		old_entries[i] = directoryEntry{name, size}
	}
	combined, err := newDirectoryReader(old, old_entries)
	if err != nil {
		return err
	}
	defer combined.Close()
	if combined.size != hi.OldSize || combined.size != ri.InputRefFileSize {
		return fmt.Errorf("old reference size mismatch: got %d, want %d", combined.size, hi.OldSize)
	}
	new_entries := make([]directoryEntry, len(data.newRefs))
	used := make(map[int64]bool, len(data.newRefs)+len(data.same))
	for i, idx := range data.newRefs {
		used[idx] = true
		new_entries[i] = directoryEntry{data.newPaths[idx], data.newSizes[i]}
	}
	new_total, err := directoryTotal(new_entries)
	if err != nil {
		return err
	}
	if new_total != hi.NewSize || new_total != ri.OutputRefFileSize {
		return fmt.Errorf("new reference size mismatch")
	}
	for _, pair := range data.same {
		if used[pair.New] {
			return fmt.Errorf("duplicate output file reference")
		}
		used[pair.New] = true
	}
	for i, name := range data.newPaths {
		if name == "" {
			continue
		}
		if strings.HasSuffix(name, "/") {
			err = out.mkdir(strings.TrimSuffix(name, "/"))
		} else if !used[int64(i)] {
			var f io.WriteCloser
			f, err = out.create(name, 0)
			if err == nil {
				err = f.Close()
			}
		}
		if err != nil {
			return err
		}
	}
	same_checksum, same_expected, err := directoryChecksum(hi, 2)
	if err != nil {
		return err
	}
	var copied int64
	buffer := make([]byte, 256<<10)
	for _, pair := range data.same {
		name := data.oldPaths[pair.Old]
		size, err := old.size(name)
		if err != nil {
			return err
		}
		if size > math.MaxInt64-copied {
			return fmt.Errorf("same-file size overflow")
		}
		copied += size
		f, err := old.open(name)
		if err != nil {
			return err
		}
		w, err := out.create(data.newPaths[pair.New], size)
		if err != nil {
			f.Close()
			return err
		}
		var sink io.Writer = w
		if same_checksum != nil {
			sink = directoryChecksumWriter{w, same_checksum}
		}
		n, copy_err := io.CopyBuffer(sink, io.NewSectionReader(f, 0, size), buffer)
		err = copy_err
		if err == nil && n != size {
			err = io.ErrUnexpectedEOF
		}
		close_write_err, close_read_err := w.Close(), f.Close()
		if err != nil {
			return err
		}
		if close_write_err != nil {
			return close_write_err
		}
		if close_read_err != nil {
			return close_read_err
		}
	}
	if copied != ri.SameFileSize {
		return fmt.Errorf("same-file size mismatch")
	}
	if same_checksum != nil && !bytes.Equal(same_checksum.Finish(), same_expected) {
		return fmt.Errorf("same-file checksum mismatch")
	}
	new_checksum, expected, err := directoryChecksum(hi, 1)
	if err != nil {
		return err
	}
	writer := &directoryWriter{output: out, entries: new_entries}
	defer writer.Close()
	var sink io.Writer = writer
	if new_checksum != nil {
		sink = directoryChecksumWriter{writer, new_checksum}
	}
	if err := ApplyPayload(diff, hi, combined, sink, options); err != nil {
		return err
	}
	if err := writer.Finish(); err != nil {
		return err
	}
	if new_checksum != nil && !bytes.Equal(new_checksum.Finish(), expected) {
		return fmt.Errorf("new reference checksum mismatch")
	}
	for _, idx := range data.executable {
		if err := out.executable(data.newPaths[idx]); err != nil {
			return err
		}
	}
	return nil
}

func directoryChecksum(hi *hdiffgo.HeaderInfo, index int) (hdiffgo.Checksum, []byte, error) {
	ri := hi.Reference
	if ri.ChecksumByteSize == 0 {
		return nil, nil, nil
	}
	n := hi.Checksum.Byte()
	if n == nil || int64(*n) != ri.ChecksumByteSize || ri.ChecksumByteSize > int64(len(ri.Checksums)/4) {
		return nil, nil, fmt.Errorf("invalid directory checksum size")
	}
	state := hi.Checksum.New()
	if state == nil {
		return nil, nil, fmt.Errorf("unsupported directory checksum")
	}
	start := index * int(ri.ChecksumByteSize)
	return state, ri.Checksums[start : start+int(ri.ChecksumByteSize)], nil
}

type directoryChecksumWriter struct {
	writer   io.Writer
	checksum hdiffgo.Checksum
}

func (w directoryChecksumWriter) Write(p []byte) (int, error) {
	n, err := w.writer.Write(p)
	w.checksum.Append(p[:n])
	return n, err
}

func parseDirectoryData(reader io.Reader, ri *hdiffgo.DataReferenceInfo) (*directoryData, error) {
	buf, err := io.ReadAll(reader)
	if err != nil {
		return nil, err
	}
	if int64(len(buf)) != ri.HeadDataSize {
		return nil, io.ErrUnexpectedEOF
	}
	r := bytes.NewReader(buf)
	d := &directoryData{}
	if d.oldPaths, err = readDirectoryPaths(r, ri.InputSumSize, ri.InputDirCount); err != nil {
		return nil, err
	}
	if d.newPaths, err = readDirectoryPaths(r, ri.OutputSumSize, ri.OutputDirCount); err != nil {
		return nil, err
	}
	if d.oldRefs, err = readDirectoryIndices(r, ri.InputRefFileCount, d.oldPaths); err != nil {
		return nil, err
	}
	if d.newRefs, err = readDirectoryIndices(r, ri.OutputRefFileCount, d.newPaths); err != nil {
		return nil, err
	}
	if d.newSizes, err = readDirectoryValues(r, ri.OutputRefFileCount); err != nil {
		return nil, err
	}
	if ri.SameFilePairCount < 0 || ri.SameFilePairCount > int64(r.Len()/2) {
		return nil, fmt.Errorf("invalid same-file pair count")
	}
	d.same, err = packed.ReadPairIndex(r, int(ri.SameFilePairCount), int64(len(d.newPaths))-1, int64(len(d.oldPaths))-1)
	if err != nil {
		return nil, err
	}
	for _, pair := range d.same {
		if !directoryFilePath(d.newPaths[pair.New]) || !directoryFilePath(d.oldPaths[pair.Old]) {
			return nil, fmt.Errorf("same-file entry is a directory")
		}
	}
	if d.executable, err = readDirectoryIndices(r, ri.NewExecuteCount, d.newPaths); err != nil {
		return nil, err
	}
	if ri.PrivateReservedDataSize != int64(r.Len()) {
		return nil, fmt.Errorf("invalid directory head data length")
	}
	return d, nil
}

func readDirectoryValues(r *bytes.Reader, count int64) ([]int64, error) {
	if count < 0 || count > int64(r.Len()) {
		return nil, fmt.Errorf("invalid directory value count")
	}
	return packed.ReadLongStreamAbsolute(r, int(count))
}

func readDirectoryIndices(r *bytes.Reader, count int64, paths []string) ([]int64, error) {
	if count < 0 || count > int64(r.Len()) {
		return nil, fmt.Errorf("invalid directory value count")
	}
	max_index := int64(len(paths)) - 1
	indices, err := packed.ReadLongStream(r, int(count), &max_index)
	if err != nil {
		return nil, err
	}
	for _, index := range indices {
		if !directoryFilePath(paths[index]) {
			return nil, fmt.Errorf("file reference points to directory")
		}
	}
	return indices, nil
}

func readDirectoryPaths(r *bytes.Reader, size int64, count int64) ([]string, error) {
	if size < 0 || size > int64(r.Len()) || count < 0 || count > size {
		return nil, fmt.Errorf("invalid directory path list size")
	}
	buf := make([]byte, int(size))
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	paths := make([]string, 0, int(count))
	for len(buf) > 0 {
		i := bytes.IndexByte(buf, 0)
		if i < 0 {
			return nil, fmt.Errorf("unterminated directory path")
		}
		paths = append(paths, string(buf[:i]))
		buf = buf[i+1:]
	}
	if int64(len(paths)) != count {
		return nil, fmt.Errorf("directory path count mismatch")
	}
	if err := validateDirectoryPaths(paths); err != nil {
		return nil, err
	}
	return paths, nil
}

func directoryFilePath(name string) bool {
	return name != "" && !strings.HasSuffix(name, "/")
}

func validateDirectoryPath(name string) error {
	if name == "" {
		return nil
	}
	trim := strings.TrimSuffix(name, "/")
	if !utf8.ValidString(name) || strings.ContainsAny(name, "\\:\x00") || trim == "" || trim == "." || !filepath.IsLocal(filepath.FromSlash(trim)) || path.Clean(trim) != trim {
		return fmt.Errorf("unsafe directory path %q", name)
	}
	return nil
}

func validateDirectoryPaths(paths []string) error {
	seen := make(map[string]bool, len(paths))
	for _, name := range paths {
		if err := validateDirectoryPath(name); err != nil {
			return err
		}
		key := strings.TrimSuffix(name, "/")
		if _, ok := seen[key]; ok {
			return fmt.Errorf("duplicate directory path %q", name)
		}
		seen[key] = directoryFilePath(name)
	}
	for name := range seen {
		for parent := path.Dir(name); parent != "." && parent != "/"; parent = path.Dir(parent) {
			if seen[parent] {
				return fmt.Errorf("file is a parent of %q", name)
			}
		}
	}
	return nil
}

func validateDirectory(d Directory) error {
	paths := make([]string, 0, len(d))
	for name := range d {
		paths = append(paths, name)
	}
	return validateDirectoryPaths(paths)
}

func pruneDirectoryEntries(d Directory) {
	for name := range d {
		for parent := path.Dir(strings.TrimSuffix(name, "/")); parent != "." && parent != "/"; parent = path.Dir(parent) {
			delete(d, parent+"/")
		}
	}
	delete(d, "")
}
