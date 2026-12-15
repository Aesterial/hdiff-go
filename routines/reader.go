package routines

import (
	"io"
	"sync"

	hdiffgo "github.com/aesterial/hdiff-go"
)

func read(reader io.Reader, buffer []byte) (int, error) {
	n, empty := 0, 0
	for n < len(buffer) {
		res, err := reader.Read(buffer[n:])
		if res < 0 || res > len(buffer)-n {
			return n, hdiffgo.ErrInvalidArgument
		}
		n += res
		if err != nil {
			return n, err
		}
		if res == 0 {
			empty++
			if empty >= 100 {
				return n, io.ErrNoProgress
			}
		} else {
			empty = 0
		}
	}
	return n, nil
}

type Result struct {
	Data []byte
	Err  error
}

func (r *Result) IsCorrect() bool {
	return r.Err == nil
}

type AsyncReader struct {
	Data      <-chan Result
	Free      chan<- []byte
	Current   []byte
	Position  uint
	EOF       bool
	Handle    <-chan struct{}
	stop      chan struct{}
	closeOnce sync.Once
	pending   error
}

func NewAsyncReader(reader io.Reader, cfg Config) (*AsyncReader, error) {
	max_int := uint(^uint(0) >> 1)
	if reader == nil || cfg.Depth == 0 || cfg.BufferSize == 0 || cfg.Depth >= max_int || cfg.BufferSize > max_int {
		return nil, hdiffgo.ErrInvalidArgument
	}
	data := make(chan Result, cfg.Depth)
	free := make(chan []byte, cfg.Depth+1)
	stop := make(chan struct{})
	finished := make(chan struct{})
	for range cfg.Depth {
		free <- make([]byte, cfg.BufferSize)
	}
	go func() {
		defer close(finished)
		defer close(data)
		for {
			var buffer []byte
			select {
			case <-stop:
				return
			case v, ok := <-free:
				if !ok {
					return
				}
				buffer = v
			}
			if cap(buffer) < int(cfg.BufferSize) {
				buffer = make([]byte, cfg.BufferSize)
			}
			buffer = buffer[:cfg.BufferSize]
			n, err := read(reader, buffer)
			if n != 0 || err != nil {
				select {
				case <-stop:
					return
				case data <- Result{Data: buffer[:n], Err: err}:
				}
			}
			if err != nil {
				return
			}
		}
	}()
	return &AsyncReader{Data: data, Free: free, Handle: finished, stop: stop}, nil
}

func (a *AsyncReader) Read(buffer []byte) (int, error) {
	if len(buffer) == 0 {
		return 0, nil
	}
	if a.EOF {
		return 0, io.EOF
	}
	if a.Position == uint(len(a.Current)) {
		if a.pending != nil {
			err := a.pending
			a.pending = nil
			a.EOF = true
			return 0, err
		}
		if len(a.Current) > 0 {
			select {
			case a.Free <- a.Current:
			case <-a.stop:
			default:
			}
		}
		a.Current = nil
		a.Position = 0
		var result Result
		var ok bool
		select {
		case <-a.stop:
			a.EOF = true
			return 0, io.EOF
		case result, ok = <-a.Data:
		}
		if !ok {
			a.EOF = true
			return 0, io.EOF
		}
		a.Current = result.Data
		a.pending = result.Err
		if len(a.Current) == 0 {
			a.EOF = true
			if result.Err != nil {
				return 0, result.Err
			}
			return 0, io.EOF
		}
	}
	n := copy(buffer, a.Current[a.Position:])
	a.Position += uint(n)
	return n, nil
}

func (a *AsyncReader) Close() error {
	a.closeOnce.Do(func() {
		if a.stop != nil {
			close(a.stop)
		}
		if a.Handle != nil {
			<-a.Handle
		}
		a.Current = nil
		a.Position = 0
		a.EOF = true
	})
	return nil
}

var _ io.ReadCloser = (*AsyncReader)(nil)
