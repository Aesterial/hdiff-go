package hdiffgo

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"hash/adler32"
	"testing"

	"github.com/zeebo/xxh3"
)

func TestChecksumWireEncoding(t *testing.T) {
	data := []byte("hello world")
	cases := []struct {
		mode CheckMode
		want string
	}{
		{CheckCRC32, "85114a0d"},
		{CheckMD5, "5eb63bbbe01eeed093cb22bb8f5acdc3"},
		{CheckSHA1, "2aae6c35c94fcfb415dbe95f408b9ce91ee846ed"},
		{CheckFadler32, "bca95fd0"},
		{CheckFadler64, "c0e7e8c08509540f"},
		{CheckFadler128, "86ce566199ccd172f66880d788cf09a0"},
	}
	for _, tc := range cases {
		t.Run(tc.mode.String(), func(t *testing.T) {
			h := tc.mode.New()
			h.Append(data[:4])
			h.Append(data[4:])
			got := hex.EncodeToString(h.Finish())
			if got != tc.want {
				t.Fatalf("got %s, want %s", got, tc.want)
			}
		})
	}
	for _, mode := range []CheckMode{CheckXXH3, CheckXXH128} {
		h := mode.New()
		h.Append(data)
		want := binary.LittleEndian.AppendUint64(nil, xxh3.Hash(data))
		if mode == CheckXXH128 {
			sum := xxh3.Hash128(data)
			want = binary.LittleEndian.AppendUint64(nil, sum.Lo)
			want = binary.LittleEndian.AppendUint64(want, sum.Hi)
		}
		if !bytes.Equal(h.Finish(), want) {
			t.Fatalf("%s: wrong byte order", mode)
		}
	}
}

func TestAdlerStreaming(t *testing.T) {
	data := bytes.Repeat([]byte{255, 0, 17, 91}, 50000)
	for _, mode := range []CheckMode{CheckAdler32, CheckAdler64, CheckFadler32, CheckFadler64, CheckFadler128} {
		one, split := mode.New(), mode.New()
		one.Append(data)
		for i := 0; i < len(data); i += 399 {
			split.Append(data[i:min(i+399, len(data))])
		}
		if !bytes.Equal(one.Finish(), split.Finish()) {
			t.Fatalf("%s differs by chunking", mode)
		}
		if mode == CheckAdler32 && binary.LittleEndian.Uint32(one.Finish()) != adler32.Checksum(data) {
			t.Fatal("adler32 mismatch")
		}
	}
}

func TestFastAdlerEmpty(t *testing.T) {
	for _, mode := range []CheckMode{CheckFadler32, CheckFadler64, CheckFadler128} {
		got := mode.New().Finish()
		if got[0] != 1 || !bytes.Equal(got[1:], make([]byte, len(got)-1)) {
			t.Fatalf("%s initial value %x", mode, got)
		}
	}
}
