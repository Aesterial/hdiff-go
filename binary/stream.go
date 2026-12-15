package binary

import (
	"io"
	"math"
	"os"
	"sort"
)

type Stream struct {
	streams   []*os.File
	positions []int64
	sizes     []int64
	current   int64
	length    int64
	index     uint
}

type FileStream struct {
	File *os.File
	Size int64
}

func NewStream(files []*os.File) (*Stream, error) {
	if len(files) == 0 {
		return nil, ErrInvalidArgument
	}
	s := &Stream{streams: append([]*os.File(nil), files...), positions: make([]int64, len(files)), sizes: make([]int64, len(files))}
	for i, file := range files {
		if file == nil {
			return nil, ErrInvalidArgument
		}
		info, err := file.Stat()
		if err != nil {
			return nil, err
		}
		size := info.Size()
		if size < 0 || size > math.MaxInt64-s.length {
			return nil, ErrIntOverflow
		}
		s.positions[i], s.sizes[i] = s.length, size
		s.length += size
	}
	return s, nil
}

func NewStreamFiles(streams []FileStream) (*Stream, error) {
	if len(streams) == 0 {
		return nil, ErrInvalidArgument
	}
	s := &Stream{streams: make([]*os.File, len(streams)), positions: make([]int64, len(streams)), sizes: make([]int64, len(streams))}
	for i, stream := range streams {
		if stream.File == nil || stream.Size < 0 {
			return nil, ErrInvalidArgument
		}
		if stream.Size > math.MaxInt64-s.length {
			return nil, ErrIntOverflow
		}
		s.streams[i], s.positions[i], s.sizes[i] = stream.File, s.length, stream.Size
		s.length += stream.Size
	}
	for _, stream := range streams {
		if err := stream.File.Truncate(stream.Size); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (s *Stream) Length() int64 {
	return s.length
}

func (s *Stream) sectionIndex(position int64) int {
	return sort.Search(len(s.streams), func(i int) bool {
		return s.positions[i]+s.sizes[i] > position
	})
}

func (s *Stream) UpdIndex() error {
	if len(s.streams) == 0 {
		return ErrInvalidArgument
	}
	index := s.sectionIndex(s.current)
	if index == len(s.streams) {
		index--
	}
	s.index = uint(index)
	return nil
}

func (s *Stream) ReadAt(buffer []byte, offset int64) (int, error) {
	if offset < 0 {
		return 0, ErrInvalidArgument
	}
	if len(buffer) == 0 {
		return 0, nil
	}
	if offset >= s.length {
		return 0, io.EOF
	}
	total := 0
	for i := s.sectionIndex(offset); i < len(s.streams) && total < len(buffer); i++ {
		position := offset - s.positions[i]
		take := int(min(int64(len(buffer)-total), s.sizes[i]-position))
		if take == 0 {
			continue
		}
		n, err := s.streams[i].ReadAt(buffer[total:total+take], position)
		total += n
		offset += int64(n)
		if err != nil {
			return total, err
		}
		if n != take {
			return total, io.ErrNoProgress
		}
	}
	if total < len(buffer) {
		return total, io.EOF
	}
	return total, nil
}

func (s *Stream) Read(buffer []byte) (int, error) {
	n, err := s.ReadAt(buffer, s.current)
	s.current += int64(n)
	if len(s.streams) > 0 {
		_ = s.UpdIndex()
	}
	return n, err
}

func (s *Stream) WriteAt(buffer []byte, offset int64) (int, error) {
	if offset < 0 || offset > s.length {
		return 0, ErrInvalidArgument
	}
	total := 0
	for i := s.sectionIndex(offset); i < len(s.streams) && total < len(buffer); i++ {
		position := offset - s.positions[i]
		take := int(min(int64(len(buffer)-total), s.sizes[i]-position))
		if take == 0 {
			continue
		}
		n, err := s.streams[i].WriteAt(buffer[total:total+take], position)
		total += n
		offset += int64(n)
		if err != nil {
			return total, err
		}
		if n != take {
			return total, io.ErrShortWrite
		}
	}
	if total != len(buffer) {
		return total, io.ErrShortWrite
	}
	return total, nil
}

func (s *Stream) Write(buffer []byte) (int, error) {
	n, err := s.WriteAt(buffer, s.current)
	s.current += int64(n)
	if len(s.streams) > 0 {
		_ = s.UpdIndex()
	}
	return n, err
}

func (s *Stream) Seek(offset int64, origin int) (int64, error) {
	var base int64
	switch origin {
	case io.SeekStart:
	case io.SeekCurrent:
		base = s.current
	case io.SeekEnd:
		base = s.length
	default:
		return 0, ErrInvalidArgument
	}
	if offset < -base || offset > s.length-base {
		return 0, ErrInvalidArgument
	}
	s.current = base + offset
	if err := s.UpdIndex(); err != nil {
		return 0, err
	}
	return s.current, nil
}
