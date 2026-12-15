package patch

import (
	"errors"
	"io"
	"math"

	hdiffgo "github.com/aesterial/hdiff-go"
	"github.com/aesterial/hdiff-go/routines"
)

func applySF20(diff io.ReaderAt, info *hdiffgo.HeaderInfo, old io.ReaderAt, out io.Writer, options routines.Options) (err error) {
	chunk := info.SingleChunkInfo
	if info.StepSize < 0 || info.ChunkInfo.CoverCount < 0 || chunk.Uncompressed < 0 {
		return hdiffgo.ErrInvalidArgument
	}
	if info.StepSize > info.NewSize+min(int64(4<<20), math.MaxInt64-info.NewSize) {
		return hdiffgo.ErrInvalidArgument
	}
	if info.StepSize > chunk.Uncompressed+min(int64(4<<20), math.MaxInt64-chunk.Uncompressed) {
		return hdiffgo.ErrInvalidArgument
	}
	reader, err := openPayloadReader(diff, info.Compression, chunk.DataPosition, chunk.Uncompressed, chunk.Compressed, options, nil)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, reader.Close())
	}()
	old_source := &readerAtOld{reader: old, size: uint64(info.OldSize)}
	var step_buffer []byte
	var written uint64
	io_buffer := make([]byte, outputBufferSize(info.NewSize))
	if err = patchStepLoop(reader, out, old_source, uint64(info.ChunkInfo.CoverCount), uint64(info.StepSize), &step_buffer, io_buffer, &written); err != nil {
		return err
	}
	return requireEOF(reader)
}
