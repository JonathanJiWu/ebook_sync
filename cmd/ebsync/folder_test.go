package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/library"
	"github.com/JonathanJiWu/ebook_sync/internal/store"
	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
	"github.com/JonathanJiWu/ebook_sync/internal/watch"
)

// A file in the Kobo folder on which the program dies does not keep it from
// starting for ever. When that has happened twice, the file is left alone and
// the user is told; the other files are added.
func TestDeadlyFile(t *testing.T) {
	data, cfg := dataDir(t)
	if err := os.MkdirAll(cfg.KoboFolder, 0o755); err != nil {
		t.Fatal(err)
	}
	put := func(name string, chapters int) {
		book := testbooks.EPUB(testbooks.Spec{Title: name, Author: "Ada Writer", Language: "en", UniqueID: "urn:" + name, Chapters: testbooks.Prose(uint64(chapters), chapters, nil)})
		if err := os.WriteFile(filepath.Join(cfg.KoboFolder, name+".epub"), book, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put("A long book", 1500) // the program is killed while it adds this one
	put("Other book", 5)

	adding := `msg="adding a file" path=` + `"` + filepath.Join(cfg.KoboFolder, "A long book.epub")
	if os.PathSeparator == '\\' { // the log doubles it
		adding = strings.ReplaceAll(adding, `\`, `\\`)
	}
	for range 2 {
		p := startServe(t, data, cfg)
		p.waitFor(t, adding)
		if out := p.kill(); strings.Contains(out, "outcome=published") {
			t.Fatalf("the program was killed too late:\n%s", out)
		}
	}
	p := startServe(t, data, cfg)
	p.waitFor(t, "outcome=published")
	if out := p.kill(); strings.Contains(out, adding) {
		t.Errorf("the program tried the deadly file again:\n%s", out)
	}

	s, err := store.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	l := library.New(s)
	books, err := l.Books(nil, "active")
	if err != nil || len(books) != 1 || books[0].Rec.Metadata.Title != "Other book" {
		t.Errorf("%d books in the library (%v), want only the other one", len(books), err)
	}
	refused, err := watch.RefusedFiles(l)
	if err != nil || len(refused) != 1 || refused[0].Filename != "A long book.epub" || !strings.Contains(refused[0].Message, "stopped working") {
		t.Errorf("refused files: %+v %v", refused, err)
	}
	if left := store.KVGet(s.DB, "adding_from_folder"); left != "{}" {
		t.Errorf("still noted as being added: %s", left)
	}
}

// waitFor waits until the program has said something.
func (p *program) waitFor(t *testing.T, text string) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !strings.Contains(p.output.String(), text); {
		select {
		case <-p.ended:
			t.Fatalf("ebsync ended by itself, before %q:\n%s", text, p.output.String())
		case <-time.After(time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %q within 30 seconds:\n%s", text, p.kill())
		}
	}
}
