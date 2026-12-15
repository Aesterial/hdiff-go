package patch

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
	"strings"

	hdiffgo "github.com/aesterial/hdiff-go"
	packed "github.com/aesterial/hdiff-go/binary"
	"github.com/aesterial/hdiff-go/routines"
)

func ApplyKrDirectory(old Directory, diff []byte, options ...routines.Options) (Directory, error) {
	if err := validateDirectory(old); err != nil {
		return nil, err
	}
	out := Directory{}
	r := bytes.NewReader(diff)
	hi, err := hdiffgo.ParseHeaderInfo(r, "")
	if err == nil {
		err = applyKrDirectory(r, hi, memoryDirectory{old}, memoryDirectory{out}, optionsFor(options))
	}
	if err != nil {
		return nil, err
	}
	pruneDirectoryEntries(out)
	return out, nil
}

func ApplyKrDirectoryFiles(old_path string, diff_path string, out_path string, options ...routines.Options) error {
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
	return applyKrDirectory(f, hi, src, dst, optionsFor(options))
}

type krDirectoryData struct {
	oldEntries  []directoryEntry
	newEntries  []directoryEntry
	directories []string
	checksums   []uint64
}

func parseKrDirectoryData(reader io.Reader, ri *hdiffgo.DataReferenceInfo) (*krDirectoryData, error) {
	buf, err := io.ReadAll(reader)
	if err != nil {
		return nil, err
	}
	if int64(len(buf)) != ri.HeadDataSize {
		return nil, io.ErrUnexpectedEOF
	}
	r := bytes.NewReader(buf)
	old_paths, err := readDirectoryPaths(r, ri.InputSumSize, ri.InputDirCount)
	if err != nil {
		return nil, err
	}
	new_paths, err := readDirectoryPaths(r, ri.OutputSumSize, ri.OutputDirCount)
	if err != nil {
		return nil, err
	}
	old_indices, err := readDirectoryIndices(r, ri.InputRefFileCount, old_paths)
	if err != nil {
		return nil, err
	}
	new_indices, err := readDirectoryIndices(r, ri.OutputRefFileCount, new_paths)
	if err != nil {
		return nil, err
	}
	old_sizes, err := readDirectoryValues(r, ri.InputRefFileCount)
	if err != nil {
		return nil, err
	}
	new_sizes, err := readDirectoryValues(r, ri.OutputRefFileCount)
	if err != nil {
		return nil, err
	}
	if ri.OutputRefFileCount > int64(r.Len()) {
		return nil, fmt.Errorf("invalid KrDiff checksum count")
	}
	d := &krDirectoryData{
		oldEntries: make([]directoryEntry, len(old_indices)),
		newEntries: make([]directoryEntry, len(new_indices)),
		checksums:  make([]uint64, len(new_indices)),
	}
	for i, idx := range old_indices {
		d.oldEntries[i] = directoryEntry{old_paths[idx], old_sizes[i]}
	}
	new_files := make(map[int64]bool, len(new_indices))
	for i, idx := range new_indices {
		d.newEntries[i] = directoryEntry{new_paths[idx], new_sizes[i]}
		new_files[idx] = true
		v, err := krReadUint(r)
		if err != nil {
			return nil, err
		}
		d.checksums[i] = v
	}
	for i, name := range new_paths {
		if !new_files[int64(i)] && name != "" {
			d.directories = append(d.directories, strings.TrimSuffix(name, "/"))
		}
	}
	if r.Len() != 0 {
		return nil, fmt.Errorf("trailing KrDiff head data")
	}
	return d, nil
}

