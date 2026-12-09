// Command mkfixtures writes sample books and a fake Kobo USB volume for the
// end-to-end tests of the app (e2e/).
//
//	mkfixtures -books DIR -volume DIR
//
// The books folder gets EPUBs (with and without covers, one in a series), a
// TXT file, updates/ with a new version of one EPUB, and decide/ with a
// book the library cannot place by itself. The volume looks like a Kobo
// Libra 2 on firmware 4.38 to pairing.
package main

import (
	"flag"
	"fmt"
	"image/color"
	"os"
	"path/filepath"

	"github.com/JonathanJiWu/ebook_sync/internal/kobosim"
	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
)

func main() {
	books := flag.String("books", "", "where to write the sample books")
	vol := flag.String("volume", "", "where to write the fake Kobo volume")
	flag.Parse()
	if err := run(*books, *vol); err != nil {
		fmt.Fprintln(os.Stderr, "mkfixtures:", err)
		os.Exit(1)
	}
}

func run(books, vol string) error {
	if books != "" {
		for _, sub := range []string{"updates", "decide"} {
			if err := os.MkdirAll(filepath.Join(books, sub), 0o755); err != nil {
				return err
			}
		}
		lighthouse := testbooks.Spec{Title: "The Lighthouse Keeper", Author: "Mara Ellison", UniqueID: "urn:uuid:5f0e1a52-7d0c-4a43-9a51-1c2b3d4e5f60",
			Chapters: testbooks.Prose(11, 4, nil), Cover: true, CoverColor: color.RGBA{0x2f, 0x5d, 0x8a, 255}}
		files := map[string][]byte{
			"The Lighthouse Keeper.epub": testbooks.EPUB(lighthouse),
			"Salt and Iron.epub": testbooks.EPUB(testbooks.Spec{Title: "Salt and Iron", Author: "Tomas Reyes", UniqueID: "urn:uuid:8a1d0c3e-2b4f-4c6a-9e8d-7f6a5b4c3d21",
				Chapters: testbooks.Prose(23, 3, nil), Cover: true, CoverColor: color.RGBA{0x8a, 0x4b, 0x2f, 255}, Series: "The Harbour Cycle", SeriesIdx: "1"}),
			"Winter Orchard.epub": testbooks.EPUB(testbooks.Spec{Title: "Winter Orchard", Author: "Ada Lindqvist", UniqueID: "urn:uuid:3c2b1a09-8f7e-4d6c-a5b4-c3d2e1f0a9b8",
				Chapters: testbooks.Prose(37, 3, nil)}),
			"A Field Guide to Small Rivers.epub": testbooks.EPUB(testbooks.Spec{Title: "A Field Guide to Small Rivers", Author: "Noor Haddad", UniqueID: "urn:uuid:0d9c8b7a-6f5e-4d3c-b2a1-908f7e6d5c4b",
				Chapters: testbooks.Prose(41, 2, nil), Cover: true, CoverColor: color.RGBA{0x3d, 0x7a, 0x55, 255}}),
			"Notes from the Harbour - Ines Calder.txt": []byte("Notes from the Harbour\r\n\r\nby Ines Calder\r\n\r\nThe boats came in at dawn, as they always had.\r\n\r\n" +
				"Nobody on the quay remembered a morning without them.\r\n"),
		}
		// A new version of The Lighthouse Keeper: one paragraph of chapter 3 changed.
		lighthouse.Chapters = testbooks.Prose(11, 4, map[int]int{3: 2})
		files[filepath.Join("updates", "The Lighthouse Keeper.epub")] = testbooks.EPUB(lighthouse)
		// Same title and author as Salt and Iron, but another identifier and
		// text: the library asks whether it is an update or another book.
		files[filepath.Join("decide", "Salt and Iron (another edition).epub")] = testbooks.EPUB(testbooks.Spec{Title: "Salt and Iron", Author: "Tomas Reyes",
			UniqueID: "urn:uuid:e5d4c3b2-a190-4f8e-8d7c-6b5a4f3e2d1c", Chapters: testbooks.Prose(59, 3, nil)})
		for name, data := range files {
			if err := os.WriteFile(filepath.Join(books, name), data, 0o644); err != nil {
				return err
			}
		}
	}
	if vol != "" {
		if err := kobosim.MakeVolume(vol, "N418000000042", "4.38.21908"); err != nil {
			return err
		}
	}
	return nil
}
