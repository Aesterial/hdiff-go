package main

import (
	"log"
	"os"

	"github.com/aesterial/hdiff-go/patch"
)

func main() {
	if len(os.Args) != 4 {
		log.Fatal("usage: files OLD PATCH OUTPUT")
	}
	if err := patch.ApplyFile(os.Args[1], os.Args[2], os.Args[3]); err != nil {
		log.Fatal(err)
	}
}
