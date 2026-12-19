package hdiffgo

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"unicode/utf8"

	packed "github.com/aesterial/hdiff-go/binary"
	vcdiffgo "github.com/aesterial/vcdiff-go"
)

type Header struct{}

type SingleChunkInfo struct {
	Uncompressed int64
	Compressed   int64
	DataPosition int64
}

type ChunkInfo struct {
	TypesEndPos             int64
	CoverCount              int64
	CompressSizeBeginPos    int64
	CoverBufSize            int64
	CompressCoverBufSize    int64
	RleCtrlBufSize          int64
	CompressRleCtrlBufSize  int64
	RleCodeBufSize          int64
	CompressRleCodeBufSize  int64
	NewDataDiffSize         int64
	CompressNewDataDiffSize int64
	HeadEndPos              int64
	CoverEndPos             int64
}

type WindowDiffInfo struct {
	CompressType         string
	ChecksumType         string
	NewDataSize          uint64
	OldDataSize          uint64
	CoverCount           uint64
	WindowCount          uint64
	WindowMetaCount      uint64
	MaxStepMemSize       uint64
	MaxSubCoverCount     uint64
	MaxWindowOldSize     uint64
	ChecksumByteSize     uint64
	ExtraDataSize        uint64
	UncompressedSize     uint64
	CompressedSize       uint64
	OtherInfoPosition    uint64
	OtherInfoEndPosition uint64
	WindowDataPosition   uint64
	Head                 []byte
}

type DataReferenceInfo struct {
	InputDirCount           int64
	InputRefFileCount       int64
	InputRefFileSize        int64
	InputSumSize            int64
	OutputDirCount          int64
	OutputRefFileCount      int64
	OutputRefFileSize       int64
	OutputSumSize           int64
	SameFilePairCount       int64
	SameFileSize            int64
	NewExecuteCount         int64
	PrivateReservedDataSize int64
	PrivateExternDataSize   int64
	PrivateExternDataOffset int64
	ExternDataOffset        int64
	ExternDataSize          int64
	CompressSizeBeginPos    int64
	ChecksumByteSize        int64
	ChecksumOffset          int64
	Checksums               []byte
	HeadDataSize            int64
	HeadDataOffset          int64
	HeadDataCompressedSize  int64
	HdiffDataOffset         int64
	HdiffDataSize           int64
	Compression             CompressionMode
}

type BSDiffInfo struct {
	ControlSize int64
	DiffSize    int64
	ExtraSize   int64
}

type VCDiffInfo struct {
	Version     byte
	Secondary   byte
	WindowCount int64
	PatchSize   int64
	UsesTarget  bool
}

type HeaderInfo struct {
	Compression        CompressionMode
	Checksum           CheckMode
	IsInput            bool
	IsOutput           bool
	IsSingleCompressed bool
	PatchLocation      string
	HeaderMagic        string
	StepSize           int64
	IsCompressed       bool
	OldSize            int64
	NewSize            int64
	CompressedCount    int64
	SingleChunkInfo    SingleChunkInfo
	ChunkInfo          ChunkInfo
	Window             *WindowDiffInfo
	Offset             int64
	Reference          *DataReferenceInfo
	BSDiff             *BSDiffInfo
	VCDiff             *VCDiffInfo
}

const HEAD = "HDIFF"

func headerError(message string) error {
	return fmt.Errorf("hdiff header: %s: %w", message, ErrInvalidArgument)
}

type headerReader struct {
	*bufio.Reader
	source io.ReadSeeker
}

func (r *headerReader) Seek(offset int64, origin int) (int64, error) {
	if origin == io.SeekCurrent {
		if offset == 0 {
			pos, err := r.source.Seek(0, io.SeekCurrent)
			return pos - int64(r.Buffered()), err
		}
		if offset < math.MinInt64+int64(r.Buffered()) {
			return 0, ErrIntOverflow
		}
		offset -= int64(r.Buffered())
	}
	pos, err := r.source.Seek(offset, origin)
	if err == nil {
		r.Reset(r.source)
	}
	return pos, err
}

