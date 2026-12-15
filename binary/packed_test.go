package binary

import (
	"bytes"
	"errors"
	"io"
	"math"
	"testing"
)

func pack(n uint64) []byte {
	var b [10]byte
	i := 9
	b[i] = byte(n & 127)
	for n >>= 7; n != 0; n >>= 7 {
		i--
		b[i] = byte(n&127) | 128
	}
	return append([]byte(nil), b[i:]...)
}

func TestPackedIntegers(t *testing.T) {
	for _, want := range []int64{0, 127, 128, 16384, math.MaxInt64} {
		data := pack(uint64(want))
		pos := 0
		a, err := ReadLong7Bit(bytes.NewReader(data))
		if err != nil || a != want {
			t.Fatalf("reader %d %v", a, err)
		}
		b, err := ReadLong7BitSlice(data, &pos)
		if err != nil || b != want || pos != len(data) {
			t.Fatalf("slice %d %v", b, err)
		}
	}
	for _, data := range [][]byte{{128}, pack(1 << 63), bytes.Repeat([]byte{255}, 11)} {
		if _, err := ReadLong7Bit(bytes.NewReader(data)); err == nil {
			t.Fatalf("accepted %x", data)
		}
		pos := 0
		if _, err := ReadLong7BitSlice(data, &pos); err == nil {
			t.Fatalf("slice accepted %x", data)
		}
	}
}

func TestRelativePairs(t *testing.T) {
	data := append(pack(1000), []byte{0x43, 0x74}...)
	data = append(data, 0, 0x80|2)
	got, err := ReadPairIndex(bytes.NewReader(data), 2, 2000, 2000)
	if err != nil {
		t.Fatal(err)
	}
	if got[0] != (PairIndex{1000, 500}) || got[1] != (PairIndex{1001, 499}) {
		t.Fatalf("%+v", got)
	}
	if _, err := ReadPairIndex(bytes.NewReader([]byte{0, 0x81}), 1, 10, 10); err == nil {
		t.Fatal("accepted negative index")
	}
	if _, err := addRelative(math.MaxInt64, 0, false); !errors.Is(err, ErrIntOverflow) {
		t.Fatal(err)
	}
}

func TestPathsRequireTerminators(t *testing.T) {
	got, err := ReadPaths(bytes.NewReader([]byte("a\x00b\x00")), 4, 2)
	if err != nil || len(got) != 2 || got[1] != "b" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := ReadPaths(bytes.NewReader([]byte("a\x00b")), 3, 2); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
	if _, err := ReadStringToNull(bytes.NewReader([]byte("abc"))); err == nil {
		t.Fatal("accepted unterminated string")
	}
}
