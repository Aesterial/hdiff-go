package patch

import (
	"bytes"
	"strconv"
	"testing"
)

func TestByteAddition(t *testing.T) {
	for size := 0; size < 513; size++ {
		for _, offset := range []int{0, 1, 7, 15, 31} {
			src := make([]byte, size+offset)
			initial := make([]byte, size+offset)
			for i := range src {
				src[i] = byte(i*73 + 17)
				initial[i] = byte(i*31 + 201)
			}
			got, want := bytes.Clone(initial), bytes.Clone(initial)
			addBytes(got[offset:], src[offset:])
			addBytesGo(want[offset:], src[offset:])
			if !bytes.Equal(got, want) {
				t.Fatalf("addition size=%d offset=%d", size, offset)
			}
			for _, value := range []byte{0, 1, 127, 255} {
				copy(got, initial)
				copy(want, initial)
				addByte(got[offset:], value)
				addByteGo(want[offset:], value)
				if !bytes.Equal(got, want) {
					t.Fatalf("constant size=%d offset=%d value=%d", size, offset, value)
				}
			}
			copy(got, initial)
			copy(want, initial)
			addBytes(got[offset:], got[offset:])
			addBytesGo(want[offset:], want[offset:])
			if !bytes.Equal(got, want) {
				t.Fatal("alias addition differs")
			}
		}
	}
}

func BenchmarkAddBytes(b *testing.B) {
	for _, size := range []int{64, 4096, 256 << 10, 8 << 20} {
		for name, add := range map[string]func([]byte, []byte){"Go": addBytesGo, "SIMD": addBytes} {
			b.Run(strconv.Itoa(size)+"/"+name, func(b *testing.B) {
				dst, src := make([]byte, size), make([]byte, size)
				b.SetBytes(int64(size))
				b.ReportAllocs()
				for b.Loop() {
					add(dst, src)
				}
			})
		}
	}
}

func BenchmarkAddByte(b *testing.B) {
	for _, size := range []int{64, 4096, 256 << 10} {
		for name, add := range map[string]func([]byte, byte){"Go": addByteGo, "SIMD": addByte} {
			b.Run(strconv.Itoa(size)+"/"+name, func(b *testing.B) {
				dst := make([]byte, size)
				b.SetBytes(int64(size))
				b.ReportAllocs()
				for b.Loop() {
					add(dst, 17)
				}
			})
		}
	}
}
