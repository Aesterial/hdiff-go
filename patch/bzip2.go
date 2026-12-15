package patch

import (
	"bufio"
	"bytes"
	"compress/bzip2"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"math/bits"
	"sync"
)

const bzip2WorkerBudget = 6 << 20
const bzip2BlockMagic uint64 = 0x314159265359
const bzip2FinalMagic uint64 = 0x177245385090

var bzip2BlockLimit = errors.New("bzip2 compressed block exceeds buffer limit")
var bzip2MarkerShifts = func() [256]byte {
	var shifts [256]byte
	for shift := uint(0); shift < 8; shift++ {
		shifts[byte(bzip2BlockMagic<<shift>>16)] |= 1 << shift
		shifts[byte(bzip2FinalMagic<<shift>>16)] |= 1 << shift
	}
	return shifts
}()

type bzip2Chunk struct {
	data  []byte
	err   error
	retry bool
}

type bzip2Block struct {
	data   []byte
	chunks chan bzip2Chunk
	ack    chan struct{}
}

type bzip2Result struct {
	block *bzip2Block
	err   error
}

type bzip2Reader struct {
	source     *io.SectionReader
	rawSize    int64
	workers    int
	cancel     chan struct{}
	closed     chan struct{}
	stopOnce   sync.Once
	closeOnce  sync.Once
	readMu     sync.Mutex
	wait       sync.WaitGroup
	jobs       chan *bzip2Block
	ordered    chan bzip2Result
	free       chan *bzip2Block
	current    *bzip2Block
	chunk      []byte
	sequential io.Reader
	emitted    int64
	err        error
}

func newBzip2Reader(source *io.SectionReader, raw_size int64, workers int) io.ReadCloser {
	reader := &bzip2Reader{
		source:  source,
		rawSize: raw_size,
		workers: max(workers, 1),
		cancel:  make(chan struct{}),
		closed:  make(chan struct{}),
	}
	if source == nil || raw_size < -1 {
		reader.err = bzip2.StructuralError("invalid section size")
	} else if source.Size() > math.MaxInt64/8 {
		reader.err = bzip2.StructuralError("compressed section is too large")
	} else {
		reader.start()
	}
	return reader
}

func (r *bzip2Reader) start() {
	r.jobs = make(chan *bzip2Block)
	r.ordered = make(chan bzip2Result, r.workers)
	r.free = make(chan *bzip2Block, r.workers)
	for range r.workers {
		r.free <- &bzip2Block{
			chunks: make(chan bzip2Chunk),
			ack:    make(chan struct{}, 1),
		}
	}
	r.wait.Add(r.workers + 1)
	for range r.workers {
		go r.decode()
	}
	go func() {
		defer r.wait.Done()
		defer close(r.jobs)
		defer close(r.ordered)
		scanner := bzip2Scanner{
			reader: bufio.NewReaderSize(&bzip2CancelableReader{
				reader: io.NewSectionReader(r.source, 0, r.source.Size()),
				cancel: r.cancel,
			}, 64<<10),
			size: r.source.Size() * 8,
		}
		err := scanner.scan(r)
		select {
		case r.ordered <- bzip2Result{err: err}:
		case <-r.cancel:
		}
	}()
}

func (r *bzip2Reader) stop() {
	r.stopOnce.Do(func() {
		close(r.cancel)
	})
	r.wait.Wait()
}

func (r *bzip2Reader) finish(err error) error {
	r.stop()
	r.chunk = nil
	r.current = nil
	if err == io.EOF && r.rawSize >= 0 && r.emitted != r.rawSize {
		err = fmt.Errorf("bzip2 output is %d bytes short: %w", r.rawSize-r.emitted, io.ErrUnexpectedEOF)
	}
	r.err = err
	return err
}

