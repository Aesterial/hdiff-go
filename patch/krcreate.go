package patch

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"

	hdiffgo "github.com/aesterial/hdiff-go"
	"github.com/klauspost/compress/zstd"
)

const krBlockSize = 4096

func CreateKrDirectory(old Directory, new_dir Directory) ([]byte, error) {
	old_tree, err := memoryTree(old)
	if err != nil {
		return nil, err
	}
	new_tree, err := memoryTree(new_dir)
	if err != nil {
		return nil, err
	}
	var literals bytes.Buffer
	meta, err := krCreate(old_tree, new_tree, &literals)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := krWritePatch(&out, meta, bytes.NewReader(literals.Bytes()), int64(literals.Len())); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func CreateKrDirectoryFiles(old_path string, new_path string, diff_path string) error {
	old_root, err := os.OpenRoot(old_path)
	if err != nil {
		return err
	}
	defer old_root.Close()
	new_root, err := os.OpenRoot(new_path)
	if err != nil {
		return err
	}
	defer new_root.Close()
	old_tree, err := diskTree(old_root)
	if err != nil {
		return err
	}
	new_tree, err := diskTree(new_root)
	if err != nil {
		return err
	}
	spool, err := os.CreateTemp("", "hdiff-go-kr-*")
	if err != nil {
		return err
	}
	defer os.Remove(spool.Name())
	defer spool.Close()
	meta, err := krCreate(old_tree, new_tree, spool)
	if err != nil {
		return err
	}
	n, err := spool.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	if _, err := spool.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return writePatchFile(old_path, new_path, diff_path, func(out io.Writer) error {
		buffered := bufio.NewWriterSize(out, ioBufferSize)
		if err := krWritePatch(buffered, meta, spool, n); err != nil {
			return err
		}
		return buffered.Flush()
	})
}

type krCreateCover struct {
	oldPosition int64
	gap         int64
	length      int64
}

type krCreateMetadata struct {
	oldTree        *directoryTree
	newTree        *directoryTree
	oldSize        int64
	newSize        int64
	oldDigests     []uint64
	newDigests     []uint64
	head           []byte
	covers         []byte
	headRawSize    int64
	coverRawSize   int64
	literalRawSize int64
	coverCount     int
}

func krCreate(old_tree *directoryTree, new_tree *directoryTree, literals io.Writer) (*krCreateMetadata, error) {
	old_reader, err := newDirectoryReader(old_tree.source, old_tree.files)
	if err != nil {
		return nil, err
	}
	defer old_reader.Close()
	new_reader, err := newDirectoryReader(new_tree.source, new_tree.files)
	if err != nil {
		return nil, err
	}
	defer new_reader.Close()
	old_digests, err := krDigestFiles(old_tree)
	if err != nil {
		return nil, err
	}
	new_digests, err := krDigestFiles(new_tree)
	if err != nil {
		return nil, err
	}
	meta := &krCreateMetadata{
		oldTree:    old_tree,
		newTree:    new_tree,
		oldSize:    old_reader.size,
		newSize:    new_reader.size,
		oldDigests: old_digests,
		newDigests: new_digests,
	}
	head := krEncodeHead(old_tree, new_tree, new_digests)
	meta.headRawSize = int64(len(head))
	compressor, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderConcurrency(1))
	if err != nil {
		return nil, err
	}
	defer compressor.Close()
	meta.head = krCompressMetadata(compressor, head)
	encoder, err := zstd.NewWriter(literals, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderConcurrency(1))
	if err != nil {
		return nil, err
	}
	buffered := bufio.NewWriterSize(encoder, 256<<10)
	covers, raw_size, err := krFindCovers(old_reader, new_reader, buffered)
	if err == nil {
		err = buffered.Flush()
	}
	close_err := encoder.Close()
	if err == nil {
		err = close_err
	}
	if err != nil {
		return nil, err
	}
	meta.literalRawSize = raw_size
	meta.coverCount = len(covers)
	var encoded []byte
	var read_pos int64
	for _, c := range covers {
		encoded = appendPackedSigned(encoded, c.oldPosition-read_pos)
		encoded = appendPackedUint(encoded, uint64(c.gap))
		encoded = appendPackedUint(encoded, uint64(c.length))
		read_pos = c.oldPosition + c.length
	}
	meta.coverRawSize = int64(len(encoded))
	meta.covers = krCompressMetadata(compressor, encoded)
	return meta, nil
}

func krCompressMetadata(encoder *zstd.Encoder, data []byte) []byte {
	if len(data) == 0 {
		return data
	}
	compressed := encoder.EncodeAll(data, nil)
	if len(compressed) < len(data) {
		return compressed
	}
	return data
}

