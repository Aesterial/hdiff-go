package routines

import (
	"io"
	"sync"

	hdiffgo "github.com/aesterial/hdiff-go"
)

type AsyncWriter struct {
	Data       chan<- []byte
	Free       <-chan []byte
	Current    []byte
	BufferSize uint
	Handle     chan error
	Failed     bool
	finished   chan struct{}
	finishOnce sync.Once
	finishErr  error
	workerErr  error
	closed     bool
}

func NewAsyncWriter(writer io.WriteCloser, cfg Config) *AsyncWriter {
	max_int := uint(^uint(0) >> 1)
	size, depth := cfg.BufferSize, cfg.Depth
	if size == 0 || size > max_int {
		size = 256 * 1024
	}
	if depth > max_int-1 {
		depth = 0
	}
	buffers := max(depth, 2)
	data := make(chan []byte, buffers-2)
	free := make(chan []byte, buffers-1)
	for range buffers - 1 {
		free <- make([]byte, 0, size)
	}
	handle := make(chan error, 1)
	finished := make(chan struct{})
	a := &AsyncWriter{Data: data, Free: free, Current: make([]byte, 0, size), BufferSize: size, Handle: handle, finished: finished}
	go func() {
		var err error
		if writer == nil {
			err = hdiffgo.ErrInvalidArgument
		} else {
			for buffer := range data {
				n, write_err := writer.Write(buffer)
				if write_err != nil {
					err = write_err
					break
				}
				if n != len(buffer) {
					err = io.ErrShortWrite
					break
				}
				select {
				case free <- buffer:
				default:
				}
			}
			if close_err := writer.Close(); err == nil {
				err = close_err
			}
		}
		a.workerErr = err
		handle <- err
		close(finished)
	}()
	return a
}

func (a *AsyncWriter) Buffer() []byte {
	select {
	case buffer := <-a.Free:
		return buffer[:0]
	case <-a.finished:
		return nil
	}
}

func (a *AsyncWriter) push() error {
	if len(a.Current) == 0 {
		return nil
	}
	select {
	case <-a.finished:
		a.Failed = true
		if a.workerErr != nil {
			return a.workerErr
		}
		return io.ErrClosedPipe
	case a.Data <- a.Current:
		a.Current = a.Buffer()
		return nil
	}
}

func (a *AsyncWriter) Finish() error {
	a.finishOnce.Do(func() {
		a.closed = true
		if err := a.push(); err != nil {
			a.finishErr = err
		}
		close(a.Data)
		<-a.finished
		if a.finishErr == nil {
			a.finishErr = a.workerErr
		}
		a.Failed = a.finishErr != nil
		a.Current = nil
	})
	return a.finishErr
}

func (a *AsyncWriter) Write(buffer []byte) (int, error) {
	if a.closed {
		return 0, io.ErrClosedPipe
	}
	select {
	case <-a.finished:
		a.Failed = true
		return 0, a.workerErr
	default:
	}
	total := 0
	for len(buffer) > 0 {
		space := int(a.BufferSize) - len(a.Current)
		n := min(space, len(buffer))
		a.Current = append(a.Current, buffer[:n]...)
		buffer = buffer[n:]
		total += n
		if len(a.Current) == int(a.BufferSize) {
			if err := a.push(); err != nil {
				return total, err
			}
		}
	}
	return total, nil
}

func (a *AsyncWriter) Close() error {
	return a.Finish()
}

var _ io.WriteCloser = (*AsyncWriter)(nil)
