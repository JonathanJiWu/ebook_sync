package main

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/gateway"
	"github.com/JonathanJiWu/ebook_sync/internal/hub"
	"github.com/JonathanJiWu/ebook_sync/internal/kobosim"
	"github.com/JonathanJiWu/ebook_sync/internal/library"
	"github.com/JonathanJiWu/ebook_sync/internal/store"
	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
)

// TestKilled: the power can go, or the system can stop the program, at any
// moment. Here it is killed again and again while books are added and while a
// Kobo syncs and downloads them. Each time the library is whole, with no book
// that is only half there. In the end every book is in the library once, and
// on the Kobo, the same to the last byte (AT-20).
func TestKilled(t *testing.T) {
	const books = 40
	data, cfg := dataDir(t)
	shop := kobosim.NewStore(2)
	t.Cleanup(shop.Close)
	cfg.Upstream = shop.URL()
	if err := hub.SaveConfig(data, cfg); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := gateway.NewDevice(s.DB, time.Now(), "Libra 2")
	s.Close()
	if err != nil {
		t.Fatal(err)
	}
	address := fmt.Sprintf("http://127.0.0.1:%d", cfg.GatewayPort)
	kobo := kobosim.New(address + "/kobo/" + token)

	add := []string{"--data", data, "add"}
	dir := t.TempDir()
	for i := range books {
		p := filepath.Join(dir, fmt.Sprintf("book %02d.epub", i))
		book := testbooks.EPUB(testbooks.Spec{Title: fmt.Sprintf("Harbor %02d", i), Author: fmt.Sprintf("Writer %c", 'A'+i%26), Language: "en",
			UniqueID: fmt.Sprintf("urn:uuid:00000000-0000-4000-8000-%012d", i), Chapters: testbooks.Prose(uint64(i), 12, nil), Cover: true})
		if err := os.WriteFile(p, book, 0o600); err != nil {
			t.Fatal(err)
		}
		add = append(add, p)
	}

	const kills = 10
	random := rand.New(rand.NewPCG(20, 26))
	interrupted := 0 // while there was work left
	for i := 0; i <= kills; i++ {
		serve := startServe(t, data, cfg)
		adding := command(nil, add...)
		var said output
		adding.Stdout, adding.Stderr = &said, &said
		added := make(chan error, 1)
		if err := adding.Start(); err != nil {
			t.Fatal(err)
		}
		go func() { added <- adding.Wait() }()

		// The Kobo syncs and downloads until the program is gone, or until
		// there is nothing left to do.
		var killed atomic.Bool
		var all atomic.Bool // the books are in the library
		synced := make(chan error, 1)
		go func() {
			for {
				last := all.Load()
				_, err := kobo.Sync()
				for id, b := range kobo.Visible() {
					if err == nil && b.File == nil && strings.HasPrefix(b.URL, address) {
						err = kobo.Download(id)
					}
				}
				if err != nil || killed.Load() || last && onKobo(kobo, address) == books {
					synced <- err
					return
				}
			}
		}()

		if i == kills { // the last time it may finish
			if err := <-added; err != nil {
				t.Fatalf("adding the books: %v\n%s", err, said.String())
			}
			all.Store(true)
			select {
			case err := <-synced:
				if err != nil {
					t.Fatalf("the Kobo: %v\n%s", err, serve.kill())
				}
			case <-time.After(60 * time.Second):
				t.Fatalf("the Kobo does not get all books:\n%s", serve.kill())
			}
			serve.kill()
			break
		}

		time.Sleep(time.Duration(random.IntN(250)) * time.Millisecond)
		select {
		case err := <-synced:
			t.Fatalf("round %d: the Kobo stopped before the program was killed: %v\n%s", i, err, serve.kill())
		default:
		}
		killed.Store(true)
		if random.IntN(2) == 0 {
			serve.kill()
		}
		_ = adding.Process.Kill()
		if err := <-added; err != nil {
			interrupted++
		}
		serve.kill()
		<-synced
		checkWhole(t, data, fmt.Sprintf("kill %d", i+1))
		if t.Failed() {
			t.FailNow()
		}
	}
	if interrupted == 0 {
		t.Error("the books were added before the first kill: the test shows nothing")
	}
	t.Logf("%d of %d kills came while books were added", interrupted, kills)

	n := checkWhole(t, data, "in the end")
	if n != books {
		t.Errorf("%d books in the library, want %d", n, books)
	}
	s, err = store.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	list, err := library.New(s).Books(nil, "active")
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range list {
		on := kobo.Books[b.BookID]
		if on == nil || store.SHA256Hex(on.File) != b.Rec.Artifact.SHA256 {
			t.Errorf("%s: not on the Kobo as it is in the library", b.Rec.Metadata.Title)
		}
	}
}

// onKobo counts the books of the hub that the Kobo has downloaded.
func onKobo(kobo *kobosim.Device, address string) int {
	n := 0
	for _, b := range kobo.Visible() {
		if b.File != nil && strings.HasPrefix(b.URL, address) {
			n++
		}
	}
	return n
}

// checkWhole fails unless the database is whole, and every book in it has a
// current version with all its files. It returns the number of books.
func checkWhole(t *testing.T, data, when string) int {
	t.Helper()
	s, err := store.Open(data) // checks the database
	if err != nil {
		t.Fatalf("%s: %v", when, err)
	}
	defer s.Close()
	for what, q := range map[string]string{
		"books without their current version":      `SELECT COUNT(*) FROM books b WHERE b.status = 'active' AND NOT EXISTS (SELECT 1 FROM revisions r WHERE r.book_id = b.book_id AND r.rev = b.current_rev AND r.state = 'published')`,
		"versions of no book":                      `SELECT COUNT(*) FROM revisions WHERE book_id NOT IN (SELECT book_id FROM books)`,
		"versions that no Kobo would hear about":   `SELECT COUNT(*) FROM revisions r WHERE NOT EXISTS (SELECT 1 FROM changes c WHERE c.book_id = r.book_id AND c.rev = r.rev)`,
		"files that were added as two books":       `SELECT COUNT(*) FROM (SELECT 1 FROM revisions GROUP BY source_sha256 HAVING COUNT(DISTINCT book_id) > 1)`,
		"books on the Kobo that nobody knows":      `SELECT COUNT(*) FROM device_books WHERE book_id NOT IN (SELECT book_id FROM books)`,
		"rows that point to a row that is missing": `SELECT COUNT(*) FROM pragma_foreign_key_check`,
	} {
		var n int
		if err := s.DB.QueryRow(q).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s: %d %s (%v)", when, n, what, err)
		}
	}
	l := library.New(s)
	books, err := l.Books(nil, "")
	if err != nil {
		t.Fatalf("%s: %v", when, err)
	}
	for _, b := range books {
		sums := []string{b.Rec.Source.SHA256, b.Rec.Artifact.SHA256, b.Rec.Cover.SHA256}
		for _, sp := range b.Rec.ContentFingerprint.Spine {
			sums = append(sums, sp.ParagraphHashesBlob)
		}
		for _, sum := range sums {
			if err := s.Blobs.Verify(sum); err != nil {
				t.Errorf("%s: %s: %v", when, b.Rec.Metadata.Title, err)
			}
		}
	}
	return len(books)
}
