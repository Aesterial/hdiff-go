package main

import (
	"fmt"
	"log"

	"github.com/aesterial/hdiff-go/patch"
)

func main() {
	old := patch.Directory{"message.txt": []byte("Hello!\n")}
	want := patch.Directory{
		"message.txt": []byte("Hello from KrDiff!\n"),
		"added.txt":   []byte("Created in memory.\n"),
		"empty/":      nil,
	}
	diff, err := patch.CreateKrDirectory(old, want)
	if err != nil {
		log.Fatal(err)
	}
	updated, err := patch.ApplyKrDirectory(old, diff)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("KrDiff: %d bytes, %d output entries\n", len(diff), len(updated))
	fmt.Print(string(updated["message.txt"]))
}
