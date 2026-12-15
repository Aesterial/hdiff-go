package patch

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"math"
	"os"

	hdiffgo "github.com/aesterial/hdiff-go"
	"github.com/aesterial/hdiff-go/binary"
	"github.com/aesterial/hdiff-go/routines"
)

type WindowDiffInfo = hdiffgo.WindowDiffInfo

var W26_MAGIC = []byte("HDIFFW26")

const HEAD_MAX_SIZE uint = 4096

func Parse(reader io.ReadSeeker, position uint64) (*WindowDiffInfo, error) {
	return hdiffgo.ParseWindow(reader, position)
}

func WindowOverlap(previous_position uint64, previous_end uint64, current_position uint64, current_end uint64) [3]uint64 {
	if previous_end < previous_position || current_end < current_position {
		return [3]uint64{}
	}
	start := max(previous_position, current_position)
	end := min(previous_end, current_end)
	if start >= end {
		return [3]uint64{}
	}
	return [3]uint64{end - start, start - previous_position, start - current_position}
}

type PatchW struct {
	Info    WindowDiffInfo
	Mode    hdiffgo.CheckMode
	Options routines.Options
}

func NewPatchW(info WindowDiffInfo) *PatchW {
	return &PatchW{Info: info, Mode: hdiffgo.ParseMode(info.ChecksumType), Options: *routines.DefaultOptions()}
}

func (p *PatchW) WithOptions(options routines.Options) *PatchW {
	p.Options = options
	return p
}

func (p *PatchW) Patch(diff *os.File, position uint64, old io.ReadSeeker, old_size uint64, out io.Writer, compression_override *hdiffgo.CompressionMode, old_path *string) error {
	if position > math.MaxInt64 || old_size != p.Info.OldDataSize || old_size > math.MaxInt64 || p.Info.NewDataSize > math.MaxInt64 {
		return hdiffgo.ErrInvalidArgument
	}
	var source io.ReaderAt
	if reader, ok := old.(io.ReaderAt); ok {
		source = reader
	} else {
		source = &seekerReaderAt{reader: old}
	}
	compression := hdiffgo.ParseCompression(p.Info.CompressType)
	if p.Info.CompressType == "" && compression_override != nil {
		compression = *compression_override
	}
	info := &hdiffgo.HeaderInfo{
		HeaderMagic: "HDIFFW26",
		Offset:      int64(position),
		OldSize:     int64(old_size),
		NewSize:     int64(p.Info.NewDataSize),
		Window:      &p.Info,
		Compression: compression,
	}
	return ApplyPayload(diff, info, source, out, p.Options)
}

type seekerReaderAt struct {
	reader io.ReadSeeker
}

func (s *seekerReaderAt) ReadAt(buffer []byte, position int64) (int, error) {
	if _, err := s.reader.Seek(position, io.SeekStart); err != nil {
		return 0, err
	}
	return io.ReadFull(s.reader, buffer)
}

type windowInfo struct {
	OldPosition uint64
	Len         uint64
}

