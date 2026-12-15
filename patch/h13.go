package patch

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"math"

	hdiffgo "github.com/aesterial/hdiff-go"
	"github.com/aesterial/hdiff-go/binary"
	"github.com/aesterial/hdiff-go/routines"
)

type byteRLE struct {
	scratchSize int
	control     io.Reader
	code        io.Reader
	remaining   int64
	kind        byte
	value       byte
	scratch     []byte
}

func (r *byteRLE) process(data []byte, add bool) error {
	for len(data) > 0 {
		if r.remaining == 0 {
			length, kind, err := binary.ReadTagged(r.control, 2)
			if err != nil {
				return err
			}
			if length == math.MaxInt64 {
				return hdiffgo.ErrIntOverflow
			}
			r.remaining, r.kind = length+1, kind
			switch kind {
			case 0:
				r.value = 0
			case 1:
				r.value = 255
			case 2:
				r.value, err = binary.ReadByte(r.code)
				if err != nil {
					return err
				}
			}
		}
		take := int(min(r.remaining, int64(len(data))))
		if r.kind == 3 {
			if r.scratch == nil {
				r.scratch = make([]byte, r.scratchSize)
			}
			take = min(take, len(r.scratch))
			if _, err := io.ReadFull(r.code, r.scratch[:take]); err != nil {
				return err
			}
			if add {
				addBytes(data[:take], r.scratch[:take])
			}
		} else if add && r.value != 0 {
			addByte(data[:take], r.value)
		}
		r.remaining -= int64(take)
		data = data[take:]
	}
	return nil
}

func applyH13(diff io.ReaderAt, info *hdiffgo.HeaderInfo, old io.ReaderAt, out io.Writer, options routines.Options) (err error) {
	ci := info.ChunkInfo
	if ci.CoverCount < 0 || ci.HeadEndPos < 0 {
		return hdiffgo.ErrInvalidArgument
	}
	raw := [4]int64{ci.CoverBufSize, ci.RleCtrlBufSize, ci.RleCodeBufSize, ci.NewDataDiffSize}
	compressed := [4]int64{ci.CompressCoverBufSize, ci.CompressRleCtrlBufSize, ci.CompressRleCodeBufSize, ci.CompressNewDataDiffSize}
	var clips [4]*payloadReader
	defer func() {
		for _, clip := range clips {
			if clip != nil {
				err = errors.Join(err, clip.Close())
			}
		}
	}()
	position := ci.HeadEndPos
	var plans [4]int
	if info.Compression == hdiffgo.Bz2 {
		plans = payloadReaderPlans(raw, compressed, options)
	}
	for i := range clips {
		if raw[i] < 0 || compressed[i] < 0 {
			return hdiffgo.ErrInvalidArgument
		}
		size := cmp.Or(compressed[i], raw[i])
		if size > math.MaxInt64-position {
			return hdiffgo.ErrIntOverflow
		}
		clip_options := options
		if i != 3 {
			clip_options.Threads = 1
		}
		clips[i], err = openPayloadReader(diff, info.Compression, position, raw[i], compressed[i], clip_options, &plans[i])
		if err != nil {
			return err
		}
		position += size
	}
	buffer := make([]byte, outputBufferSize(info.NewSize))
	rle := byteRLE{control: clips[1], code: clips[2], scratchSize: min(len(buffer), outputBufferSize(ci.RleCodeBufSize))}
	var old_end, new_end int64
	copy_region := func(source io.Reader, old_position int64, length int64, from_old bool) error {
		for length > 0 {
			take := int(min(int64(len(buffer)), length))
			chunk := buffer[:take]
			if from_old {
				if err := readAtFull(old, chunk, old_position); err != nil {
					return err
				}
			} else if _, err := io.ReadFull(source, chunk); err != nil {
				return err
			}
			if err := rle.process(chunk, from_old); err != nil {
				return err
			}
			if err := writeFull(out, chunk); err != nil {
				return err
			}
			old_position += int64(take)
			length -= int64(take)
		}
		return nil
	}
	for i := int64(0); i < ci.CoverCount; i++ {
		delta, sign, read_err := binary.ReadTagged(clips[0], 1)
		if read_err != nil {
			return read_err
		}
		position, read_err := signedPosition(uint64(old_end), uint64(delta), sign != 0)
		if read_err != nil {
			return read_err
		}
		gap, read_err := binary.ReadLong7Bit(clips[0])
		if read_err != nil {
			return read_err
		}
		length, read_err := binary.ReadLong7Bit(clips[0])
		if read_err != nil {
			return read_err
		}
		if new_end > info.NewSize || gap > info.NewSize-new_end || length > info.NewSize-new_end-gap {
			return hdiffgo.ErrOutOfBounds
		}
		if position > uint64(info.OldSize) || uint64(length) > uint64(info.OldSize)-position {
			return hdiffgo.ErrOutOfBounds
		}
		if err = copy_region(clips[3], 0, gap, false); err != nil {
			return err
		}
		if err = copy_region(nil, int64(position), length, true); err != nil {
			return err
		}
		old_end = int64(position) + length
		new_end += gap + length
	}
	if err = copy_region(clips[3], 0, info.NewSize-new_end, false); err != nil {
		return err
	}
	if rle.remaining != 0 {
		return fmt.Errorf("RLE run exceeds output: %w", hdiffgo.ErrInvalidArgument)
	}
	for _, clip := range clips {
		if err = requireEOF(clip); err != nil {
			return err
		}
	}
	return nil
}
