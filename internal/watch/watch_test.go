package watch

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/library"
	"github.com/JonathanJiWu/ebook_sync/internal/store"
	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
)

func book(edits map[int]int) []byte {
	return testbooks.EPUB(testbooks.Spec{Title: "Folder Book", Author: "Ada Writer", Language: "en",
		UniqueID: "urn:uuid:dddddddd-4444-4444-8444-444444444444", Chapters: testbooks.Prose(5, 4, edits)})
}

func TestFolderImport(t *testing.T) {
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	l := library.New(s)
	root := t.TempDir()
	w := New(l, root, nil)
	sub := filepath.Join(root, "Series")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(sub, "folder-book.epub")
	if err := os.WriteFile(p, book(nil), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "other.epub.crdownload"), []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}
	w.Scan()
	w.Settle(time.Now()) // not stable for long enough yet
	if books, _ := l.Books(nil, "active"); len(books) != 0 {
		t.Fatal("imported before the file was stable")
	}
	w.Settle(time.Now().Add(3 * time.Second))
	books, _ := l.Books(nil, "active")
	if len(books) != 1 || books[0].OriginPath != p {
		t.Fatalf("books %+v", books)
	}
	id := books[0].BookID

	// The same path with new contents: an update of the same book (rule 3).
	time.Sleep(10 * time.Millisecond)
	if err := os.WriteFile(p, book(map[int]int{2: 1}), 0o644); err != nil {
		t.Fatal(err)
	}
	w.Scan()
	w.Settle(time.Now().Add(3 * time.Second))
	b, _ := l.Book(nil, id)
	if b.CurrentRev != 2 {
		t.Fatalf("rev %d after the file changed", b.CurrentRev)
	}
	// An unchanged file is not imported again.
	w.Scan()
	w.Settle(time.Now().Add(3 * time.Second))
	if rows, _ := l.Intake(50); len(rows) != 2 {
		t.Fatalf("%d intake rows", len(rows))
	}

	// Deleting the file is reported, not propagated.
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	w.Scan()
	m, err := MissingFiles(l)
	if err != nil || len(m) != 1 || m[0].BookID != id {
		t.Fatalf("missing %+v %v", m, err)
	}
	if b, _ := l.Book(nil, id); b.Status != "active" {
		t.Fatal("deleting the file deleted the book")
	}
	if err := Forget(l, p); err != nil {
		t.Fatal(err)
	}
	if m, _ := MissingFiles(l); len(m) != 0 {
		t.Fatal("forget did not clear the report")
	}
}
