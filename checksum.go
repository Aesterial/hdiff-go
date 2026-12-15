package hdiffgo

import (
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"hash"
	"hash/crc32"
	"strings"

	"github.com/aesterial/hdiff-go/consts"
	"github.com/zeebo/blake3"
	"github.com/zeebo/xxh3"
)

type Checksum interface {
	Append([]byte)
	Finish() []byte
}

type ChecksumMode interface {
	Size() *uint
	New() Checksum
}

type CheckMode byte

const (
	CheckNone CheckMode = iota
	CheckCRC32
	CheckAdler32
	CheckAdler64
	CheckFadler32
	CheckFadler64
	CheckFadler128
	CheckMD5
	CheckSHA1
	CheckSHA256
	CheckSHA512
	CheckBlake3
	CheckXXH3
	CheckXXH128
	CheckUnsupported
)

func ParseMode(str string) CheckMode {
	switch strings.ToLower(strings.TrimSpace(str)) {
	case "", "none", "nochecksum":
		return CheckNone
	case "crc32":
		return CheckCRC32
	case "adler32":
		return CheckAdler32
	case "adler64":
		return CheckAdler64
	case "fadler32":
		return CheckFadler32
	case "fadler64":
		return CheckFadler64
	case "fadler128":
		return CheckFadler128
	case "md5":
		return CheckMD5
	case "sha1":
		return CheckSHA1
	case "sha256":
		return CheckSHA256
	case "sha512":
		return CheckSHA512
	case "blake3":
		return CheckBlake3
	case "xxh3":
		return CheckXXH3
	case "xxh128":
		return CheckXXH128
	default:
		return CheckUnsupported
	}
}

func (c *CheckMode) Byte() *uint {
	var size uint
	switch *c {
	case CheckNone:
		size = 0
	case CheckCRC32, CheckAdler32, CheckFadler32:
		size = 4
	case CheckAdler64, CheckFadler64, CheckXXH3:
		size = 8
	case CheckFadler128, CheckMD5, CheckXXH128:
		size = 16
	case CheckSHA1:
		size = 20
	case CheckSHA256, CheckBlake3:
		size = 32
	case CheckSHA512:
		size = 64
	default:
		return nil
	}
	return &size
}

func (c CheckMode) New() Checksum {
	switch c {
	case CheckCRC32:
		return &CRC32{Hash32: crc32.NewIEEE()}
	case CheckAdler32:
		return &Adler32{a: 1, b: 0}
	case CheckAdler64:
		return &Adler64{a: 1, b: 0}
	case CheckFadler32:
		return &Fadler32{a: 1}
	case CheckFadler64:
		return &Fadler64{a: 1}
	case CheckFadler128:
		return &Fadler128{a: 1}
	case CheckMD5:
		return &DefaultHash{md5.New()}
	case CheckSHA1:
		return &DefaultHash{sha1.New()}
	case CheckSHA256:
		return &DefaultHash{sha256.New()}
	case CheckSHA512:
		return &DefaultHash{sha512.New()}
	case CheckBlake3:
		return &DefaultHash{blake3.New()}
	case CheckXXH3:
		return &XXH3{Hasher: xxh3.New()}
	case CheckXXH128:
		return &XXH128{Hasher: xxh3.New()}
	default:
		return nil
	}
}

type DefaultHash struct {
	hash.Hash
}

func (h *DefaultHash) Append(v []byte) {
	h.Write(v)
}

func (h *DefaultHash) Finish() []byte {
	return h.Sum(nil)
}

type CRC32 struct {
	hash.Hash32
}

func (c *CRC32) Append(v []byte) {
	c.Write(v)
}

func (c *CRC32) Finish() []byte {
	return binary.LittleEndian.AppendUint32(nil, c.Sum32())
}

type Adler32 struct {
	a uint32
	b uint32
}

type Adler64 struct {
	a uint64
	b uint64
}

type Fadler32 struct {
	a uint32
	b uint32
}

type Fadler64 struct {
	a uint64
	b uint64
}

type Fadler128 struct {
	a uint64
	b uint64
}

type Blake3 struct {
	blake3.Hasher
}

func (s *Adler32) Append(v []byte) {
	const base uint32 = 65521
	for len(v) > 0 {
		n := min(len(v), 5552)
		for _, b := range v[:n] {
			s.a += uint32(b)
			s.b += s.a
		}
		s.a %= base
		s.b %= base
		v = v[n:]
	}
}

func (s *Adler32) Finish() []byte {
	return binary.LittleEndian.AppendUint32(nil, s.a|(s.b<<16))
}

func (s *Adler64) Append(v []byte) {
	const base uint64 = 0xFFFFFFFB
	for len(v) > 0 {
		n := min(len(v), 65536)
		for _, b := range v[:n] {
			s.a += uint64(b)
			s.b += s.a
		}
		s.a %= base
		s.b %= base
		v = v[n:]
	}
}

func (s *Adler64) Finish() []byte {
	return binary.LittleEndian.AppendUint64(nil, s.a|(s.b<<32))
}

func (s *Fadler32) Append(v []byte) {
	for _, b := range v {
		s.a = s.a + uint32(consts.Fadler32Table[b])
		s.b = s.b + s.a
	}
}

func (s *Fadler32) Finish() []byte {
	return binary.LittleEndian.AppendUint32(nil, (s.a&0xFFFF)|(s.b<<16))
}

func (s *Fadler64) Append(v []byte) {
	for _, b := range v {
		s.a = s.a + uint64(consts.Fadler64Table[b])
		s.b = s.b + s.a
	}
}

func (s *Fadler64) Finish() []byte {
	return binary.LittleEndian.AppendUint64(nil, uint64(uint32(s.a))|(s.b<<32))
}

func (s *Fadler128) Append(v []byte) {
	for _, b := range v {
		s.a = s.a + consts.Fadler128Table[b]
		s.b = s.a + s.b
	}
}

func (s *Fadler128) Finish() []byte {
	out := make([]byte, 0, 16)
	out = binary.LittleEndian.AppendUint64(out, s.a)
	out = binary.LittleEndian.AppendUint64(out, s.b)
	return out
}

type XXH3 struct {
	*xxh3.Hasher
}

func (h *XXH3) Append(v []byte) {
	_, _ = h.Write(v)
}

func (h *XXH3) Finish() []byte {
	return binary.LittleEndian.AppendUint64(nil, h.Sum64())
}

type XXH128 struct {
	*xxh3.Hasher
}

func (h *XXH128) Append(v []byte) {
	_, _ = h.Write(v)
}

func (h *XXH128) Finish() []byte {
	sum := h.Sum128()
	out := binary.LittleEndian.AppendUint64(nil, sum.Lo)
	return binary.LittleEndian.AppendUint64(out, sum.Hi)
}

func (c CheckMode) String() string {
	names := [...]string{"", "crc32", "adler32", "adler64", "fadler32", "fadler64", "fadler128", "md5", "sha1", "sha256", "sha512", "blake3", "xxh3", "xxh128"}
	if int(c) >= len(names) {
		return "unsupported"
	}
	return names[c]
}

func (c CheckMode) Size() *uint {
	return c.Byte()
}
