package main

import (
	"bytes"
	"fmt"
	"log"

	hdiffgo "github.com/aesterial/hdiff-go"
	"github.com/aesterial/hdiff-go/patch"
)

func main() {
	old := []byte("Release 1\nShared data\n")
	new_data := []byte("Release 2\nShared data\nNew record\n")
	for _, settings := range []patch.CreateOptions{
		{Format: patch.HDIFF13, Compression: hdiffgo.Zstd},
		{Format: patch.HDIFFSF20, Compression: hdiffgo.Bz2},
		{Format: patch.HDIFFW26, Checksum: hdiffgo.CheckFadler64},
		{Format: patch.BSDIFF40},
		{Format: patch.BSDIFF43},
		{Format: patch.VCDIFF},
		{Format: patch.Xdelta3, Secondary: "lzma"},
		{Format: patch.OpenVCDIFF, Interleaved: true, Checksum: hdiffgo.CheckAdler32},
	} {
		diff, err := patch.Create(old, new_data, settings)
		if err != nil {
			log.Fatal(err)
		}
		result, err := patch.Apply(old, diff)
		if err != nil {
			log.Fatal(err)
		}
		if !bytes.Equal(result, new_data) {
			log.Fatalf("%s produced incorrect data", settings.Format)
		}
		fmt.Printf("%s %d bytes\n", settings.Format, len(diff))
	}
}