func readHeaderLine(reader io.Reader) (string, error) {
	var head [512]byte
	for i := range head {
		b, err := packed.ReadByte(reader)
		if err != nil {
			return "", err
		}
		if b == 0 {
			if !utf8.Valid(head[:i]) {
				return "", headerError("invalid UTF-8 in type string")
			}
			return string(head[:i]), nil
		}
		head[i] = b
	}
	return "", headerError("type string is too long")
}

func ParseHeaderInfo(reader io.ReadSeeker, diff_path string) (*HeaderInfo, error) {
	if reader == nil {
		return nil, ErrInvalidArgument
	}
	buffered := &headerReader{Reader: bufio.NewReaderSize(reader, 4096), source: reader}
	reader = buffered
	defer func() {
		if pos, err := buffered.Seek(0, io.SeekCurrent); err == nil {
			_, _ = buffered.source.Seek(pos, io.SeekStart)
		}
	}()
	length, err := reader.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, err
	}
	info := &HeaderInfo{PatchLocation: diff_path}
	if _, err = reader.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	var magic [8]byte
	n, err := io.ReadFull(reader, magic[:])
	if n >= 3 && magic[0] == 0xd6 && magic[1] == 0xc3 && magic[2] == 0xc4 {
		meta, err := vcdiffgo.Inspect(reader, length)
		if errors.Is(err, vcdiffgo.ErrUnsupported) {
			return nil, fmt.Errorf("%w: %w", err, ErrUnsupported)
		}
		if errors.Is(err, vcdiffgo.ErrInvalidData) {
			return nil, fmt.Errorf("%w: %w", err, ErrInvalidArgument)
		}
		if err != nil {
			return nil, err
		}
		info.HeaderMagic = "VCDIFF"
		info.Offset = meta.HeaderSize
		info.OldSize = -1
		info.NewSize = meta.NewSize
		info.IsCompressed = meta.Secondary != 0
		if meta.Checksum {
			info.Checksum = CheckAdler32
		}
		info.VCDiff = &VCDiffInfo{
			Version:     meta.Version,
			Secondary:   meta.Secondary,
			WindowCount: meta.WindowCount,
			PatchSize:   length,
			UsesTarget:  meta.UsesTarget,
		}
		if _, err := reader.Seek(info.Offset, io.SeekStart); err != nil {
			return nil, err
		}
		return info, nil
	}
	if err != nil {
		return nil, err
	}
	if string(magic[:]) == "BSDIFF40" || string(magic[:]) == "ENDSLEY/" {
		return parseBSDiff(reader, info, string(magic[:]), length)
	}
	if string(magic[:]) != "HDIFFW26" {
		if _, err = reader.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		line, err := readHeaderLine(reader)
		if err != nil {
			return nil, err
		}
		parts := strings.Split(line, "&")
		if len(parts) == 3 && parts[0] == "HDIFF19" {
			info.Compression = ParseCompression(parts[1])
			info.Checksum = ParseMode(parts[2])
			ref, err := readReferenceInfo(reader, info, length)
			if err != nil {
				return nil, err
			}
			info.Reference = ref
			info.Offset = ref.HdiffDataOffset
		}
	}
	if err = parsePayload(reader, info, length); err != nil {
		return nil, err
	}
	return info, nil
}

