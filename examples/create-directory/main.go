package main

import (
	"fmt"
	"log"

	hdiffgo "github.com/aesterial/hdiff-go"
	"github.com/aesterial/hdiff-go/patch"
)

func main() {
	old := patch.Directory{
		"version.txt":     []byte("Release 1\n"),
		"assets/logo.txt": []byte("Reused data\n"),
	}
	updated := patch.Directory{
		"version.txt":     []byte("Release 2\n"),
		"assets/data.txt": []byte("New data\n"),
		"assets/icon.txt": old["assets/logo.txt"],
		"empty/":          nil,
	}
	settings := patch.CreateOptions{
		Format:      patch.HDIFFSF20,
		Compression: hdiffgo.Zstd,
		Checksum:    hdiffgo.CheckFadler64,
	}
	diff, err := patch.CreateDirectory(old, updated, settings)
	if err != nil {
		log.Fatal(err)
	}
	result, err := patch.ApplyDirectory(old, diff)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("HDIFF19 %d bytes, %d output entries\n", len(diff), len(result))
	fmt.Print(string(result["version.txt"]))
}
