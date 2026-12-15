package main

import (
	"log"
	"os"

	hdiffgo "github.com/aesterial/hdiff-go"
	"github.com/aesterial/hdiff-go/patch"
)

func main() {
	if len(os.Args) != 4 {
		log.Fatal("usage: create-files OLD NEW PATCH")
	}
	settings := patch.CreateOptions{
		Format:      patch.HDIFFW26,
		Compression: hdiffgo.Zstd,
		Checksum:    hdiffgo.CheckFadler64,
	}
	if err := patch.CreateFile(os.Args[1], os.Args[2], os.Args[3], settings); err != nil {
		log.Fatal(err)
	}
}
