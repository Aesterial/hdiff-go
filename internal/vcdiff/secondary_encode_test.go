package vcdiff

import (
	"bytes"
	"errors"
	"math/rand"
	"strconv"
	"testing"
)

func TestSecondaryEncoder(t *testing.T) {
	random := rand.New(rand.NewSource(7349))
	noise := make([]byte, 64)
	random.Read(noise)
	alphabet := make([]byte, 256)
	for i := range alphabet {
		alphabet[i] = byte(i)
	}
	sections := [][]byte{
		append(bytes.Clone(alphabet), bytes.Repeat([]byte("secondary compression\n"), 500)...),
		bytes.Repeat([]byte{0}, 16384),
		bytes.Repeat([]byte("a changed alphabet: 1234567890!"), 700),
	}
	for _, id := range []byte{1, 2, 16} {
		t.Run(strconv.Itoa(int(id)), func(t *testing.T) {
			var encoder SecondaryEncoder
			var decoder secondaryDecoder
			for _, data := range sections {
				before := encoder
				for _, skipped := range [][]byte{nil, noise} {
					encoded, err := encoder.Encode(id, skipped)
					if err != nil || encoded != nil {
						t.Fatalf("unprofitable section: %v", err)
					}
					if encoder != before {
						t.Fatal("declined section changed encoder state")
					}
				}
				encoded, err := encoder.Encode(id, data)
				if err != nil || encoded == nil || len(encoded) >= len(data) {
					t.Fatalf("compressible section: length %d, error %v", len(encoded), err)
				}
				decoded, err := decoder.decode(id, encoded, int64(len(data)))
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(decoded, data) {
					t.Fatal("decoded secondary section differs")
				}
			}
		})
	}
	var encoder SecondaryEncoder
	if _, err := encoder.Encode(255, []byte{1}); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
	if _, err := (*SecondaryEncoder)(nil).Encode(1, []byte{1}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}

func TestSecondaryEncoderAlphabets(t *testing.T) {
	random := rand.New(rand.NewSource(51872))
	for _, size := range []int{1, 2, 7, 22, 256, 4096} {
		for _, alphabet_size := range []int{1, 2, 3, 32, 255, 256} {
			data := make([]byte, size)
			for i := range data {
				data[i] = byte(random.Intn(alphabet_size))
			}
			for _, id := range []byte{1, 2, 16} {
				var encoder SecondaryEncoder
				encoded, err := encoder.Encode(id, data)
				if err != nil {
					t.Fatal(err)
				}
				if encoded == nil {
					continue
				}
				var decoder secondaryDecoder
				decoded, err := decoder.decode(id, encoded, int64(size))
				if err != nil || !bytes.Equal(decoded, data) {
					t.Fatalf("codec=%d size=%d alphabet=%d: %v", id, size, alphabet_size, err)
				}
			}
		}
	}
}

func TestDJWEncoderCodeLimit(t *testing.T) {
	var frequencies [256]uint64
	first, second := 1, 1
	var data []byte
	for symbol := 0; symbol < 24; symbol++ {
		frequencies[symbol] = uint64(first)
		data = append(data, bytes.Repeat([]byte{byte(symbol)}, first)...)
		first, second = second, first+second
	}
	encoding := newDJWEncoding(frequencies[:], 20)
	if _, err := makeDJWHuffman(encoding.lengths, 20); err != nil {
		t.Fatal(err)
	}
	decoded, err := decodeDJW(encodeDJW(data), int64(len(data)))
	if err != nil || !bytes.Equal(decoded, data) {
		t.Fatalf("limited Huffman code: %v", err)
	}
}
