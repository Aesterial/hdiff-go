package main

import (
	_ "embed"
	"fmt"
	"log"

	"github.com/aesterial/hdiff-go/patch"
)

//go:embed update.hdiff
var diff []byte

func main() {
	updated, err := patch.Apply([]byte("Release 1\n"), diff)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Print(string(updated))
}
