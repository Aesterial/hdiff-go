package patch

import (
	"compress/bzip2"
	"encoding/binary"
	"errors"
	"io"
	"math"

	hdiffgo "github.com/aesterial/hdiff-go"
	"github.com/aesterial/hdiff-go/routines"
)

func applyBSDiff(diff io.ReaderAt, info *hdiffgo.HeaderInfo, old io.ReaderAt, out io.Writer, options routines.Options) (err error) {
	if diff == nil || info == nil || info.BSDiff == nil || old == nil || out == nil || info.OldSize < 0 || info.NewSize < 0 || info.Offset < 0 {
		return hdiffgo.ErrInvalidArgument
	}
	sizes := [3]int64{info.BSDiff.ControlSize, info.BSDiff.DiffSize, info.BSDiff.ExtraSize}
	position := info.Offset
	var streams [3]io.Reader
	var parallel io.ReadCloser
	defer func() {
		if parallel != nil {
			err = errors.Join(err, parallel.Close())
		}
	}()
	switch info.HeaderMagic {
	case "BSDIFF40":
		parallel_index := 0
		for index := range sizes {
			if sizes[index] > sizes[parallel_index] {
				parallel_index = index
			}
		}
		parallel_options := options
		parallel_options.Threads -= min(parallel_options.Threads, 1)
		parallel_options.Budget -= min(parallel_options.Budget, 2*bzip2WorkerBudget)
		workers := bzip2WorkerLimit(parallel_options)
		for index, size := range sizes {
			if size < 0 {
				return hdiffgo.ErrInvalidArgument
			}
			if size > math.MaxInt64-position {
				return hdiffgo.ErrIntOverflow
			}
			section := io.NewSectionReader(diff, position, size)
			if index == parallel_index && info.NewSize >= 100000 && workers >= 2 {
				parallel = newBzip2Reader(section, -1, workers)
				streams[index] = parallel
			} else {
				streams[index] = bzip2.NewReader(section)
			}
			position += size
		}
	case "ENDSLEY/BSDIFF43":
		if sizes[1] < 0 {
			return hdiffgo.ErrInvalidArgument
		}
		if sizes[1] > math.MaxInt64-position {
			return hdiffgo.ErrIntOverflow
		}
		section := io.NewSectionReader(diff, position, sizes[1])
		var reader io.Reader = section
		if info.Compression == hdiffgo.Bz2 {
			workers := bzip2WorkerLimit(options)
			if info.NewSize >= 64<<10 && workers >= 2 {
				parallel = newBzip2Reader(section, -1, workers)
				reader = parallel
			} else {
				reader = bzip2.NewReader(section)
			}
		} else if info.Compression != hdiffgo.NoComp {
			return hdiffgo.ErrUnsupported
		}
		streams = [3]io.Reader{reader, reader, reader}
	default:
		return hdiffgo.ErrUnsupported
	}
	if info.NewSize == 0 {
		var control [24]byte
		n, err := io.ReadFull(streams[0], control[:])
		if err == io.ErrUnexpectedEOF && n > 0 || control != [24]byte{} {
			return hdiffgo.ErrInvalidArgument
		}
		if err != nil && err != io.EOF {
			return err
		}
	}
	buffer := make([]byte, outputBufferSize(info.NewSize))
	old_buffer := make([]byte, len(buffer))
	var old_position, new_position int64
	for new_position < info.NewSize {
		var control_data [24]byte
		if _, err := io.ReadFull(streams[0], control_data[:]); err != nil {
			return err
		}
		var control [3]int64
		for index := range control {
			value := binary.LittleEndian.Uint64(control_data[index*8:])
			control[index] = int64(value & math.MaxInt64)
			if value>>63 != 0 {
				control[index] = -control[index]
			}
		}
		if control[0] < 0 || control[1] < 0 {
			return hdiffgo.ErrInvalidArgument
		}
		if control[0] > info.NewSize-new_position || control[1] > info.NewSize-new_position-control[0] {
			return hdiffgo.ErrOutOfBounds
		}
		if old_position > math.MaxInt64-control[0] {
			return hdiffgo.ErrIntOverflow
		}
		next_old := old_position + control[0]
		if control[2] > 0 && next_old > math.MaxInt64-control[2] || control[2] < 0 && next_old < math.MinInt64-control[2] {
			return hdiffgo.ErrIntOverflow
		}
		next_old += control[2]
		for control[0] > 0 {
			take := int(min(int64(len(buffer)), control[0]))
			chunk := buffer[:take]
			if _, err := io.ReadFull(streams[1], chunk); err != nil {
				return err
			}
			begin := max(old_position, 0)
			end := min(old_position+int64(take), info.OldSize)
			if begin < end {
				length := int(end - begin)
				if err := readAtFull(old, old_buffer[:length], begin); err != nil {
					return err
				}
				offset := int(begin - old_position)
				addBytes(chunk[offset:offset+length], old_buffer[:length])
			}
			if err := writeFull(out, chunk); err != nil {
				return err
			}
			old_position += int64(take)
			new_position += int64(take)
			control[0] -= int64(take)
		}
		for control[1] > 0 {
			take := int(min(int64(len(buffer)), control[1]))
			if _, err := io.ReadFull(streams[2], buffer[:take]); err != nil {
				return err
			}
			if err := writeFull(out, buffer[:take]); err != nil {
				return err
			}
			new_position += int64(take)
			control[1] -= int64(take)
		}
		old_position = next_old
	}
	for index, stream := range streams {
		if err := requireEOF(stream); err != nil {
			return err
		}
		if index == 0 && info.HeaderMagic == "ENDSLEY/BSDIFF43" {
			break
		}
	}
	return nil
}
