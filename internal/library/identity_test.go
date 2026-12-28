package library

import (
	"fmt"
	"testing"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/store"
	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
)

// TestAddToLargeLibrary: adding a book costs little for each book that is
// already there. The records of all of them were read each time, so that a
// large collection took longer and longer to add.
func TestAddToLargeLibrary(t *testing.T) {
	l, _ := newTestLib(t)
	first := ingest(t, l, epubBook("The Quiet Harbor", uidA, prose(1, 3, nil)), "harbor.epub", OutcomePublished)
	n := 0
	add := func() {
		n++
		text := fmt.Sprintf("Chapter 1\n\nOn day %d of the long rain, nobody in the village had seen the sun, and the ferry had stopped.\n\n"+
			"The keeper wrote %d lines about it, put the book away, and went down to the water to look at the boats once more.\n", n, n*7)
		ingest(t, l, []byte(text), fmt.Sprintf("Rain %d - Noor Haddad.txt", n), OutcomePublished)
	}
	few := testing.AllocsPerRun(3, add)
	const more = 1000
	if err := testbooks.Copies(l.S.DB, first.BookID, more); err != nil {
		t.Fatal(err)
	}
	many := testing.AllocsPerRun(3, add) // it adds one before it counts
	if per := (many - few) / more; per > 20 {
		t.Errorf("adding a book takes %.0f allocations for each one that is already there", per)
	}
}

// TestStateOfLargeLibrary: what a Kobo should have is worked out for every page
// of a Sync, and each time the app looks. That took the records of all books,
// and a comparison of every waiting update with the version on the Kobo: a
// large library kept the Kobo waiting.
func TestStateOfLargeLibrary(t *testing.T) {
	l, _ := newTestLib(t)
	addDevice(t, l, aKobo)
	id := ingest(t, l, epubBook("The Quiet Harbor", uidA, prose(1, 8, nil)), "harbor.epub", OutcomePublished).BookID
	ingest(t, l, epubBook("The Quiet Harbor", uidA, prose(1, 8, map[int]int{2: 1})), "harbor.epub", OutcomePublished)
	const books = 500
	if err := testbooks.Copies(l.S.DB, id, books-1); err != nil {
		t.Fatal(err)
	}
	for _, on := range []struct {
		name string
		rev  int
	}{{"the Kobo has every book", 2}, {"every book has an update", 1}} {
		if _, err := l.S.DB.Exec(`INSERT OR REPLACE INTO device_books(device_id, book_id, state, delivered_rev, delivered_content_rev, delivered_metadata_rev, download_state, downloaded_content_rev)
			SELECT ?, book_id, 'acked', ?, ?, 1, 'complete', ? FROM books`, aKobo, on.rev, on.rev, on.rev); err != nil {
			t.Fatal(err)
		}
		n := testing.AllocsPerRun(2, func() {
			st, err := l.DeviceState(nil, aKobo)
			if err != nil || len(st.Entries) != books || st.Entries[7].NeedsContent != (on.rev == 1) || st.Entries[7].Policy != PolicyDeliver {
				t.Fatal(st, err)
			}
		})
		if n > 100*books {
			t.Errorf("%s: %.0f allocations for each", on.name, n/books)
		}
	}
}

// TestTitlesStayCurrent: a book is recognized by the title it has now, whoever
// changed it, and only while it is in the library.
func TestTitlesStayCurrent(t *testing.T) {
	l, clock := newTestLib(t)
	first := ingest(t, l, epubBook("The Quiet Harbor", uidA, prose(1, 3, nil)), "harbor.epub", OutcomePublished)
	n := uint64(100)
	// Another book with this title: is the user asked about the first one?
	asked := func(title, when string, want bool) {
		t.Helper()
		n++
		res, err := l.Ingest(IngestRequest{Data: epubBook(title, fmt.Sprintf("urn:uuid:cccccccc-3333-4333-8333-%012d", n), prose(n, 3, nil)), Filename: "new.epub"})
		if err != nil {
			t.Fatal(err)
		}
		if got := res.Reason == ReasonPossibleDup && res.Candidate == first.BookID; got != want {
			t.Errorf("%s: %q: %+v", when, title, res)
		}
		if res.Outcome == OutcomePublished { // out of the way
			if err := l.Trash(res.BookID, true); err != nil {
				t.Fatal(err)
			}
		}
		clock.advance(time.Minute)
	}
	asked("The Quiet Harbor", "added", true)
	asked("Salt and Iron", "added", false)

	title := "Salt and Iron"
	if _, err := l.EditMetadata(first.BookID, MetadataPatch{Title: &title}); err != nil {
		t.Fatal(err)
	}
	asked("Salt and Iron", "renamed", true)
	asked("The Quiet Harbor", "renamed", false)

	if err := l.Trash(first.BookID, true); err != nil {
		t.Fatal(err)
	}
	asked("Salt and Iron", "deleted", false)
	if err := l.Restore(first.BookID); err != nil {
		t.Fatal(err)
	}
	asked("Salt and Iron", "restored", true)

	// The command line changes the library while the app runs.
	s, err := store.Open(l.S.Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	other := New(s)
	other.Now = clock.now
	title = "A Field Guide to Small Rivers"
	if _, err := other.EditMetadata(first.BookID, MetadataPatch{Title: &title}); err != nil {
		t.Fatal(err)
	}
	asked("A Field Guide to Small Rivers", "renamed by another program", true)
	asked("Salt and Iron", "renamed by another program", false)
}

// TestSharedIdentifier: two books can carry the same identifier, once the user
// has said that they are separate. A new version belongs to the one whose text
// it is like.
func TestSharedIdentifier(t *testing.T) {
	l, _ := newTestLib(t)
	one := ingest(t, l, epubBook("Collected Stories", uidA, prose(1, 5, nil)), "one.epub", OutcomePublished)
	ask := ingest(t, l, epubBook("More Collected Stories", uidA, prose(99, 5, nil)), "two.epub", OutcomeNeedsInput)
	two, err := l.ResolveIntake(ask.IntakeID, "new")
	if err != nil || two.BookID == one.BookID {
		t.Fatalf("%+v %v", two, err)
	}
	for _, v := range []struct {
		title  string
		seed   uint64
		bookID string
	}{{"Collected Stories", 1, one.BookID}, {"More Collected Stories", 99, two.BookID}} {
		res, err := l.Ingest(IngestRequest{Data: epubBook(v.title, uidA, prose(v.seed, 5, map[int]int{3: 4})), Filename: "new.epub"})
		if err != nil || res.Outcome != OutcomePublished || res.BookID != v.bookID || res.Rev != 2 {
			t.Errorf("a new version of %q: %+v %v", v.title, res, err)
		}
	}
}