func (r *bzip2Reader) Read(buffer []byte) (int, error) {
	r.readMu.Lock()
	defer r.readMu.Unlock()
	select {
	case <-r.closed:
		return 0, io.ErrClosedPipe
	default:
	}
	if len(buffer) == 0 {
		return 0, nil
	}
	if r.err != nil {
		return 0, r.err
	}
	if r.sequential != nil {
		return r.readSequential(buffer)
	}
	for {
		if len(r.chunk) != 0 {
			if r.rawSize >= 0 && int64(len(buffer)) > r.rawSize-r.emitted {
				buffer = buffer[:r.rawSize-r.emitted]
			}
			n := copy(buffer, r.chunk)
			r.emitted += int64(n)
			r.chunk = r.chunk[n:]
			if len(r.chunk) != 0 && r.emitted == r.rawSize {
				return n, r.finish(bzip2.StructuralError("output exceeds declared size"))
			}
			if len(r.chunk) == 0 {
				r.current.ack <- struct{}{}
			}
			return n, nil
		}
		if r.current == nil {
			select {
			case result, ok := <-r.ordered:
				if !ok {
					return 0, r.finish(io.ErrClosedPipe)
				}
				if result.err == bzip2BlockLimit {
					return r.retry(buffer)
				}
				if result.err != nil {
					return 0, r.finish(result.err)
				}
				r.current = result.block
			case <-r.cancel:
				return 0, r.finish(io.ErrClosedPipe)
			}
		}
		select {
		case chunk := <-r.current.chunks:
			if len(chunk.data) != 0 {
				r.chunk = chunk.data
				continue
			}
			if chunk.err == io.EOF {
				r.free <- r.current
				r.current = nil
				continue
			}
			if chunk.retry {
				return r.retry(buffer)
			}
			return 0, r.finish(chunk.err)
		case <-r.cancel:
			return 0, r.finish(io.ErrClosedPipe)
		}
	}
}

func (r *bzip2Reader) retry(buffer []byte) (int, error) {
	r.stop()
	r.current = nil
	r.sequential = bzip2.NewReader(&bzip2CancelableReader{
		reader: io.NewSectionReader(r.source, 0, r.source.Size()),
		cancel: r.closed,
	})
	if _, err := io.CopyN(io.Discard, r.sequential, r.emitted); err != nil {
		return 0, r.finish(err)
	}
	return r.readSequential(buffer)
}

func (r *bzip2Reader) readSequential(buffer []byte) (int, error) {
	if r.rawSize < 0 {
		return r.sequential.Read(buffer)
	}
	remaining := r.rawSize - r.emitted
	if remaining == 0 {
		var extra [1]byte
		n, err := r.sequential.Read(extra[:])
		if n != 0 {
			return 0, r.finish(bzip2.StructuralError("output exceeds declared size"))
		}
		if err != nil {
			return 0, r.finish(err)
		}
		return 0, nil
	}
	n, err := r.sequential.Read(buffer[:int(min(int64(len(buffer)), remaining))])
	r.emitted += int64(n)
	if err != nil {
		err = r.finish(err)
	}
	return n, err
}

func (r *bzip2Reader) Close() error {
	r.closeOnce.Do(func() {
		close(r.closed)
		r.stop()
	})
	r.readMu.Lock()
	defer r.readMu.Unlock()
	r.chunk = nil
	r.current = nil
	r.sequential = nil
	return nil
}

func (r *bzip2Reader) decode() {
	defer r.wait.Done()
	var buffer []byte
	for {
		var block *bzip2Block
		select {
		case block = <-r.jobs:
			if block == nil {
				return
			}
		case <-r.cancel:
			return
		}
		if buffer == nil {
			buffer = make([]byte, 1<<20)
		}
		decoder := bzip2.NewReader(bytes.NewReader(block.data))
		for {
			n := 0
			var err error
			for n < len(buffer) && err == nil {
				count, next := decoder.Read(buffer[n:])
				n += count
				err = next
			}
			if n > 0 {
				select {
				case block.chunks <- bzip2Chunk{data: buffer[:n]}:
				case <-r.cancel:
					return
				}
				select {
				case <-block.ack:
				case <-r.cancel:
					return
				}
			}
			if err == nil {
				continue
			}
			retry := false
			if err != io.EOF {
				var invalid bzip2.StructuralError
				retry = errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &invalid) && invalid != "block checksum mismatch" && invalid != "file checksum mismatch"
			}
			select {
			case block.chunks <- bzip2Chunk{err: err, retry: retry}:
			case <-r.cancel:
				return
			}
			break
		}
	}
}

