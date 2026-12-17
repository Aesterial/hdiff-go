<div align="center">
  <img src=".github/assets/logo.svg" width="160" alt="">

# hdiff-go

[![Go Reference](https://pkg.go.dev/badge/github.com/aesterial/hdiff-go/patch.svg)](https://pkg.go.dev/github.com/aesterial/hdiff-go/patch)
[![Go 1.25+](https://img.shields.io/badge/Go-1.25%2B-007d9c?labelColor=5c5c5c)](go.mod)
![No cgo required](https://img.shields.io/badge/cgo-free-007d9c?labelColor=5c5c5c)
[![Examples](https://img.shields.io/badge/Examples-007d9c?logo=github&logoColor=white)](#examples)

</div>

hdiff-go creates and applies HDiffPatch, BSDiff, VCDIFF and KrDiff patches
in Go. You can patch a file on disk or build an update for a whole directory
from a map of paths to bytes.

The library requires Go 1.25 or later. It runs without cgo or external patch tools.

## <img src=".github/assets/native.svg" width="21" alt=""> Quick start

```sh
go get github.com/aesterial/hdiff-go/patch
```

```go
package main

import (
	"fmt"
	"log"

	"github.com/aesterial/hdiff-go/patch"
)

func main() {
	old := []byte("channel=stable\nversion=1.2.0\n")
	next := []byte("channel=stable\nversion=1.2.1\n")

	diff, err := patch.Create(old, next)
	if err != nil {
		log.Fatal(err)
	}

	updated, err := patch.Apply(old, diff)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Print(string(updated))
}
```

`Create` defaults to HDIFF13 with Zstandard. If you already have a patch,
call `Apply` with the exact version it was built against. The decoder reads
the format from the patch header.

HDIFF13 and BSDiff don't include a checksum of the reconstructed file.
If you ship updates, check the result against the hash in your release manifest.

## Examples

Run these [examples](examples) from the repository root. Each one includes its own data.

| Example | Command |
| --- | --- |
| [Apply a patch to a byte slice](examples/buffers/main.go) | `go run ./examples/buffers` |
| [Compare patch sizes across eight formats](examples/create/main.go) | `go run ./examples/create` |
| [Build an HDIFF19 patch in memory](examples/create-directory/main.go) | `go run ./examples/create-directory` |
| [Apply a directory patch and list the files](examples/directory/main.go) | `go run ./examples/directory` |
| [Create and apply a KrDiff patch](examples/krdiff/main.go) | `go run ./examples/krdiff` |

### Files on disk

Use [`create-files`](examples/create-files/main.go) to make an HDIFFW26 patch,
then [`files`](examples/files/main.go) to reconstruct the new file from the old one.

```sh
dir=$(mktemp -d)
printf 'Release 1\n' > "$dir/old"
printf 'Release 2\n' > "$dir/new"

go run ./examples/create-files "$dir/old" "$dir/new" "$dir/update.hdiff"
go run ./examples/files "$dir/old" "$dir/update.hdiff" "$dir/restored"
cmp "$dir/new" "$dir/restored"
```

If the files match, `cmp` exits silently.

### <img src=".github/assets/directory.svg" width="21" alt=""> Directories in memory

If your build service keeps releases in object storage, you can pass the
file contents directly to `CreateDirectory`. There's no need to write either
release to disk first.

```go
old := patch.Directory{
	"version.txt": []byte("1.2.0\n"),
	"data/en.txt": []byte("Play\nQuit\n"),
}
next := patch.Directory{
	"version.txt": []byte("1.2.1\n"),
	"lang/en.txt": old["data/en.txt"],
	"lang/fr.txt": []byte("Jouer\nQuitter\n"),
	"cache/":      nil,
}

diff, err := patch.CreateDirectory(old, next)
if err != nil {
	log.Fatal(err)
}

updated, err := patch.ApplyDirectory(old, diff)
if err != nil {
	log.Fatal(err)
}
fmt.Print(string(updated["lang/fr.txt"]))
```

Here `data/en.txt` moved to `lang/en.txt`. HDIFF19 records where to copy
the file from, so the patch doesn't have to carry the English text again.
Paths are relative and use `/`. A trailing slash marks an empty directory.

The default directory patch contains an HDIFF13 payload with Zstandard and
uses Fadler64 checksums. See the [directory example](examples/create-directory/main.go)
for a version that uses HDIFFSF20.

## <img src=".github/assets/stream.svg" width="21" alt=""> Files and streams

| What you have | Create a patch | Apply a patch |
| --- | --- | --- |
| Byte slices | `Create` | `Apply` |
| File paths | `CreateFile` | `ApplyFile` |
| Two `io.ReaderAt` inputs and an `io.Writer` | `CreateTo` | `ApplyTo` |
| Directories in memory | `CreateDirectory` | `ApplyDirectory` |
| Directories on disk | `CreateDirectoryFiles` | `ApplyDirectoryFiles` |

For large files, `ApplyTo` writes the result as it goes. Pass the size of each
input in bytes and keep both readers open until the call returns. VCDIFF
patches that copy from earlier output windows can require that data to stay
in memory. On the creation side, `CreateFile` and `CreateTo` hold both inputs
and the generated patch in memory.

`ApplyFile` writes to a temporary file and replaces the destination on success.
Directory updates write files as they go and leave unrelated files in place.
For an exact copy of a release, start with an empty directory outside the
source tree and publish it only after the call succeeds.

## <img src=".github/assets/formats.svg" width="21" alt=""> Formats

The library reads and writes all of the formats below. To create an Xdelta3
patch with LZMA, pass `patch.CreateOptions{Format: patch.Xdelta3, Secondary: "lzma"}`
as the third argument to `patch.Create`.

| Format | Details |
| --- | --- |
| `HDIFF13`, `HDIFFSF20`, `HDIFFW26` | File patches with separate sections, steps or windows, respectively |
| `HDIFF19` | Directory patch containing one of the three file formats above |
| `BSDIFF40` | Three Bzip2 streams |
| `ENDSLEY/BSDIFF43` | Use `patch.BSDIFF43`. Set `Raw: true` for an uncompressed body |
| `VCDIFF` | [RFC 3284](https://www.rfc-editor.org/rfc/rfc3284.html) with the default code table for encoding |
| `Xdelta3` | Optional application header and secondary compression with LZMA, DJW or FGK |
| `Open-VCDIFF` | Separate or interleaved sections, with optional Adler-32 |
| `KrDiff` | Directory patches with Zstandard and per-file Fadler64 checksums |

Passing `patch.CreateOptions{}` replaces the defaults. For HDIFF13, that
turns compression off. To keep Zstandard, import the [root package](compression.go)
as `hdiffgo` and set `Compression: hdiffgo.Zstd`. Other HDiffPatch codecs
include zlib, Bzip2, LZMA, LZMA2, LZ4, Brotli and [TinyUZ](https://github.com/Aesterial/tinyuz-go).
For TinyUZ, use `Compression: hdiffgo.TinyUZ` or `-compression tuz` in the CLI.
The CLI also accepts `tinyuz` and writes `tuz` in the patch header.

The [format examples](examples/create/main.go) show the options for each file
format. For [KrDiff](examples/krdiff/main.go), call `ApplyKrDirectory` or
`ApplyKrDirectoryFiles` explicitly. KrDiff shares its signature with HDIFF19.

## <img src=".github/assets/concurrency.svg" width="21" alt=""> Applying large patches

By default, the patcher uses one thread and a 64 MiB buffer budget. To let
the Bzip2 decoder work on several blocks at once, pass options from
[`routines`](routines/options.go) as the last argument.

```go
options := routines.Options{Threads: 4, Budget: 64 << 20}
if err := patch.ApplyFile("old.bin", "update.hdiff", "new.bin", options); err != nil {
	log.Fatal(err)
}
```

`Budget` controls buffers and worker count. Total memory use can exceed it.
On amd64, the patcher uses SSE2 or AVX2 for byte addition in RLE and BSDiff.
Build with `-tags=purego` to use the portable Go implementation.

## <img src=".github/assets/simd.svg" width="21" alt=""> Benchmarks

On the same two files, switching from `hdiffz -m` to `hdiffz -s` cut the
time to create an HDIFF13 patch from about 50 ms to 10 ms. Both modes look
for matching blocks. The `-m` mode then uses a suffix array to find matches
the first pass missed. Go uses a [hash table of eight-byte sequences](patch/match.go).

| Encoder | Creation time, raw | Patch size, raw | Creation time, Zstd | Patch size, Zstd |
| --- | ---: | ---: | ---: | ---: |
| `hdiffz -m` | 49.83 ms | 525,298 B | 50.69 ms | 332,735 B |
| `hdiffz -s` | 9.91 ms | 525,298 B | 10.87 ms | 332,735 B |
| hdiff-go | 11.95 ms | 525,298 B | 19.29 ms | 524,569 B |

All three encoders produced **identical uncompressed patches** on this pair
of 2 MiB files. With Zstd, Go stored the largest section uncompressed because
its encoder couldn't make that section smaller.

The extra search in `-m` can pay off. When we changed every seventh byte of
the same input, the uncompressed patch was 749,005 bytes with `-m` and
2,097,185 bytes with both `-s` and Go.

These are single-threaded CLI timings on a Ryzen 5 7640HS running Linux
amd64, Go 1.25.0 and HDiffPatch 5.1.3. They include process startup and file
I/O. The table shows the median of five measurements of three runs each.

The [benchmark suite](patch/compare_benchmark_test.go) measures patch creation
and application across nine format and compression combinations. It runs
`hdiffz` with `-m`. We tested `-s` separately on the same [inputs](patch/compare_test.go).

## Command line

The optional [CLI](cmd/hdiff) uses the same library. From the repository root,
you can build it and try a file update with the bundled example.

```sh
go build -o hdiff ./cmd/hdiff
printf 'Release 1\n' > old.bin
./hdiff -info examples/buffers/update.hdiff
./hdiff old.bin examples/buffers/update.hdiff new.bin
cat new.bin
```

The result is `Release 2`. To create a patch for the same files or for two
release directories, use `-create`.

```sh
./hdiff -create old.bin new.bin update.hdiff
./hdiff -create -format Xdelta3 -secondary lzma old.bin new.bin update.xdelta
./hdiff -create old-dir new-dir tree.hdiff
./hdiff -threads 4 -budget 64 old-dir tree.hdiff restored-dir
```

## Tests

```sh
go test ./...
go test -race ./...
go test -tags=purego ./...
go vet ./...
```

The regular tests use [fixtures in the repository](patch/testdata).
With `hdiffz` and `hpatchz` on your `PATH`, the compatibility tests also
create patches in one implementation and apply them in the other. They
compare the restored bytes with the expected files.

```sh
go test -count=1 -v -run '^TestHDiffPatch' ./patch
GOMAXPROCS=1 go test -run '^$' -bench '^BenchmarkHDiffPatch$' -benchtime=3x -count=5 ./patch
```

For the separate [Xdelta3 tests](patch/vccreate_test.go), set
`HDIFFPATCH_XDELTA3` to the path of an `xdelta3` build with LZMA, DJW and FGK.

## Credits

hdiff-go started as a port of [hdiffpatch-rs](https://github.com/TwintailTeam/hdiffpatch-rs)
([MIT license](https://github.com/TwintailTeam/hdiffpatch-rs/blob/HEAD/LICENSE)).
The reference implementations are [HDiffPatch](https://github.com/sisong/HDiffPatch),
[BSDiff](https://www.daemonology.net/bsdiff/), [Endsley BSDiff](https://github.com/mendsley/bsdiff),
[Xdelta3](https://github.com/jmacd/xdelta) and [Open-VCDIFF](https://github.com/google/open-vcdiff).
