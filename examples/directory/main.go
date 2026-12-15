package main

import (
	_ "embed"
	"fmt"
	"log"
	"sort"
	"strings"

	"github.com/aesterial/hdiff-go/patch"
)

//go:embed update.hdiff
var update []byte

func main() {
	old := patch.Directory{
		"version.txt":     []byte("Release 1\n"),
		"assets/logo.txt": []byte("Reused data\n"),
	}
	updated, err := patch.ApplyDirectory(old, update)
	if err != nil {
		log.Fatal(err)
	}
	names := make([]string, 0, len(updated))
	for name := range updated {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if strings.HasSuffix(name, "/") {
			fmt.Printf("%s (empty directory)\n", name)
		} else {
			fmt.Printf("%s: %q\n", name, updated[name])
		}
	}
}