type bzip2CancelableReader struct {
	reader io.Reader
	cancel <-chan struct{}
}

func (r *bzip2CancelableReader) Read(buffer []byte) (int, error) {
	select {
	case <-r.cancel:
		return 0, io.ErrClosedPipe
	default:
		return r.reader.Read(buffer)
	}
}

type bzip2Scanner struct {
	reader   *bufio.Reader
	size     int64
	position int64
	bits     uint64
	count    uint
}

func (s *bzip2Scanner) readBits(count uint) (uint64, error) {
	for s.count < count {
		value, err := s.reader.ReadByte()
		if err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return 0, err
		}
		s.bits = s.bits<<8 | uint64(value)
		s.count += 8
	}
	s.count -= count
	s.position += int64(count)
	return s.bits >> s.count & (1<<count - 1), nil
}

func (s *bzip2Scanner) readBlock(block *bzip2Block, level byte, crc uint32) (uint64, error) {
	if block.data == nil {
		block.data = make([]byte, 0, 1<<20)
	}
	data := append(block.data[:0], 'B', 'Z', 'h', level, 0x31, 0x41, 0x59, 0x26, 0x53, 0x59)
	data = binary.BigEndian.AppendUint32(data, crc)
	var window uint64
	for len(data) < cap(data)-4 {
		value, err := s.readBits(8)
		if err != nil {
			return 0, err
		}
		data = append(data, byte(value))
		window = window<<8 | value
		shifts := bzip2MarkerShifts[byte(window>>16)]
		for shifts != 0 {
			shift := uint(bits.Len8(shifts) - 1)
			shifts &^= 1 << shift
			marker := window >> shift & (1<<48 - 1)
			if marker != bzip2BlockMagic && marker != bzip2FinalMagic {
				continue
			}
			s.count += shift
			s.position -= int64(shift)
			trailer := [10]byte{0x17, 0x72, 0x45, 0x38, 0x50, 0x90}
			binary.BigEndian.PutUint32(trailer[6:], crc)
			start := len(data) - 6
			data = data[:start+len(trailer)]
			if shift == 0 {
				copy(data[start:], trailer[:])
			} else {
				data[start-1] &= 0xff << shift
				for i, b := range trailer {
					data[start+i-1] |= b >> (8 - shift)
					data[start+i] = b << shift
				}
			}
			block.data = data
			return marker, nil
		}
	}
	return 0, bzip2BlockLimit
}

func (s *bzip2Scanner) scan(owner *bzip2Reader) error {
	for {
		header, err := s.readBits(32)
		if err != nil {
			return err
		}
		if header>>8 != 0x425a68 || byte(header) < '1' || byte(header) > '9' {
			return bzip2.StructuralError("invalid stream header")
		}
		level := byte(header)
		magic, err := s.readBits(48)
		if err != nil {
			return err
		}
		var combined uint32
		for magic == bzip2BlockMagic {
			checksum, err := s.readBits(32)
			if err != nil {
				return err
			}
			combined = bits.RotateLeft32(combined, 1) ^ uint32(checksum)
			var block *bzip2Block
			select {
			case block = <-owner.free:
			case <-owner.cancel:
				return io.ErrClosedPipe
			}
			magic, err = s.readBlock(block, level, uint32(checksum))
			if err != nil {
				return err
			}
			select {
			case owner.ordered <- bzip2Result{block: block}:
			case <-owner.cancel:
				return io.ErrClosedPipe
			}
			select {
			case owner.jobs <- block:
			case <-owner.cancel:
				return io.ErrClosedPipe
			}
		}
		if magic != bzip2FinalMagic {
			return bzip2.StructuralError("bad block magic")
		}
		checksum, err := s.readBits(32)
		if err != nil {
			return err
		}
		if uint32(checksum) != combined {
			return bzip2.StructuralError("file checksum mismatch")
		}
		if s.position%8 != 0 {
			if _, err := s.readBits(uint(8 - s.position%8)); err != nil {
				return err
			}
		}
		if s.position == s.size {
			return io.EOF
		}
	}
}