func applyKrDirectory(diff io.ReaderAt, hi *hdiffgo.HeaderInfo, old directoryInput, out directoryOutput, options routines.Options) error {
	if hi == nil || hi.Reference == nil || !hi.IsInput || !hi.IsOutput || hi.HeaderMagic != "HDIFF13" {
		return fmt.Errorf("KrDiff HDIFF19/HDIFF13 directory diff required")
	}
	ri := hi.Reference
	if ri.SameFilePairCount != 0 || ri.NewExecuteCount != 0 {
		return fmt.Errorf("unsupported KrDiff directory reference fields")
	}
	head_options := options
	if ri.Compression != hdiffgo.Bz2 {
		head_options.Threads = 1
	}
	head, err := openPayloadReader(diff, ri.Compression, ri.HeadDataOffset, ri.HeadDataSize, ri.HeadDataCompressedSize, head_options, nil)
	if err != nil {
		return err
	}
	d, err := parseKrDirectoryData(head, ri)
	close_err := head.Close()
	if err != nil {
		return err
	}
	if close_err != nil {
		return close_err
	}
	for _, e := range d.oldEntries {
		size, err := old.size(e.path)
		if err != nil {
			return err
		}
		if size != e.size {
			return fmt.Errorf("KrDiff old file size mismatch for %q: got %d, want %d", e.path, size, e.size)
		}
	}
	old_reader, err := newDirectoryReader(old, d.oldEntries)
	if err != nil {
		return err
	}
	defer old_reader.Close()
	new_total, err := directoryTotal(d.newEntries)
	if err != nil {
		return err
	}
	if old_reader.size != hi.OldSize || old_reader.size != ri.InputRefFileSize || new_total != hi.NewSize || new_total != ri.OutputRefFileSize {
		return fmt.Errorf("KrDiff reference size mismatch")
	}
	for _, name := range d.directories {
		if err := out.mkdir(name); err != nil {
			return err
		}
	}
	writer := &directoryWriter{output: out, entries: d.newEntries}
	defer writer.Close()
	digest := &krDigestWriter{writer: writer, entries: d.newEntries, expected: d.checksums}
	ci := hi.ChunkInfo
	if ci.CoverCount > ci.CoverBufSize/3 {
		return fmt.Errorf("invalid KrDiff cover count")
	}
	literal_offset := ci.CoverEndPos
	for _, size := range [2]int64{cmp.Or(ci.CompressRleCtrlBufSize, ci.RleCtrlBufSize), cmp.Or(ci.CompressRleCodeBufSize, ci.RleCodeBufSize)} {
		if literal_offset < 0 || size < 0 || size > math.MaxInt64-literal_offset {
			return hdiffgo.ErrIntOverflow
		}
		literal_offset += size
	}
	var plans [4]int
	if hi.Compression == hdiffgo.Bz2 {
		plans = payloadReaderPlans([4]int64{ci.CoverBufSize, 0, 0, ci.NewDataDiffSize}, [4]int64{ci.CompressCoverBufSize, 0, 0, ci.CompressNewDataDiffSize}, options)
	}
	covers, err := openPayloadReader(diff, hi.Compression, ci.HeadEndPos, ci.CoverBufSize, ci.CompressCoverBufSize, *routines.SingleThreaded(), &plans[0])
	if err != nil {
		return err
	}
	defer covers.Close()
	data, err := openPayloadReader(diff, hi.Compression, literal_offset, ci.NewDataDiffSize, ci.CompressNewDataDiffSize, options, &plans[3])
	if err != nil {
		return err
	}
	defer data.Close()
	buffer := make([]byte, 256<<10)
	var read_pos, written, literal_read int64
	for range ci.CoverCount {
		magnitude, sign, err := packed.ReadTagged(covers, 1)
		if err != nil {
			return err
		}
		gap, err := packed.ReadLong7Bit(covers)
		if err != nil {
			return err
		}
		length, err := packed.ReadLong7Bit(covers)
		if err != nil {
			return err
		}
		read_pos, err = krReadPosition(read_pos, magnitude, sign != 0, old_reader.size)
		if err != nil {
			return err
		}
		if gap > new_total-written || gap > ci.NewDataDiffSize-literal_read {
			return fmt.Errorf("KrDiff literal range out of bounds")
		}
		if err := krCopyN(data, digest, gap, buffer); err != nil {
			return err
		}
		written += gap
		literal_read += gap
		if length > new_total-written || read_pos > old_reader.size || length > old_reader.size-read_pos {
			return fmt.Errorf("KrDiff cover range out of bounds")
		}
		if err := krCopyN(io.NewSectionReader(old_reader, read_pos, length), digest, length, buffer); err != nil {
			return err
		}
		read_pos += length
		written += length
	}
	tail := new_total - written
	if tail != ci.NewDataDiffSize-literal_read {
		return fmt.Errorf("KrDiff literal size mismatch")
	}
	if err := krCopyN(data, digest, tail, buffer); err != nil {
		return err
	}
	if err := requireEOF(covers); err != nil {
		return err
	}
	if err := requireEOF(data); err != nil {
		return err
	}
	if err := digest.Finish(); err != nil {
		return err
	}
	return writer.Finish()
}

func krReadPosition(pos int64, magnitude int64, negative bool, size int64) (int64, error) {
	if size == 0 {
		if pos != 0 || magnitude != 0 {
			return 0, fmt.Errorf("KrDiff cover requires old data")
		}
		return 0, nil
	}
	if negative {
		pos -= magnitude
		if pos < 0 {
			pos %= size
			if pos < 0 {
				pos += size
			}
		}
		return pos, nil
	}
	sum := uint64(pos) + uint64(magnitude)
	if sum > uint64(size) {
		sum = (sum-1)%uint64(size) + 1
	}
	return int64(sum), nil
}

func krCopyN(src io.Reader, dst io.Writer, n int64, buf []byte) error {
	written, err := io.CopyBuffer(dst, io.LimitReader(src, n), buf)
	if err == nil && written != n {
		return io.ErrUnexpectedEOF
	}
	return err
}

type krDigestWriter struct {
	writer   io.Writer
	entries  []directoryEntry
	expected []uint64
	index    int
	position int64
	state    hdiffgo.Checksum
}

func (w *krDigestWriter) advance() error {
	for w.index < len(w.entries) {
		if w.state == nil {
			w.state = hdiffgo.CheckFadler64.New()
			if w.state == nil {
				return fmt.Errorf("fadler64 checksum unavailable")
			}
		}
		if w.position < w.entries[w.index].size {
			return nil
		}
		if binary.LittleEndian.Uint64(w.state.Finish()) != w.expected[w.index] {
			return fmt.Errorf("KrDiff checksum mismatch for %q", w.entries[w.index].path)
		}
		w.index++
		w.position = 0
		w.state = nil
	}
	return nil
}

func (w *krDigestWriter) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		if err := w.advance(); err != nil {
			return total, err
		}
		if w.index == len(w.entries) {
			return total, io.ErrShortWrite
		}
		step := int64(len(p))
		if rem := w.entries[w.index].size - w.position; step > rem {
			step = rem
		}
		n, err := w.writer.Write(p[:int(step)])
		w.state.Append(p[:n])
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

func (w *krDigestWriter) Finish() error {
	if err := w.advance(); err != nil {
		return err
	}
	if w.index != len(w.entries) {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func krReadUint(r io.Reader) (uint64, error) {
	var value uint64
	var b [1]byte
	for i := 0; i < 10; i++ {
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return 0, err
		}
		if value > math.MaxUint64>>7 {
			return 0, fmt.Errorf("KrDiff integer overflow")
		}
		value = (value << 7) | uint64(b[0]&127)
		if b[0]&128 == 0 {
			return value, nil
		}
	}
	return 0, fmt.Errorf("KrDiff integer overflow")
}