func parseBSDiff(reader io.ReadSeeker, info *HeaderInfo, magic string, length int64) (*HeaderInfo, error) {
	info.OldSize = -1
	info.BSDiff = &BSDiffInfo{}
	if magic == "BSDIFF40" {
		var data [24]byte
		if _, err := io.ReadFull(reader, data[:]); err != nil {
			return nil, err
		}
		control := int64(binary.LittleEndian.Uint64(data[:8]))
		delta := int64(binary.LittleEndian.Uint64(data[8:16]))
		info.NewSize = int64(binary.LittleEndian.Uint64(data[16:]))
		if control < 0 || delta < 0 || info.NewSize < 0 {
			return nil, headerError("negative BSDIFF40 size")
		}
		if control > length-32 || delta > length-32-control {
			return nil, io.ErrUnexpectedEOF
		}
		info.HeaderMagic = magic
		info.Offset = 32
		info.BSDiff.ControlSize = control
		info.BSDiff.DiffSize = delta
		info.BSDiff.ExtraSize = length - 32 - control - delta
		info.Compression = Bz2
		info.IsCompressed = true
		info.CompressedCount = 3
		return info, nil
	}
	var data [16]byte
	if _, err := io.ReadFull(reader, data[:]); err != nil {
		return nil, err
	}
	if string(data[:8]) != "BSDIFF43" {
		return nil, headerError("unknown Endsley signature")
	}
	info.HeaderMagic = "ENDSLEY/BSDIFF43"
	info.Offset = 24
	info.NewSize = int64(binary.LittleEndian.Uint64(data[8:]))
	if info.NewSize < 0 {
		return nil, headerError("negative ENDSLEY/BSDIFF43 size")
	}
	info.BSDiff.DiffSize = length - info.Offset
	if info.BSDiff.DiffSize >= 4 {
		var prefix [4]byte
		if _, err := io.ReadFull(reader, prefix[:]); err != nil {
			return nil, err
		}
		if string(prefix[:3]) == "BZh" && prefix[3] >= '1' && prefix[3] <= '9' {
			info.Compression = Bz2
			info.IsCompressed = true
			info.IsSingleCompressed = true
			info.CompressedCount = 1
		}
		if _, err := reader.Seek(info.Offset, io.SeekStart); err != nil {
			return nil, err
		}
	}
	return info, nil
}

func readReferenceInfo(reader io.ReadSeeker, info *HeaderInfo, length int64) (*DataReferenceInfo, error) {
	ref := &DataReferenceInfo{Compression: info.Compression}
	var err error
	if info.IsInput, err = packed.ReadBoolean(reader); err != nil {
		return nil, err
	}
	if info.IsOutput, err = packed.ReadBoolean(reader); err != nil {
		return nil, err
	}
	fields := []*int64{
		&ref.InputDirCount,
		&ref.InputSumSize,
		&ref.OutputDirCount,
		&ref.OutputSumSize,
		&ref.InputRefFileCount,
		&ref.InputRefFileSize,
		&ref.OutputRefFileCount,
		&ref.OutputRefFileSize,
		&ref.SameFilePairCount,
		&ref.SameFileSize,
		&ref.NewExecuteCount,
		&ref.PrivateReservedDataSize,
		&ref.PrivateExternDataSize,
		&ref.ExternDataSize,
	}
	for _, field := range fields {
		if *field, err = packed.ReadLong7Bit(reader); err != nil {
			return nil, err
		}
	}
	if ref.CompressSizeBeginPos, err = reader.Seek(0, io.SeekCurrent); err != nil {
		return nil, err
	}
	size_fields := []*int64{
		&ref.HeadDataSize,
		&ref.HeadDataCompressedSize,
		&ref.ChecksumByteSize,
	}
	for _, field := range size_fields {
		if *field, err = packed.ReadLong7Bit(reader); err != nil {
			return nil, err
		}
	}
	if ref.ChecksumByteSize > 1024 {
		return nil, headerError("directory checksum block exceeds 4096 bytes")
	}
	if ref.ChecksumOffset, err = reader.Seek(0, io.SeekCurrent); err != nil {
		return nil, err
	}
	ref.Checksums = make([]byte, int(ref.ChecksumByteSize)*4)
	if _, err = io.ReadFull(reader, ref.Checksums); err != nil {
		return nil, err
	}
	if ref.HeadDataOffset, err = reader.Seek(0, io.SeekCurrent); err != nil {
		return nil, err
	}
	pos := ref.HeadDataOffset
	sections := []struct {
		size int64
		end  *int64
	}{
		{cmp.Or(ref.HeadDataCompressedSize, ref.HeadDataSize), &ref.PrivateExternDataOffset},
		{ref.PrivateExternDataSize, &ref.ExternDataOffset},
		{ref.ExternDataSize, &ref.HdiffDataOffset},
	}
	for _, section := range sections {
		if section.size > length-pos {
			return nil, io.ErrUnexpectedEOF
		}
		pos += section.size
		*section.end = pos
	}
	ref.HdiffDataSize = length - pos
	info.IsCompressed = ref.HeadDataCompressedSize > 0
	return ref, nil
}

