package patch

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"runtime"

	hdiffgo "github.com/aesterial/hdiff-go"
	"github.com/aesterial/hdiff-go/binary"
	"github.com/aesterial/hdiff-go/routines"
	vcdiffgo "github.com/aesterial/vcdiff-go"
)

const ioBufferSize = 256 * 1024

func outputBufferSize(size int64) int {
	return int(min(int64(ioBufferSize), max(size, 1)))
}

type OldSource interface {
	Size() uint64
	ReadAt(position uint64, buffer *[]byte) error
}

type StreamOld struct {
	reader   io.ReadSeeker
	position uint64
	size     uint64
}

func NewStreamOld(reader io.ReadSeeker, size uint64) (*StreamOld, error) {
	if reader == nil || size > math.MaxInt64 {
		return nil, hdiffgo.ErrInvalidArgument
	}
	pos, err := reader.Seek(0, io.SeekStart)
	if err != nil {
		return nil, err
	}
	return &StreamOld{reader: reader, position: uint64(pos), size: size}, nil
}

func (s *StreamOld) Size() uint64 {
	return s.size
}

func (s *StreamOld) ReadAt(position uint64, buffer *[]byte) error {
	if buffer == nil || position > s.size || uint64(len(*buffer)) > s.size-position {
		return hdiffgo.ErrOutOfBounds
	}
	if position != s.position {
		if _, err := s.reader.Seek(int64(position), io.SeekStart); err != nil {
			return err
		}
		s.position = position
	}
	n, err := io.ReadFull(s.reader, *buffer)
	s.position += uint64(n)
	return err
}

type MemOld struct {
	Data []byte
}

func (m *MemOld) Size() uint64 {
	return uint64(len(m.Data))
}

func (m *MemOld) ReadAt(position uint64, buffer *[]byte) error {
	if buffer == nil || position > uint64(len(m.Data)) || uint64(len(*buffer)) > uint64(len(m.Data))-position {
		return hdiffgo.ErrOutOfBounds
	}
	copy(*buffer, m.Data[position:position+uint64(len(*buffer))])
	return nil
}

type readerAtOld struct {
	reader io.ReaderAt
	base   int64
	size   uint64
}

func (s *readerAtOld) Size() uint64 {
	return s.size
}

func (s *readerAtOld) ReadAt(position uint64, buffer *[]byte) error {
	if buffer == nil || position > s.size || uint64(len(*buffer)) > s.size-position {
		return hdiffgo.ErrOutOfBounds
	}
	return readAtFull(s.reader, *buffer, s.base+int64(position))
}