func krDigestFiles(tree *directoryTree) ([]uint64, error) {
	result := make([]uint64, len(tree.files))
	buf := make([]byte, 256<<10)
	for i, e := range tree.files {
		f, err := tree.source.open(e.path)
		if err != nil {
			return nil, err
		}
		state := hdiffgo.CheckFadler64.New()
		if state == nil {
			f.Close()
			return nil, fmt.Errorf("fadler64 checksum unavailable")
		}
		n, copy_err := io.CopyBuffer(directoryChecksumWriter{io.Discard, state}, io.NewSectionReader(f, 0, e.size), buf)
		err = copy_err
		if err == nil && n != e.size {
			err = io.ErrUnexpectedEOF
		}
		close_err := f.Close()
		if err != nil {
			return nil, err
		}
		if close_err != nil {
			return nil, close_err
		}
		result[i] = binary.LittleEndian.Uint64(state.Finish())
	}
	return result, nil
}

func krEncodeHead(old_tree *directoryTree, new_tree *directoryTree, digests []uint64) []byte {
	var head []byte
	for _, tree := range []*directoryTree{old_tree, new_tree} {
		for _, name := range tree.paths {
			head = append(head, name...)
			head = append(head, 0)
		}
	}
	for _, tree := range []*directoryTree{old_tree, new_tree} {
		start := len(tree.paths) - len(tree.files)
		for i := range tree.files {
			v := uint64(0)
			if i == 0 {
				v = uint64(start)
			}
			head = appendPackedUint(head, v)
		}
	}
	for _, tree := range []*directoryTree{old_tree, new_tree} {
		for _, e := range tree.files {
			head = appendPackedUint(head, uint64(e.size))
		}
	}
	for _, v := range digests {
		head = appendPackedUint(head, v)
	}
	return head
}

func krFoldDigests(digests []uint64, files []directoryEntry) uint64 {
	acc := uint64(1)
	for i, d := range digests {
		a := uint32(acc) + uint32(d) - 1
		s := uint32(acc>>32) + uint32(d>>32) + uint32(uint64(files[i].size)*uint64(uint32(acc)-1))
		acc = uint64(a) | (uint64(s) << 32)
	}
	return acc
}

func krWritePatch(out io.Writer, m *krCreateMetadata, literals io.Reader, literal_compressed_size int64) error {
	header := []byte("HDIFF19&zstd&fadler64\x00\x01\x01")
	head_comp := int64(0)
	if int64(len(m.head)) < m.headRawSize {
		head_comp = int64(len(m.head))
	}
	dir_fields := []uint64{
		uint64(len(m.oldTree.paths)), directoryPathSize(m.oldTree.paths),
		uint64(len(m.newTree.paths)), directoryPathSize(m.newTree.paths),
		uint64(len(m.oldTree.files)), uint64(m.oldSize),
		uint64(len(m.newTree.files)), uint64(m.newSize),
		0, 0, 0, 0, 0, 0,
		uint64(m.headRawSize), uint64(head_comp), 8,
	}
	for _, v := range dir_fields {
		header = appendPackedUint(header, v)
	}
	header = binary.LittleEndian.AppendUint64(header, krFoldDigests(m.oldDigests, m.oldTree.files))
	header = binary.LittleEndian.AppendUint64(header, krFoldDigests(m.newDigests, m.newTree.files))
	header = binary.LittleEndian.AppendUint64(header, 1)
	header = binary.LittleEndian.AppendUint64(header, 0)
	header = append(header, m.head...)
	header = append(header, "HDIFF13&zstd\x00"...)
	cover_comp := int64(0)
	if int64(len(m.covers)) < m.coverRawSize {
		cover_comp = int64(len(m.covers))
	}
	literal_comp := literal_compressed_size
	if m.literalRawSize == 0 {
		literal_comp = 0
	}
	clip_fields := []uint64{
		uint64(m.newSize), uint64(m.oldSize), uint64(m.coverCount),
		uint64(m.coverRawSize), uint64(cover_comp),
		0, 0,
		0, 0,
		uint64(m.literalRawSize), uint64(literal_comp),
	}
	for _, v := range clip_fields {
		header = appendPackedUint(header, v)
	}
	header = append(header, m.covers...)
	if _, err := out.Write(header); err != nil {
		return err
	}
	if m.literalRawSize != 0 {
		n, err := io.Copy(out, literals)
		if err != nil {
			return err
		}
		if n != literal_compressed_size {
			return io.ErrUnexpectedEOF
		}
	}
	return nil
}

