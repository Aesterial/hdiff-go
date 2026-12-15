package patch

import (
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"sort"
	"strings"

	hdiffgo "github.com/aesterial/hdiff-go"
	"github.com/aesterial/hdiff-go/binary"
)

type directoryTree struct {
	source directoryInput
	paths  []string
	files  []directoryEntry
}

func memoryTree(d Directory) (*directoryTree, error) {
	if err := validateDirectory(d); err != nil {
		return nil, err
	}
	files := make([]directoryEntry, 0, len(d))
	dirs := map[string]bool{}
	for name, data := range d {
		if name == "" {
			continue
		}
		if strings.HasSuffix(name, "/") {
			dirs[strings.TrimSuffix(name, "/")] = true
		} else {
			files = append(files, directoryEntry{name, int64(len(data))})
		}
		for parent := path.Dir(strings.TrimSuffix(name, "/")); parent != "."; parent = path.Dir(parent) {
			dirs[parent] = true
		}
	}
	return makeDirectoryTree(memoryDirectory{d}, dirs, files), nil
}

func diskTree(root *os.Root) (*directoryTree, error) {
	dirs := map[string]bool{}
	var files []directoryEntry
	err := fs.WalkDir(root.FS(), ".", func(name string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name == "." {
			return nil
		}
		if err := validateDirectoryPath(name); err != nil {
			return err
		}
		if e.IsDir() {
			dirs[name] = true
			return nil
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unsupported directory entry %q", name)
		}
		files = append(files, directoryEntry{name, info.Size()})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return makeDirectoryTree(diskDirectory{root}, dirs, files), nil
}

func makeDirectoryTree(source directoryInput, dirs map[string]bool, files []directoryEntry) *directoryTree {
	directory_names := make([]string, 0, len(dirs))
	for name := range dirs {
		directory_names = append(directory_names, name+"/")
	}
	sort.Strings(directory_names)
	sort.Slice(files, func(i int, j int) bool {
		return files[i].path < files[j].path
	})
	paths := make([]string, 1, 1+len(directory_names)+len(files))
	paths = append(paths, directory_names...)
	for _, e := range files {
		paths = append(paths, e.path)
	}
	return &directoryTree{source, paths, files}
}

func directoryPathSize(paths []string) uint64 {
	var n uint64
	for _, p := range paths {
		n += uint64(len(p) + 1)
	}
	return n
}

func CreateDirectory(old Directory, new_dir Directory, options ...CreateOptions) ([]byte, error) {
	settings, err := createOptions(options, true)
	if err != nil {
		return nil, err
	}
	if settings.Format == KrDiff {
		return CreateKrDirectory(old, new_dir)
	}
	old_tree, err := memoryTree(old)
	if err != nil {
		return nil, err
	}
	new_tree, err := memoryTree(new_dir)
	if err != nil {
		return nil, err
	}
	return createDirectoryPatch(old_tree, new_tree, settings)
}

func CreateDirectoryFiles(old_path string, new_path string, diff_path string, options ...CreateOptions) error {
	settings, err := createOptions(options, true)
	if err != nil {
		return err
	}
	if settings.Format == KrDiff {
		return CreateKrDirectoryFiles(old_path, new_path, diff_path)
	}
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
	diff, err := createDirectoryPatch(old_tree, new_tree, settings)
	if err != nil {
		return err
	}
	return writePatchFile(old_path, new_path, diff_path, func(out io.Writer) error {
		return writeFull(out, diff)
	})
}

func (tree *directoryTree) digest(entry directoryEntry, buffer []byte) ([32]byte, error) {
	if memory, ok := tree.source.(memoryDirectory); ok {
		return sha256.Sum256(memory.data[entry.path]), nil
	}
	file, err := tree.source.open(entry.path)
	if err != nil {
		return [32]byte{}, err
	}
	defer file.Close()
	hash := sha256.New()
	n, err := io.CopyBuffer(hash, io.NewSectionReader(file, 0, entry.size), buffer)
	if err != nil {
		return [32]byte{}, err
	}
	if n != entry.size {
		return [32]byte{}, io.ErrUnexpectedEOF
	}
	return [32]byte(hash.Sum(nil)), nil
}

func (tree *directoryTree) references(indices []int64) ([]byte, error) {
	entries := make([]directoryEntry, len(indices))
	start := len(tree.paths) - len(tree.files)
	for i, index := range indices {
		entries[i] = tree.files[int(index)-start]
	}
	reader, err := newDirectoryReader(tree.source, entries)
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	if reader.size > math.MaxInt {
		return nil, hdiffgo.ErrIntOverflow
	}
	data := make([]byte, int(reader.size))
	if err = readAtFull(reader, data, 0); err != nil {
		return nil, err
	}
	return data, nil
}

func createDirectoryPatch(old_tree *directoryTree, new_tree *directoryTree, options CreateOptions) ([]byte, error) {
	check_size := options.Checksum.Byte()
	buffer := make([]byte, ioBufferSize)
	old_start := len(old_tree.paths) - len(old_tree.files)
	new_start := len(new_tree.paths) - len(new_tree.files)
	sizes := make(map[int64]bool)
	for _, entry := range new_tree.files {
		sizes[entry.size] = true
	}
	digests := make(map[[32]byte]int)
	for i, entry := range old_tree.files {
		if entry.size == 0 || !sizes[entry.size] {
			continue
		}
		digest, err := old_tree.digest(entry, buffer)
		if err != nil {
			return nil, err
		}
		digests[digest] = i
	}
	var data directoryData
	used := make([]bool, len(old_tree.files))
	var same_files []directoryEntry
	for i, entry := range new_tree.files {
		index := int64(new_start + i)
		if disk, ok := new_tree.source.(diskDirectory); ok {
			info, err := disk.root.Stat(entry.path)
			if err != nil {
				return nil, err
			}
			if info.Mode().Perm()&0111 != 0 {
				data.executable = append(data.executable, index)
			}
		}
		if entry.size == 0 {
			continue
		}
		if len(digests) > 0 {
			digest, err := new_tree.digest(entry, buffer)
			if err != nil {
				return nil, err
			}
			if old_index, ok := digests[digest]; ok {
				used[old_index] = true
				data.same = append(data.same, binary.PairIndex{New: index, Old: int64(old_start + old_index)})
				same_files = append(same_files, old_tree.files[old_index])
				continue
			}
		}
		data.newRefs = append(data.newRefs, index)
		data.newSizes = append(data.newSizes, entry.size)
	}
	if len(data.newRefs) != 0 {
		for i, entry := range old_tree.files {
			if !used[i] && entry.size != 0 {
				data.oldRefs = append(data.oldRefs, int64(old_start+i))
			}
		}
	}
	old, err := old_tree.references(data.oldRefs)
	if err != nil {
		return nil, err
	}
	new_data, err := new_tree.references(data.newRefs)
	if err != nil {
		return nil, err
	}
	same, err := newDirectoryReader(old_tree.source, same_files)
	if err != nil {
		return nil, err
	}
	defer same.Close()
	payload, err := createHDiff(old, new_data, options)
	if err != nil {
		return nil, err
	}
	var head []byte
	for _, tree := range []*directoryTree{old_tree, new_tree} {
		for _, name := range tree.paths {
			head = append(head, name...)
			head = append(head, 0)
		}
	}
	for _, indices := range [][]int64{data.oldRefs, data.newRefs} {
		var start int64
		for _, index := range indices {
			head = appendPackedUint(head, uint64(index-start))
			start = index + 1
		}
	}
	for _, size := range data.newSizes {
		head = appendPackedUint(head, uint64(size))
	}
	var next_old, next_new int64
	for _, pair := range data.same {
		head = appendPackedUint(head, uint64(pair.New-next_new))
		head = appendPackedSigned(head, pair.Old-next_old)
		next_new, next_old = pair.New+1, pair.Old+1
	}
	next_new = 0
	for _, index := range data.executable {
		head = appendPackedUint(head, uint64(index-next_new))
		next_new = index + 1
	}
	stored, err := compressSection(head, options.Compression)
	if err != nil {
		return nil, err
	}
	var compressed_size uint64
	if len(stored) < len(head) {
		compressed_size = uint64(len(stored))
	}
	out := []byte("HDIFF19&" + options.Compression.String() + "&" + options.Checksum.String() + "\x00\x01\x01")
	for _, value := range []uint64{
		uint64(len(old_tree.paths)), directoryPathSize(old_tree.paths),
		uint64(len(new_tree.paths)), directoryPathSize(new_tree.paths),
		uint64(len(data.oldRefs)), uint64(len(old)),
		uint64(len(data.newRefs)), uint64(len(new_data)),
		uint64(len(data.same)), uint64(same.size),
		uint64(len(data.executable)), 0, 0, 0,
		uint64(len(head)), compressed_size, uint64(*check_size),
	} {
		out = appendPackedUint(out, value)
	}
	if *check_size > 0 {
		for _, content := range [][]byte{old, new_data} {
			state := options.Checksum.New()
			state.Append(content)
			out = append(out, state.Finish()...)
		}
		state := options.Checksum.New()
		n, err := io.CopyBuffer(directoryChecksumWriter{io.Discard, state}, io.NewSectionReader(same, 0, same.size), buffer)
		if err != nil {
			return nil, err
		}
		if n != same.size {
			return nil, io.ErrUnexpectedEOF
		}
		out = append(out, state.Finish()...)
		state = options.Checksum.New()
		state.Append(out)
		state.Append(stored)
		state.Append(payload)
		out = append(out, state.Finish()...)
	}
	out = append(out, stored...)
	return append(out, payload...), nil
}
