package hdiffgo

import (
	"bytes"
	"compress/flate"
	"errors"
	"io"
	"os"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz/lzma"
)

func TestOpenClipIndependentStored(t *testing.T) {
	diff := bytes.NewReader([]byte("abcdefghijkl"))
	a, err := OpenClip(diff, Zstd, 0, 3, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := OpenClip(diff, CompressionUnsupported, 7, 3, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	first := make([]byte, 1)
	if _, err := a.Read(first); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(b)
	if err != nil || string(got) != "hij" {
		t.Fatalf("%q, %v", got, err)
	}
	got, err = io.ReadAll(a)
	if err != nil || string(got) != "bc" {
		t.Fatalf("%q, %v", got, err)
	}
}

func TestOpenClipCompression(t *testing.T) {
	raw := bytes.Repeat([]byte("hello world"), 8000)
	for _, mode := range []CompressionMode{Zstd, Zlib, Lzma, Lzma2} {
		t.Run(mode.String(), func(t *testing.T) {
			var encoded bytes.Buffer
			switch mode {
			case Zstd:
				w, err := zstd.NewWriter(&encoded)
				if err != nil {
					t.Fatal(err)
				}
				_, _ = w.Write(raw)
				_ = w.Close()
			case Zlib:
				encoded.WriteByte(241)
				w, err := flate.NewWriter(&encoded, 6)
				if err != nil {
					t.Fatal(err)
				}
				_, _ = w.Write(raw)
				_ = w.Close()
			case Lzma:
				var file bytes.Buffer
				w, err := lzma.NewWriter(&file)
				if err != nil {
					t.Fatal(err)
				}
				_, _ = w.Write(raw)
				if err = w.Close(); err != nil {
					t.Fatal(err)
				}
				encoded.WriteByte(5)
				encoded.Write(file.Bytes()[:5])
				encoded.Write(file.Bytes()[13:])
			case Lzma2:
				encoded.WriteByte(22)
				w, err := lzma.NewWriter2(&encoded)
				if err != nil {
					t.Fatal(err)
				}
				_, _ = w.Write(raw)
				if err = w.Close(); err != nil {
					t.Fatal(err)
				}
			}
			data := append(encoded.Bytes(), []byte("must not be read")...)
			clip, err := OpenClip(bytes.NewReader(data), mode, 0, int64(len(raw)), int64(encoded.Len()))
			if err != nil {
				t.Fatal(err)
			}
			defer clip.Close()
			got, err := io.ReadAll(clip)
			if err != nil || !bytes.Equal(got, raw) {
				t.Fatalf("decoded %d bytes: %v", len(got), err)
			}
		})
	}
}

func TestClipTruncationAndBufferedRead(t *testing.T) {
	clip, err := OpenClip(bytes.NewReader([]byte("abc")), NoComp, 0, 4, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = io.ReadAll(clip); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("got %v", err)
	}
	f, err := os.CreateTemp(t.TempDir(), "clip")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	_, _ = f.WriteString("abcdefgh")
	r, n, err := GetClipStream(f, Zstd, 2, 4, 0, true)
	if err != nil || n != 4 {
		t.Fatalf("%d %v", n, err)
	}
	got, err := io.ReadAll(r)
	if err != nil || string(got) != "cdef" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := OpenClip(bytes.NewReader(nil), CompressionUnsupported, 0, 1, 1); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("got %v", err)
	}
}