func krHash(data []byte) uint64 {
	var h uint64
	for _, b := range data {
		h = h*257 + uint64(b)
	}
	return h
}

type krCandidates struct {
	positions [4]int64
	count     int
}

type krReadCache struct {
	reader io.ReaderAt
	size   int64
	start  int64
	data   []byte
	valid  int
}

func (c *krReadCache) view(pos int64, n int) ([]byte, error) {
	if pos < c.start || pos+int64(n) > c.start+int64(c.valid) {
		c.start = pos
		take := int64(len(c.data))
		if remaining := c.size - pos; take > remaining {
			take = remaining
		}
		read, err := c.reader.ReadAt(c.data[:int(take)], pos)
		c.valid = read
		if err != nil {
			return nil, err
		}
		if int64(read) != take {
			return nil, io.ErrUnexpectedEOF
		}
	}
	offset := int(pos - c.start)
	return c.data[offset : offset+n], nil
}

func krFindCovers(old *directoryReader, new_data *directoryReader, literal io.Writer) ([]krCreateCover, int64, error) {
	index := make(map[uint64]krCandidates)
	old_buffer := make([]byte, 256<<10)
	for pos := int64(0); pos+krBlockSize <= old.size; {
		take := int64(len(old_buffer))
		if rem := old.size - pos; take > rem {
			take = rem
		}
		take -= take % krBlockSize
		if _, err := old.ReadAt(old_buffer[:int(take)], pos); err != nil {
			return nil, 0, err
		}
		for i := 0; i < int(take); i += krBlockSize {
			h := krHash(old_buffer[i : i+krBlockSize])
			entry := index[h]
			if entry.count < 4 {
				entry.positions[entry.count] = pos + int64(i)
				entry.count++
				index[h] = entry
			}
		}
		pos += take
	}
	if len(index) == 0 {
		if err := krCopyN(io.NewSectionReader(new_data, 0, new_data.size), literal, new_data.size, old_buffer); err != nil {
			return nil, 0, err
		}
		return nil, new_data.size, nil
	}
	cache := krReadCache{reader: new_data, size: new_data.size, start: -1, data: make([]byte, 256<<10)}
	compare_old := make([]byte, 64<<10)
	compare_new := make([]byte, 64<<10)
	var power uint64 = 1
	for i := 1; i < krBlockSize; i++ {
		power *= 257
	}
	var covers []krCreateCover
	var pos, last_end, literal_size int64
	var h uint64
	fresh := true
	for pos+krBlockSize <= new_data.size {
		n := krBlockSize + 1
		if pos+int64(n) > new_data.size {
			n = krBlockSize
		}
		window, err := cache.view(pos, n)
		if err != nil {
			return nil, 0, err
		}
		if fresh {
			h = krHash(window[:krBlockSize])
			fresh = false
		}
		candidates := index[h]
		best_position, best_length := int64(0), int64(0)
		for _, candidate := range candidates.positions[:candidates.count] {
			if _, err := old.ReadAt(compare_old[:krBlockSize], candidate); err != nil {
				return nil, 0, err
			}
			if !bytes.Equal(compare_old[:krBlockSize], window[:krBlockSize]) {
				continue
			}
			length := int64(krBlockSize)
			for {
				take := min(int64(len(compare_old)), old.size-candidate-length, new_data.size-pos-length)
				if take <= 0 {
					break
				}
				if _, err := old.ReadAt(compare_old[:int(take)], candidate+length); err != nil {
					return nil, 0, err
				}
				if _, err := new_data.ReadAt(compare_new[:int(take)], pos+length); err != nil {
					return nil, 0, err
				}
				same := 0
				for same < int(take) && compare_old[same] == compare_new[same] {
					same++
				}
				length += int64(same)
				if int64(same) != take {
					break
				}
			}
			if length > best_length {
				best_position, best_length = candidate, length
			}
		}
		if best_length > 0 {
			gap := pos - last_end
			if err := krCopyN(io.NewSectionReader(new_data, last_end, gap), literal, gap, old_buffer); err != nil {
				return nil, 0, err
			}
			literal_size += gap
			covers = append(covers, krCreateCover{best_position, gap, best_length})
			pos += best_length
			last_end = pos
			fresh = true
		} else {
			if len(window) > krBlockSize {
				h = (h-uint64(window[0])*power)*257 + uint64(window[krBlockSize])
			}
			pos++
		}
	}
	tail := new_data.size - last_end
	if err := krCopyN(io.NewSectionReader(new_data, last_end, tail), literal, tail, old_buffer); err != nil {
		return nil, 0, err
	}
	literal_size += tail
	return covers, literal_size, nil
}