func readAtFull(reader io.ReaderAt, buffer []byte, position int64) error {
	if len(buffer) == 0 {
		return nil
	}
	n, err := reader.ReadAt(buffer, position)
	if n == len(buffer) {
		return nil
	}
	if err == nil || err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

func TaggedUint(buffer *[]byte, bits uint32) (uint64, error) {
	if buffer == nil || bits > 7 {
		return 0, hdiffgo.ErrInvalidArgument
	}
	offset := 0
	value, _, err := binary.ReadTaggedSlice(*buffer, &offset, byte(bits))
	*buffer = (*buffer)[offset:]
	return uint64(value), err
}

func UnpackUint(buffer *[]byte) (uint64, error) {
	return TaggedUint(buffer, 0)
}

func ReadPackedUint(reader io.Reader) (uint64, error) {
	value, err := binary.ReadLong7Bit(reader)
	return uint64(value), err
}

func ReadPositionDelta(buffer *[]byte, last_position *uint64) error {
	if buffer == nil || last_position == nil {
		return hdiffgo.ErrInvalidArgument
	}
	offset := 0
	delta, sign, err := binary.ReadTaggedSlice(*buffer, &offset, 1)
	*buffer = (*buffer)[offset:]
	if err != nil {
		return err
	}
	*last_position, err = signedPosition(*last_position, uint64(delta), sign != 0)
	return err
}

func signedPosition(last uint64, delta uint64, negative bool) (uint64, error) {
	if negative {
		if delta > last {
			return 0, hdiffgo.ErrOutOfBounds
		}
		return last - delta, nil
	}
	if last > math.MaxInt64 || delta > math.MaxInt64-last {
		return 0, hdiffgo.ErrIntOverflow
	}
	return last + delta, nil
}

type covers struct {
	cache         []byte
	oldPosition   uint64
	newPosition   uint64
	length        uint64
	lastOldEnding uint64
	lastNewEnding uint64
}

func (c *covers) Next() error {
	c.lastOldEnding = c.oldPosition + c.length
	c.lastNewEnding = c.newPosition + c.length
	offset := 0
	delta, sign, err := binary.ReadTaggedSlice(c.cache, &offset, 1)
	if err != nil {
		return err
	}
	c.oldPosition, err = signedPosition(c.lastOldEnding, uint64(delta), sign != 0)
	if err != nil {
		return err
	}
	inc, err := binary.ReadLong7BitSlice(c.cache, &offset)
	if err != nil {
		return err
	}
	c.newPosition, err = signedPosition(c.lastNewEnding, uint64(inc), false)
	if err != nil {
		return err
	}
	length, err := binary.ReadLong7BitSlice(c.cache, &offset)
	if err != nil {
		return err
	}
	c.length = uint64(length)
	if c.length > math.MaxInt64-c.oldPosition || c.length > math.MaxInt64-c.newPosition {
		return hdiffgo.ErrIntOverflow
	}
	c.cache = c.cache[offset:]
	return nil
}

type decoder struct {
	code       []byte
	len        uint64
	lenv       uint64
	needDecode bool
}

func (d *decoder) add(buffer []byte) error {
	for len(buffer) > 0 {
		switch {
		case d.len > 0:
			take := min(d.len, uint64(len(buffer)))
			d.len -= take
			buffer = buffer[take:]
		case d.lenv > 0:
			take := min(d.lenv, uint64(len(buffer)))
			addBytes(buffer[:take], d.code[:take])
			d.code = d.code[take:]
			d.lenv -= take
			buffer = buffer[take:]
		default:
			length, err := UnpackUint(&d.code)
			if err != nil {
				return err
			}
			if d.needDecode {
				d.len = length
			} else {
				if length > uint64(len(d.code)) {
					return io.ErrUnexpectedEOF
				}
				d.lenv = length
			}
			d.needDecode = !d.needDecode
		}
	}
	return nil
}

func (d *decoder) finish() error {
	if d.len != 0 || d.lenv != 0 {
		return fmt.Errorf("RLE run exceeds covered data: %w", hdiffgo.ErrInvalidArgument)
	}
	for len(d.code) > 0 {
		length, err := UnpackUint(&d.code)
		if err != nil {
			return err
		}
		if length != 0 {
			return fmt.Errorf("unused RLE data: %w", hdiffgo.ErrInvalidArgument)
		}
	}
	return nil
}

func writeFull(out io.Writer, buffer []byte) error {
	n, err := out.Write(buffer)
	if err != nil {
		return err
	}
	if n != len(buffer) {
		return io.ErrShortWrite
	}
	return nil
}

func addOldWithDecoder(out io.Writer, decoder *decoder, old OldSource, old_position uint64, length uint64, buffer *[]byte) error {
	full := *buffer
	defer func() {
		*buffer = full
	}()
	for length > 0 {
		step := min(uint64(len(full)), length)
		*buffer = full[:step]
		if err := old.ReadAt(old_position, buffer); err != nil {
			return err
		}
		if err := decoder.add(*buffer); err != nil {
			return err
		}
		if err := writeFull(out, *buffer); err != nil {
			return err
		}
		old_position += step
		length -= step
	}
	return nil
}

func copyFromDiff(diff io.Reader, out io.Writer, n uint64, buffer []byte) error {
	for n > 0 {
		take := min(uint64(len(buffer)), n)
		if _, err := io.ReadFull(diff, buffer[:take]); err != nil {
			return err
		}
		if err := writeFull(out, buffer[:take]); err != nil {
			return err
		}
		n -= take
	}
	return nil
}

func PatchStepLoop(diff io.Reader, out io.Writer, old OldSource, cover uint64, step_buffer []byte, io_buffer []byte, written *uint64) error {
	return patchStepLoop(diff, out, old, cover, uint64(len(step_buffer)), &step_buffer, io_buffer, written)
}

func patchStepLoop(diff io.Reader, out io.Writer, old OldSource, cover uint64, max_step uint64, step_buffer *[]byte, io_buffer []byte, written *uint64) error {
	if diff == nil || out == nil || old == nil || written == nil || len(io_buffer) == 0 {
		return hdiffgo.ErrInvalidArgument
	}
	var state covers
	for cover > 0 {
		cover_size, err := ReadPackedUint(diff)
		if err != nil {
			return err
		}
		rle_size, err := ReadPackedUint(diff)
		if err != nil {
			return err
		}
		if cover_size == 0 || cover_size > max_step || rle_size > max_step-cover_size {
			return fmt.Errorf("step buffers exceed step memory: %w", hdiffgo.ErrInvalidArgument)
		}
		if err := readStepBuffer(diff, step_buffer, cover_size+rle_size); err != nil {
			return err
		}
		state.cache = (*step_buffer)[:cover_size:cover_size]
		decoder := &decoder{code: (*step_buffer)[cover_size : cover_size+rle_size], needDecode: true}
		for len(state.cache) != 0 {
			if cover == 0 {
				return fmt.Errorf("more covers than declared: %w", hdiffgo.ErrInvalidArgument)
			}
			if err := state.Next(); err != nil {
				return err
			}
			gap := state.newPosition - state.lastNewEnding
			if *written > math.MaxInt64 || gap > math.MaxInt64-*written || state.length > math.MaxInt64-*written-gap {
				return hdiffgo.ErrIntOverflow
			}
			if state.oldPosition > old.Size() || state.length > old.Size()-state.oldPosition {
				return fmt.Errorf("cover exceeds old data: %w", hdiffgo.ErrOutOfBounds)
			}
			if gap > 0 {
				if err := copyFromDiff(diff, out, gap, io_buffer); err != nil {
					return err
				}
				*written += gap
			}
			cover--
			if state.length > 0 {
				if err := addOldWithDecoder(out, decoder, old, state.oldPosition, state.length, &io_buffer); err != nil {
					return err
				}
				*written += state.length
			} else if cover != 0 {
				return fmt.Errorf("zero-length cover before final cover: %w", hdiffgo.ErrInvalidArgument)
			}
		}
		if err := decoder.finish(); err != nil {
			return err
		}
	}
	return nil
}

func readStepBuffer(diff io.Reader, buffer *[]byte, size uint64) error {
	if size > uint64(int(^uint(0)>>1)) {
		return hdiffgo.ErrIntOverflow
	}
	if size <= uint64(cap(*buffer)) {
		*buffer = (*buffer)[:size]
		_, err := io.ReadFull(diff, *buffer)
		return err
	}
	*buffer = (*buffer)[:0]
	for uint64(len(*buffer)) < size {
		take := int(min(size-uint64(len(*buffer)), ioBufferSize))
		start := len(*buffer)
		*buffer = append(*buffer, make([]byte, take)...)
		if _, err := io.ReadFull(diff, (*buffer)[start:]); err != nil {
			return err
		}
	}
	return nil
}

type payloadReader struct {
	*bufio.Reader
	async *routines.AsyncReader
	clip  io.ReadCloser
}

func openPayloadReader(diff io.ReaderAt, mode hdiffgo.CompressionMode, offset int64, raw int64, compressed int64, options routines.Options, plan *int) (*payloadReader, error) {
	workers := 0
	if mode == hdiffgo.Bz2 {
		if plan != nil {
			workers = *plan
		} else if compressed > 0 && raw >= 64*1024 && options.Threads > 1 {
			workers = int(min(int64(bzip2WorkerLimit(options)), (raw-1)/100000+1))
		}
	}
	var clip io.ReadCloser
	var err error
	if workers >= 2 {
		if diff == nil || offset < 0 || raw < 0 || compressed <= 0 {
			return nil, hdiffgo.ErrInvalidArgument
		}
		if compressed > math.MaxInt64-offset {
			return nil, hdiffgo.ErrIntOverflow
		}
		clip = newBzip2Reader(io.NewSectionReader(diff, offset, compressed), raw, workers)
	} else {
		clip, err = hdiffgo.OpenClip(diff, mode, offset, raw, compressed)
		if err != nil {
			return nil, err
		}
	}
	p := &payloadReader{clip: clip}
	var reader io.Reader = clip
	var cfg routines.Config
	if mode == hdiffgo.Bz2 {
		if workers == 1 {
			cfg = routines.Config{Routines: 2, BufferSize: 32 * 1024, Depth: 2}
		}
	} else {
		cfg = *options.Config(ioBufferSize)
	}
	if cfg.IsAsync() {
		p.async, err = routines.NewAsyncReader(clip, cfg)
		if err != nil {
			clip.Close()
			return nil, err
		}
		reader = p.async
	}
	p.Reader = bufio.NewReaderSize(reader, int(min(max(raw, 4096), 32*1024)))
	return p, nil
}

func bzip2WorkerLimit(options routines.Options) int {
	return int(min(options.Threads, uint(max(runtime.GOMAXPROCS(0), 1)), 256, options.Budget/bzip2WorkerBudget))
}

func payloadReaderPlans(raw [4]int64, compressed [4]int64, options routines.Options) [4]int {
	var result [4]int
	worker_limit := bzip2WorkerLimit(options)
	if worker_limit < 2 {
		return result
	}
	var capacity [4]int
	var compressed_count int
	for i := range raw {
		if compressed[i] > 0 {
			compressed_count++
			if raw[i] >= 64*1024 {
				capacity[i] = int(min(int64(worker_limit), (raw[i]-1)/100000+1))
			}
		}
	}
	active := 0
	for range raw {
		candidate := -1
		for i := range raw {
			if capacity[i] > 0 && result[i] == 0 && (candidate < 0 || raw[i] > raw[candidate]) {
				candidate = i
			}
		}
		if candidate < 0 {
			break
		}
		reserve := 0
		if active+1 < compressed_count {
			reserve = 1
		}
		if active+1+reserve > worker_limit {
			break
		}
		result[candidate] = 1
		active++
	}
	reserve := 0
	if active < compressed_count {
		reserve = 1
	}
	for active+reserve < worker_limit {
		candidate := -1
		for i := range raw {
			if result[i] > 0 && result[i] < capacity[i] && (candidate < 0 || raw[i]/int64(result[i]) > raw[candidate]/int64(result[candidate])) {
				candidate = i
			}
		}
		if candidate < 0 {
			break
		}
		result[candidate]++
		active++
	}
	return result
}

func (p *payloadReader) Close() error {
	var err error
	if p.async != nil {
		err = p.async.Close()
	}
	return errors.Join(err, p.clip.Close())
}

func requireEOF(reader io.Reader) error {
	var b [1]byte
	n, err := io.ReadFull(reader, b[:])
	if n != 0 {
		return fmt.Errorf("unused diff data: %w", hdiffgo.ErrInvalidArgument)
	}
	if err != io.EOF {
		return err
	}
	return nil
}

type outputWriter struct {
	inner     io.Writer
	remaining uint64
	checksum  hdiffgo.Checksum
}

func (w *outputWriter) Write(buffer []byte) (int, error) {
	if uint64(len(buffer)) > w.remaining {
		return 0, fmt.Errorf("output exceeds declared size: %w", hdiffgo.ErrOutOfBounds)
	}
	n, err := w.inner.Write(buffer)
	if n > 0 && n <= len(buffer) {
		w.remaining -= uint64(n)
		if w.checksum != nil {
			w.checksum.Append(buffer[:n])
		}
	}
	if n != len(buffer) && err == nil {
		err = io.ErrShortWrite
	}
	return n, err
}

func ApplyPayload(diff io.ReaderAt, info *hdiffgo.HeaderInfo, old io.ReaderAt, out io.Writer, options routines.Options) error {
	if diff == nil || info == nil || old == nil || out == nil || info.NewSize < 0 {
		return hdiffgo.ErrInvalidArgument
	}
	if info.OldSize == -1 && (info.BSDiff != nil || info.VCDiff != nil) {
		header := *info
		switch source := old.(type) {
		case interface{ Size() int64 }:
			header.OldSize = source.Size()
		case *os.File:
			stat, err := source.Stat()
			if err != nil {
				return err
			}
			header.OldSize = stat.Size()
		}
		info = &header
	}
	if info.OldSize < 0 {
		return hdiffgo.ErrInvalidArgument
	}
	sink := &outputWriter{inner: out, remaining: uint64(info.NewSize)}
	var err error
	switch info.HeaderMagic {
	case "HDIFF13":
		err = applyH13(diff, info, old, sink, options)
	case "HDIFFSF20":
		err = applySF20(diff, info, old, sink, options)
	case "HDIFFW26":
		err = applyW26(diff, info, old, sink, options)
	case "BSDIFF40", "ENDSLEY/BSDIFF43":
		err = applyBSDiff(diff, info, old, sink, options)
	case "VCDIFF":
		err := vcdiffgo.ApplyTo(old, info.OldSize, diff, info.VCDiff.PatchSize, out)
		if errors.Is(err, vcdiffgo.ErrInvalidData) {
			return fmt.Errorf("%w: %w", hdiffgo.ErrInvalidArgument, err)
		}
		return err
	default:
		return fmt.Errorf("unsupported payload %q: %w", info.HeaderMagic, hdiffgo.ErrInvalidArgument)
	}
	if err == nil && sink.remaining != 0 {
		err = fmt.Errorf("output is %d bytes short: %w", sink.remaining, io.ErrUnexpectedEOF)
	}
	return err
}
