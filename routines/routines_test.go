package routines

import (
	"bytes"
	"errors"
	"io"
	"os"
	"testing"
	"time"
)

func complete(t *testing.T, run func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		run()
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("pipeline did not finish")
	}
}

type partialErrorReader struct {
	err  error
	done bool
}

func (r *partialErrorReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, r.err
	}
	r.done = true
	return copy(p, "abc"), r.err
}

type emptyReader struct{}

func (emptyReader) Read([]byte) (int, error) {
	return 0, nil
}

func TestAsyncReaderTerminalErrors(t *testing.T) {
	failure := errors.New("read failed")
	for _, source := range []io.Reader{bytes.NewReader([]byte("abc")), &partialErrorReader{err: failure}, emptyReader{}} {
		a, err := NewAsyncReader(source, Config{BufferSize: 5, Depth: 2})
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(a)
		switch source.(type) {
		case *bytes.Reader:
			if string(got) != "abc" || err != nil {
				t.Fatalf("%q %v", got, err)
			}
		case *partialErrorReader:
			if string(got) != "abc" || !errors.Is(err, failure) {
				t.Fatalf("%q %v", got, err)
			}
		case emptyReader:
			if !errors.Is(err, io.ErrNoProgress) {
				t.Fatalf("got %v", err)
			}
		}
		if n, err := a.Read(make([]byte, 1)); n != 0 || err != io.EOF {
			t.Fatalf("exhausted read: %d %v", n, err)
		}
		complete(t, func() {
			if err := a.Close(); err != nil {
				t.Error(err)
			}
			_ = a.Close()
		})
	}
}

func TestAsyncReaderEarlyClose(t *testing.T) {
	a, err := NewAsyncReader(bytes.NewReader(bytes.Repeat([]byte("x"), 10000)), Config{BufferSize: 16, Depth: 2})
	if err != nil {
		t.Fatal(err)
	}
	complete(t, func() {
		_ = a.Close()
	})
}

type testWriter struct {
	bytes.Buffer
	writeErr error
	closeErr error
	short    bool
	closes   int
}

func (w *testWriter) Write(p []byte) (int, error) {
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	if w.short {
		return len(p) - 1, nil
	}
	return w.Buffer.Write(p)
}

func (w *testWriter) Close() error {
	w.closes++
	return w.closeErr
}

func TestAsyncWriterRoundTrip(t *testing.T) {
	for _, depth := range []uint{0, 1, 3} {
		w := &testWriter{}
		a := NewAsyncWriter(w, Config{BufferSize: 17, Depth: depth})
		want := bytes.Repeat([]byte("hello world"), 500)
		complete(t, func() {
			for i := 0; i < len(want); i += 31 {
				p := want[i:min(i+31, len(want))]
				if n, err := a.Write(p); err != nil || n != len(p) {
					t.Errorf("%d %v", n, err)
					return
				}
			}
			if err := a.Finish(); err != nil {
				t.Error(err)
			}
			if err := a.Close(); err != nil {
				t.Error(err)
			}
		})
		if !bytes.Equal(w.Bytes(), want) || w.closes != 1 {
			t.Fatalf("depth %d: %d bytes, %d closes", depth, w.Len(), w.closes)
		}
		if _, err := a.Write([]byte("x")); err != io.ErrClosedPipe {
			t.Fatal(err)
		}
	}
}

func TestAsyncWriterErrorsAndEarlyClose(t *testing.T) {
	failure := errors.New("write failed")
	for _, w := range []*testWriter{{writeErr: failure}, {closeErr: failure}, {short: true}} {
		a := NewAsyncWriter(w, Config{BufferSize: 8, Depth: 2})
		complete(t, func() {
			_, write_err := a.Write(bytes.Repeat([]byte("x"), 1000))
			close_err := a.Close()
			want := failure
			if w.short {
				want = io.ErrShortWrite
			}
			if !errors.Is(close_err, want) {
				t.Errorf("write=%v close=%v want=%v", write_err, close_err, want)
			}
		})
		if w.closes != 1 {
			t.Fatalf("%d closes", w.closes)
		}
	}
	w := &testWriter{}
	a := NewAsyncWriter(w, Config{BufferSize: 8, Depth: 2})
	complete(t, func() {
		_, _ = a.Write([]byte("abc"))
		_ = a.Close()
	})
	if w.String() != "abc" {
		t.Fatalf("close discarded %q", w.String())
	}
}

func TestConfigAndOptions(t *testing.T) {
	o := DefaultOptions().WithThreads(8).WithThreads(2)
	if o.Threads != 2 {
		t.Fatal("WithThreads cannot reduce thread count")
	}
	cfg := o.Config(256 * 1024)
	if cfg.BufferSize != 256*1024 || cfg.Depth != 8 || !cfg.IsAsync() {
		t.Fatalf("%+v", cfg)
	}
	if cfg := ConfigFromBudget(4, 1, 256*1024); cfg.IsAsync() {
		t.Fatalf("budget exceeded: %+v", cfg)
	}
}

func TestPrefetchLengthAndEarlyClose(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "old")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("abcdefgh")
	_ = f.Close()
	p, err := NewPrefetcher(f.Name(), 8, 32, 4)
	if err != nil {
		t.Fatal(err)
	}
	p.Submit(2, 3)
	got, err := p.Next()
	if err != nil || string(got) != "cde" {
		t.Fatalf("%q %v", got, err)
	}
	p.Recycle(got)
	complete(t, func() {
		_ = p.Close()
		_ = p.Close()
	})
}
