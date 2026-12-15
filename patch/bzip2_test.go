package patch

import (
	"bytes"
	"errors"
	"io"
	"runtime"
	"strconv"
	"testing"
	"time"

	hdiffgo "github.com/aesterial/hdiff-go"
	"github.com/aesterial/hdiff-go/routines"
)

func TestBzip2BlocksAndMembers(t *testing.T) {
	want := make([]byte, 1200000)
	for i := range want {
		want[i] = byte(i*73 + i/65536*19)
	}
	for _, name := range []string{"blocks", "members"} {
		data := readFixture(t, "bzip2_"+name+".bz2")
		for _, workers := range []int{2, 4} {
			t.Run(name+"/"+strconv.Itoa(workers), func(t *testing.T) {
				reader := newBzip2Reader(io.NewSectionReader(bytes.NewReader(data), 0, int64(len(data))), int64(len(want)), workers)
				defer reader.Close()
				got, err := io.ReadAll(reader)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got, want) {
					t.Fatal("decoded blocks are missing or out of order")
				}
				if err := reader.Close(); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestBzip2RejectsCorruption(t *testing.T) {
	data := readFixture(t, "bzip2_blocks.bz2")
	block_crc, stream_crc := bytes.Clone(data), bytes.Clone(data)
	block_crc[10] ^= 1
	stream_crc[len(stream_crc)-2] ^= 128
	cases := []struct {
		name    string
		data    []byte
		rawSize int64
	}{
		{"block CRC", block_crc, 1200000},
		{"stream CRC", stream_crc, 1200000},
		{"truncated trailer", data[:len(data)-1], 1200000},
		{"truncated block", data[:len(data)/2], 1200000},
		{"short raw size", data, 1199999},
		{"long raw size", data, 1200001},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reader := newBzip2Reader(io.NewSectionReader(bytes.NewReader(tc.data), 0, int64(len(tc.data))), tc.rawSize, 4)
			defer reader.Close()
			_, err := io.Copy(io.Discard, reader)
			if errors.Join(err, reader.Close()) == nil {
				t.Fatal("invalid bzip2 stream accepted")
			}
		})
	}
}

func TestBzip2Close(t *testing.T) {
	data := readFixture(t, "bzip2_blocks.bz2")
	for _, prefix := range []int64{0, 1, 100001} {
		t.Run(strconv.FormatInt(prefix, 10), func(t *testing.T) {
			done := make(chan error, 1)
			go func() {
				reader := newBzip2Reader(io.NewSectionReader(bytes.NewReader(data), 0, int64(len(data))), 1200000, 4)
				_, err := io.CopyN(io.Discard, reader, prefix)
				done <- errors.Join(err, reader.Close(), reader.Close())
			}()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("early Close did not stop bzip2 workers")
			}
		})
	}
}

func TestBzip2PayloadWorkers(t *testing.T) {
	previous := runtime.GOMAXPROCS(4)
	defer runtime.GOMAXPROCS(previous)
	data := readFixture(t, "bzip2_blocks.bz2")
	cases := []struct {
		options routines.Options
		workers int
	}{
		{routines.Options{Threads: 4, Budget: 64 << 20}, 4},
		{routines.Options{Threads: 1, Budget: 64 << 20}, 0},
		{routines.Options{Threads: 4, Budget: 64 << 10}, 0},
	}
	for _, tc := range cases {
		reader, err := openPayloadReader(bytes.NewReader(data), hdiffgo.Bz2, 0, 1200000, int64(len(data)), tc.options, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close()
		workers := 0
		if parallel, ok := reader.clip.(*bzip2Reader); ok {
			workers = parallel.workers
		}
		if workers != tc.workers {
			t.Fatalf("threads=%d budget=%d: got %d workers, want %d", tc.options.Threads, tc.options.Budget, workers, tc.workers)
		}
		_, err = io.Copy(io.Discard, reader)
		if err := errors.Join(err, reader.Close()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestApplyBzip2(t *testing.T) {
	diff := readFixture(t, "bzip2_H13.hdiff")
	old := bytes.Repeat([]byte{1}, 4*360000)
	want := bytes.Repeat([]byte("abcdEEMU"), 360000)
	bad_crc := bytes.Clone(diff)
	bad_crc[len(bad_crc)-2] ^= 128
	for _, options := range []routines.Options{{Threads: 1}, {Threads: 4, Budget: 64 << 20}, {Threads: 4, Budget: 64 << 10}} {
		got, err := Apply(old, diff, options)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("threads=%d budget=%d: patched bytes differ", options.Threads, options.Budget)
		}
		if _, err := Apply(old, bad_crc, options); err == nil {
			t.Fatalf("threads=%d budget=%d: stream CRC accepted", options.Threads, options.Budget)
		}
	}
	sentinel := errors.New("writer failed")
	done := make(chan error, 1)
	go func() {
		done <- ApplyTo(bytes.NewReader(old), int64(len(old)), bytes.NewReader(diff), int64(len(diff)), failureWriter{sentinel}, routines.Options{Threads: 4, Budget: 64 << 20})
	}()
	select {
	case err := <-done:
		if !errors.Is(err, sentinel) {
			t.Fatalf("writer error: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("writer failure did not stop bzip2 workers")
	}
}

func BenchmarkApplyBzip2(b *testing.B) {
	diff := readFixture(b, "bzip2_H13.hdiff")
	old := bytes.Repeat([]byte{1}, 4*360000)
	for _, threads := range []uint{1, 4} {
		b.Run("threads="+strconv.Itoa(int(threads)), func(b *testing.B) {
			options := routines.Options{Threads: threads, Budget: 64 << 20}
			b.SetBytes(8 * 360000)
			b.ReportAllocs()
			for b.Loop() {
				if err := ApplyTo(bytes.NewReader(old), int64(len(old)), bytes.NewReader(diff), int64(len(diff)), io.Discard, options); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
