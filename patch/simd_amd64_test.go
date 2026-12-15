//go:build amd64 && !purego

package patch

import (
	"bytes"
	"testing"

	"golang.org/x/sys/cpu"
)

func TestSIMDImplementations(t *testing.T) {
	implementations := []struct {
		name     string
		add      func(*byte, *byte, uintptr)
		constant func(*byte, uint64, uintptr)
		width    int
	}{
		{"SSE2", addBytesSSE2, addByteSSE2, 16},
	}
	if cpu.X86.HasAVX2 {
		implementations = append(implementations, struct {
			name     string
			add      func(*byte, *byte, uintptr)
			constant func(*byte, uint64, uintptr)
			width    int
		}{"AVX2", addBytesAVX2, addByteAVX2, 32})
	}
	for _, impl := range implementations {
		t.Run(impl.name, func(t *testing.T) {
			for blocks := 1; blocks < 35; blocks++ {
				for offset := 0; offset < 32; offset++ {
					n := blocks * impl.width
					src, got := make([]byte, n+offset+1), make([]byte, n+offset+1)
					for i := range src {
						src[i] = byte(i * 89)
						got[i] = byte(255 - i*73)
					}
					want := bytes.Clone(got)
					impl.add(&got[offset], &src[offset], uintptr(n))
					addBytesGo(want[offset:offset+n], src[offset:offset+n])
					if !bytes.Equal(got, want) {
						t.Fatalf("vector length %d alignment %d", n, offset)
					}
					impl.constant(&got[offset], 0xfdfdfdfdfdfdfdfd, uintptr(n))
					addByteGo(want[offset:offset+n], 253)
					if !bytes.Equal(got, want) {
						t.Fatalf("constant length %d alignment %d", n, offset)
					}
				}
			}
		})
	}
}