func applyW26(diff io.ReaderAt, header *hdiffgo.HeaderInfo, old io.ReaderAt, out io.Writer, options routines.Options) (err error) {
	info := header.Window
	if info == nil || header.Offset < 0 {
		return hdiffgo.ErrInvalidArgument
	}
	if info.NewDataSize != uint64(header.NewSize) || info.OldDataSize != uint64(header.OldSize) {
		return hdiffgo.ErrInvalidArgument
	}
	if info.WindowMetaCount < 2 || info.WindowMetaCount > 64 || info.WindowMetaCount&(info.WindowMetaCount-1) != 0 {
		return hdiffgo.ErrInvalidArgument
	}
	if info.MaxWindowOldSize > info.OldDataSize || info.ExtraDataSize > info.UncompressedSize || info.UncompressedSize > math.MaxInt64 {
		return hdiffgo.ErrInvalidArgument
	}
	if info.CompressedSize > info.UncompressedSize || info.WindowDataPosition > uint64(math.MaxInt64-header.Offset) {
		return hdiffgo.ErrInvalidArgument
	}
	if info.MaxStepMemSize > info.NewDataSize+uint64(4<<20) || info.MaxStepMemSize > info.UncompressedSize+uint64(4<<20) {
		return hdiffgo.ErrInvalidArgument
	}
	position := header.Offset + int64(info.WindowDataPosition)
	disk_size := cmp.Or(info.CompressedSize, info.UncompressedSize)
	if disk_size > uint64(math.MaxInt64-position) {
		return hdiffgo.ErrIntOverflow
	}
	var new_check hdiffgo.Checksum
	var stored_new []byte
	if info.ChecksumByteSize != 0 {
		mode := hdiffgo.ParseMode(info.ChecksumType)
		size := mode.Byte()
		if size == nil || uint64(*size) != info.ChecksumByteSize {
			return fmt.Errorf("unsupported window checksum %q: %w", info.ChecksumType, hdiffgo.ErrInvalidArgument)
		}
		if info.WindowDataPosition > uint64(len(info.Head)) || info.ChecksumByteSize > info.WindowDataPosition/3 {
			return hdiffgo.ErrInvalidArgument
		}
		end := info.WindowDataPosition
		start := end - info.ChecksumByteSize*3
		stored_new = info.Head[start+info.ChecksumByteSize : start+2*info.ChecksumByteSize]
		new_check = mode.New()
		if new_check == nil {
			return fmt.Errorf("unsupported window checksum %q: %w", info.ChecksumType, hdiffgo.ErrInvalidArgument)
		}
		out = &outputWriter{inner: out, remaining: info.NewDataSize, checksum: new_check}
	} else if info.ChecksumType != "" {
		return hdiffgo.ErrInvalidArgument
	}
	reader, err := openPayloadReader(diff, header.Compression, position, int64(info.UncompressedSize), int64(info.CompressedSize), options, nil)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, reader.Close())
	}()
	io_buffer := make([]byte, outputBufferSize(max(header.NewSize, int64(info.ExtraDataSize))))
	if err = copyFromDiff(reader, io.Discard, info.ExtraDataSize, io_buffer); err != nil {
		return err
	}
	var windows [64]windowInfo
	var old_buffer, step_buffer []byte
	var meta_end, last_meta_old, last_old, last_end, written uint64
	cache_limit := max(uint64(ioBufferSize), uint64(options.Budget)/2)
	meta_count := info.WindowMetaCount
	for wi := uint64(0); wi < info.WindowCount; wi++ {
		if wi&((meta_count>>1)-1) == 0 && meta_end < info.WindowCount {
			batch := meta_count >> 1
			if wi == 0 {
				batch = meta_count
			}
			batch = min(batch, info.WindowCount-meta_end)
			index := meta_end & (meta_count - 1)
			for k := uint64(0); k < batch; k++ {
				length, read_err := ReadPackedUint(reader)
				if read_err != nil {
					return read_err
				}
				delta, sign, read_err := binary.ReadTagged(reader, 1)
				if read_err != nil {
					return read_err
				}
				last_meta_old, read_err = signedPosition(last_meta_old, uint64(delta), sign != 0)
				if read_err != nil {
					return read_err
				}
				if length > info.MaxWindowOldSize || last_meta_old > info.OldDataSize || length > info.OldDataSize-last_meta_old {
					return fmt.Errorf("window exceeds old data: %w", hdiffgo.ErrOutOfBounds)
				}
				windows[index+k] = windowInfo{OldPosition: last_meta_old, Len: length}
				last_meta_old += length
			}
			meta_end += batch
		}
		sub_covers, read_err := ReadPackedUint(reader)
		if read_err != nil {
			return read_err
		}
		if sub_covers > info.MaxSubCoverCount {
			return fmt.Errorf("too many window covers: %w", hdiffgo.ErrInvalidArgument)
		}
		window := windows[wi&(meta_count-1)]
		var source OldSource
		if window.Len <= cache_limit && window.Len <= uint64(math.MaxInt) {
			if window.Len > uint64(len(old_buffer)) {
				old_buffer = append(old_buffer, make([]byte, int(window.Len)-len(old_buffer))...)
			}
			overlap := WindowOverlap(last_old, last_end, window.OldPosition, window.OldPosition+window.Len)
			reuse, from, to := overlap[0], overlap[1], overlap[2]
			if reuse > 0 {
				copy(old_buffer[to:to+reuse], old_buffer[from:from+reuse])
			}
			if to > 0 {
				if err = readAtFull(old, old_buffer[:to], int64(window.OldPosition)); err != nil {
					return err
				}
			}
			if to+reuse < window.Len {
				if err = readAtFull(old, old_buffer[to+reuse:window.Len], int64(window.OldPosition+to+reuse)); err != nil {
					return err
				}
			}
			old_buffer = old_buffer[:window.Len]
			last_old, last_end = window.OldPosition, window.OldPosition+window.Len
			source = &MemOld{Data: old_buffer}
		} else {
			last_old, last_end = 0, 0
			source = &readerAtOld{reader: old, base: int64(window.OldPosition), size: window.Len}
		}
		if err = patchStepLoop(reader, out, source, sub_covers, info.MaxStepMemSize, &step_buffer, io_buffer, &written); err != nil {
			return err
		}
	}
	if err = requireEOF(reader); err != nil {
		return err
	}
	if written != info.NewDataSize {
		return fmt.Errorf("window output size mismatch: %w", hdiffgo.ErrInvalidArgument)
	}
	if new_check != nil {
		if !bytes.Equal(new_check.Finish(), stored_new) {
			return fmt.Errorf("new data checksum mismatch: %w", hdiffgo.ErrInvalidArgument)
		}
	}
	return nil
}
