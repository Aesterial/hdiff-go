package binary

import (
	"io"
	"os"
	"testing"
)

func TestCombinedStreamBoundaries(t *testing.T) {
	var files []*os.File
	for _, data := range []string{"", "abc", "", "defg", ""} {
		f, err := os.CreateTemp(t.TempDir(), "stream")
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err = f.WriteString(data); err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	s, err := NewStream(files)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(s)
	if err != nil || string(got) != "abcdefg" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err = s.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("read after EOF %v", err)
	}
	if _, err = s.Seek(2, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Write([]byte("1234")); err != nil || n != 4 {
		t.Fatalf("%d %v", n, err)
	}
	buffer := make([]byte, 7)
	if _, err := s.ReadAt(buffer, 0); err != nil || string(buffer) != "ab1234g" {
		t.Fatalf("%q %v", buffer, err)
	}
	if pos, _ := s.Seek(0, io.SeekCurrent); pos != 6 {
		t.Fatalf("ReadAt changed seek position: %d", pos)
	}
	if n, err := s.Write([]byte("xy")); n != 1 || err != io.ErrShortWrite {
		t.Fatalf("short write %d %v", n, err)
	}
	if _, err = s.Seek(1<<63-1, io.SeekCurrent); err == nil {
		t.Fatal("accepted overflowing seek")
	}
}