func parsePayload(reader io.ReadSeeker, info *HeaderInfo, length int64) error {
	window, err := ParseWindow(reader, uint64(info.Offset))
	if err != nil {
		return err
	}
	if window != nil {
		info.Window = window
		info.HeaderMagic = "HDIFFW26"
		if window.CompressType != "" || info.Reference == nil {
			info.Compression = ParseCompression(window.CompressType)
		}
		if info.Reference == nil {
			info.Checksum = ParseMode(window.ChecksumType)
		}
		info.OldSize, info.NewSize = int64(window.OldDataSize), int64(window.NewDataSize)
		info.ChunkInfo.CoverCount = int64(window.CoverCount)
		info.StepSize = int64(window.MaxStepMemSize)
		if window.CompressedSize > 0 {
			info.CompressedCount = 1
		}
		start := info.Offset + int64(window.WindowDataPosition)
		disk_size := int64(cmp.Or(window.CompressedSize, window.UncompressedSize))
		if int64(window.WindowDataPosition) > length-info.Offset || disk_size > length-start {
			return io.ErrUnexpectedEOF
		}
		return nil
	}
	if _, err = reader.Seek(info.Offset, io.SeekStart); err != nil {
		return err
	}
	line, err := readHeaderLine(reader)
	if err != nil {
		return err
	}
	parts := strings.Split(line, "&")
	if len(parts) != 2 || (parts[0] != "HDIFF13" && parts[0] != "HDIFFSF20") {
		return headerError("unsupported or incomplete payload type " + line)
	}
	info.HeaderMagic = parts[0]
	if parts[1] != "" || info.Reference == nil {
		info.Compression = ParseCompression(parts[1])
	}
	info.IsSingleCompressed = parts[0] == "HDIFFSF20"
	chunk := &info.ChunkInfo
	if chunk.TypesEndPos, err = reader.Seek(0, io.SeekCurrent); err != nil {
		return err
	}
	fields := []*int64{
		&info.NewSize,
		&info.OldSize,
		&chunk.CoverCount,
	}
	for _, field := range fields {
		if *field, err = packed.ReadLong7Bit(reader); err != nil {
			return err
		}
	}
	if info.IsSingleCompressed {
		step_fields := []*int64{
			&info.StepSize,
			&info.SingleChunkInfo.Uncompressed,
			&info.SingleChunkInfo.Compressed,
		}
		for _, field := range step_fields {
			if *field, err = packed.ReadLong7Bit(reader); err != nil {
				return err
			}
		}
		if info.SingleChunkInfo.DataPosition, err = reader.Seek(0, io.SeekCurrent); err != nil {
			return err
		}
		if info.SingleChunkInfo.Compressed > 0 {
			info.CompressedCount = 1
		}
		if cmp.Or(info.SingleChunkInfo.Compressed, info.SingleChunkInfo.Uncompressed) > length-info.SingleChunkInfo.DataPosition {
			return io.ErrUnexpectedEOF
		}
		return nil
	}
	if chunk.CompressSizeBeginPos, err = reader.Seek(0, io.SeekCurrent); err != nil {
		return err
	}
	clip_fields := []*int64{
		&chunk.CoverBufSize,
		&chunk.CompressCoverBufSize,
		&chunk.RleCtrlBufSize,
		&chunk.CompressRleCtrlBufSize,
		&chunk.RleCodeBufSize,
		&chunk.CompressRleCodeBufSize,
		&chunk.NewDataDiffSize,
		&chunk.CompressNewDataDiffSize,
	}
	for _, field := range clip_fields {
		if *field, err = packed.ReadLong7Bit(reader); err != nil {
			return err
		}
	}
	if chunk.HeadEndPos, err = reader.Seek(0, io.SeekCurrent); err != nil {
		return err
	}
	pos := chunk.HeadEndPos
	clips := [][2]int64{
		{chunk.CoverBufSize, chunk.CompressCoverBufSize},
		{chunk.RleCtrlBufSize, chunk.CompressRleCtrlBufSize},
		{chunk.RleCodeBufSize, chunk.CompressRleCodeBufSize},
		{chunk.NewDataDiffSize, chunk.CompressNewDataDiffSize},
	}
	for i, clip := range clips {
		size := cmp.Or(clip[1], clip[0])
		if size > length-pos {
			return io.ErrUnexpectedEOF
		}
		pos += size
		if i == 0 {
			chunk.CoverEndPos = pos
		}
		if clip[1] > 0 {
			info.CompressedCount++
		}
	}
	return nil
}

