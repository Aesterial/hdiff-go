package routines

import (
	"io"
	"os"
	"sync"

	hdiffgo "github.com/aesterial/hdiff-go"
)

type Options struct {
	Threads uint
	Budget  uint
}

func DefaultOptions() *Options {
	return &Options{Threads: 1, Budget: 64 << 20}
}

func SingleThreaded() *Options {
	return &Options{Threads: 1, Budget: 8 << 20}
}

func (o *Options) WithThreads(threads uint) *Options {
	o.Threads = max(threads, 1)
	return o
}

func (o *Options) WithBudget(budget uint) *Options {
	o.Budget = budget
	return o
}

func (o *Options) Config(buffer uint) *Config {
	return ConfigFromBudget(o.Threads, o.Budget, buffer)
}

type Req struct {
	a uint64
	b uint
}

type Prefetcher struct {
	Request   chan Req
	Done      <-chan Result
	Free      chan<- []byte
	Handle    chan error
	stop      chan struct{}
	finished  chan struct{}
	closeOnce sync.Once
	closeErr  error
}

func NewPrefetcher(path string, size uint, budget uint, capacity uint) (*Prefetcher, error) {
	max_int := uint(^uint(0) >> 1)
	if size == 0 || size > max_int || capacity > max_int {
		return nil, hdiffgo.ErrInvalidArgument
	}
	depth := int(min(budget/size, 4))
	if depth < 2 {
		return nil, hdiffgo.ErrInvalidArgument
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	req := make(chan Req, int(max(capacity, 2)))
	done := make(chan Result, depth)
	free := make(chan []byte, depth+1)
	handle := make(chan error, 1)
	stop := make(chan struct{})
	finished := make(chan struct{})
	for range depth {
		free <- make([]byte, size)
	}
	go func() {
		defer close(finished)
		defer close(handle)
		defer close(done)
		err := func() error {
			for {
				var r Req
				var buffer []byte
				var ok bool
				select {
				case <-stop:
					return nil
				case r, ok = <-req:
					if !ok {
						return nil
					}
				}
				select {
				case <-stop:
					return nil
				case buffer, ok = <-free:
					if !ok {
						return nil
					}
				}
				var result Result
				if r.b > max_int || r.a > 1<<63-1 {
					result.Err = hdiffgo.ErrInvalidArgument
				} else {
					if uint(len(buffer)) < r.b {
						buffer = append(buffer, make([]byte, int(r.b)-len(buffer))...)
					}
					_, err := f.ReadAt(buffer[:r.b], int64(r.a))
					if err == io.EOF {
						err = io.ErrUnexpectedEOF
					}
					result = Result{Data: buffer[:r.b], Err: err}
					if err != nil {
						result.Data = nil
					}
				}
				select {
				case <-stop:
					return nil
				case done <- result:
				}
				if result.Err != nil {
					return result.Err
				}
			}
		}()
		close_err := f.Close()
		if err == nil {
			err = close_err
		}
		handle <- err
	}()
	return &Prefetcher{Request: req, Done: done, Free: free, Handle: handle, stop: stop, finished: finished}, nil
}

func (p *Prefetcher) Submit(pos uint64, len uint) {
	if p.Request != nil {
		select {
		case <-p.stop:
		case <-p.finished:
		case p.Request <- Req{pos, len}:
		}
	}
}

func (p *Prefetcher) Next() ([]byte, error) {
	buf, ok := <-p.Done
	if !ok {
		return nil, io.ErrUnexpectedEOF
	}
	if buf.Err != nil {
		return nil, buf.Err
	}
	return buf.Data, nil
}

func (p *Prefetcher) Recycle(buffer []byte) {
	select {
	case <-p.stop:
	case <-p.finished:
	case p.Free <- buffer:
	default:
	}
}

func (p *Prefetcher) Close() error {
	p.closeOnce.Do(func() {
		close(p.stop)
		p.closeErr = <-p.Handle
		<-p.finished
		for range p.Done {
		}
	})
	return p.closeErr
}