func ParseWindow(reader io.ReadSeeker, pos uint64) (*WindowDiffInfo, error) {
	if reader == nil || pos > math.MaxInt64 {
		return nil, ErrInvalidArgument
	}
	if _, err := reader.Seek(int64(pos), io.SeekStart); err != nil {
		return nil, err
	}
	var prefix [10]byte
	n, err := io.ReadFull(reader, prefix[:])
	if n < 8 || string(prefix[:8]) != "HDIFFW26" {
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			return nil, err
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	remaining := int(binary.LittleEndian.Uint16(prefix[8:]))
	if remaining+len(prefix) > 4096 {
		return nil, headerError("window header exceeds 4096 bytes")
	}
	head := make([]byte, len(prefix)+remaining)
	copy(head, prefix[:])
	if _, err = io.ReadFull(reader, head[len(prefix):]); err != nil {
		return nil, err
	}
	info := &WindowDiffInfo{Head: head, WindowDataPosition: uint64(len(head))}
	p := head[len(prefix):]
	read_type := func(delimiter byte) (string, error) {
		end := bytes.IndexByte(p, delimiter)
		if end < 0 || !utf8.Valid(p[:end]) {
			return "", headerError("invalid window type string")
		}
		s := string(p[:end])
		p = p[end+1:]
		return s, nil
	}
	if info.CompressType, err = read_type('&'); err != nil {
		return nil, err
	}
	if info.ChecksumType, err = read_type(0); err != nil {
		return nil, err
	}
	offset := 0
	fields := []*uint64{
		&info.CompressedSize,
		&info.UncompressedSize,
		&info.NewDataSize,
		&info.OldDataSize,
		&info.CoverCount,
		&info.WindowCount,
		&info.WindowMetaCount,
		&info.MaxStepMemSize,
		&info.MaxSubCoverCount,
		&info.MaxWindowOldSize,
		&info.ChecksumByteSize,
		&info.ExtraDataSize,
	}
	for _, field := range fields {
		n, _, err := packed.ReadTaggedSlice(p, &offset, 0)
		if err != nil {
			return nil, err
		}
		*field = uint64(n)
	}
	info.OtherInfoPosition = uint64(len(head) - len(p) + offset)
	if info.ChecksumByteSize > (info.WindowDataPosition-info.OtherInfoPosition)/3 {
		return nil, headerError("window checksum block exceeds header")
	}
	info.OtherInfoEndPosition = info.WindowDataPosition - info.ChecksumByteSize*3
	if info.WindowMetaCount < 2 || info.WindowMetaCount > 64 || info.WindowMetaCount&(info.WindowMetaCount-1) != 0 {
		return nil, headerError("invalid window metadata count")
	}
	if (info.ChecksumType != "") != (info.ChecksumByteSize != 0) {
		return nil, headerError("window checksum type and size disagree")
	}
	if info.MaxWindowOldSize > info.OldDataSize || (info.MaxWindowOldSize > 0 && info.WindowCount == 0) {
		return nil, headerError("invalid old window size")
	}
	if info.CompressedSize > info.UncompressedSize || info.ExtraDataSize > info.UncompressedSize {
		return nil, headerError("invalid window stream size")
	}
	const step_limit = 4 << 20
	if info.MaxStepMemSize > info.NewDataSize+step_limit || info.MaxStepMemSize > info.UncompressedSize+step_limit {
		return nil, headerError("implausible window step size")
	}
	return info, nil
}
