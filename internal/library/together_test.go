package library

import (
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/text/encoding/charmap"

	"github.com/JonathanJiWu/ebook_sync/internal/store"
)

// together is one library that is open in two programs, as when "ebsync add"
// or "ebsync resolve" is used while the app runs.
type together struct {
	*testing.T
	a, b *Library
}

func openTwice(t *testing.T) *together {
	t.Helper()
	dir := t.TempDir()
	open := func() *Library {
		s, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return New(s)
	}
	return &together{t, open(), open()}
}

// atOnce has both programs do something at the same time: each one decides
// what to do before the other has written anything.
func (p *together) atOnce(a, b func() (*IngestResult, error)) []string {
	p.Helper()
	type done struct {
		*IngestResult
		error
	}
	results := make(chan done, 2)
	err := p.a.tx(func(*sql.Tx) error { // nobody can write now
		for _, f := range []func() (*IngestResult, error){a, b} {
			go func() {
				r, err := f()
				results <- done{r, err}
			}()
		}
		time.Sleep(700 * time.Millisecond) // both wait to write
		return nil
	})
	if err != nil {
		p.Fatal(err)
	}
	var out []string
	for range 2 {
		r := <-results
		if r.error != nil {
			out = append(out, r.Error())
			continue
		}
		out = append(out, r.Outcome)
		p.Logf("%s: %s", r.Outcome, r.Message)
	}
	slices.Sort(out)
	return out
}

func (p *together) want(what string, outcomes []string, want ...string) {
	p.Helper()
	if !slices.Equal(outcomes, want) {
		p.Errorf("%s: %q, want %q", what, outcomes, want)
	}
}

// versions returns how many versions each book in the library has.
func (p *together) versions() []int {
	p.Helper()
	books, err := p.a.Books(nil, "active")
	if err != nil {
		p.Fatal(err)
	}
	var out []int
	for _, b := range books {
		out = append(out, b.CurrentRev)
	}
	slices.Sort(out)
	return out
}

func adding(l *Library, data []byte) func() (*IngestResult, error) {
	return func() (*IngestResult, error) {
		return l.Ingest(IngestRequest{Data: data, Filename: "harbor.epub"})
	}
}

// TestTwoProgramsAdd: a book that two programs add at the same time is in the
// library once. What the rules for one program say holds for two.
func TestTwoProgramsAdd(t *testing.T) {
	book := func(uid string, seed uint64, edits map[int]int) []byte {
		return epubBook("The Quiet Harbor", uid, prose(seed, 6, edits))
	}
	for name, c := range map[string]struct {
		there    [][]byte // books that are in the library already
		a, b     []byte
		outcomes []string
		versions []int
	}{
		"the same file":                    {nil, book(uidA, 1, nil), book(uidA, 1, nil), []string{OutcomeDuplicate, OutcomePublished}, []int{1}},
		"two versions of one book":         {nil, book(uidA, 1, nil), book(uidA, 1, map[int]int{2: 1}), []string{OutcomePublished, OutcomePublished}, []int{2}},
		"two books of the same name":       {nil, book(uidA, 1, nil), book(uidB, 77, nil), []string{OutcomeNeedsInput, OutcomePublished}, []int{1}},
		"two new versions of a book":       {[][]byte{book(uidA, 1, nil)}, book(uidA, 1, map[int]int{2: 1}), book(uidA, 1, map[int]int{3: 1}), []string{OutcomePublished, OutcomePublished}, []int{3}},
		"two books with nothing in common": {nil, book(uidA, 1, nil), epubBook("Salt and Iron", uidB, prose(9, 6, nil)), []string{OutcomePublished, OutcomePublished}, []int{1, 1}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := openTwice(t)
			for _, data := range c.there {
				ingest(t, p.a, data, "harbor.epub", OutcomePublished)
			}
			p.want("added", p.atOnce(adding(p.a, c.a), adding(p.b, c.b)), c.outcomes...)
			if got := p.versions(); !slices.Equal(got, c.versions) {
				t.Errorf("versions of the books in the library: %v, want %v", got, c.versions)
			}
		})
	}
}

// TestTwoProgramsAnswer: the app and "ebsync resolve" answer one question at
// the same time.
func TestTwoProgramsAnswer(t *testing.T) {
	p := openTwice(t)
	ingest(t, p.a, epubBook("The Quiet Harbor", uidA, prose(1, 6, nil)), "a.epub", OutcomePublished)
	id := ingest(t, p.a, epubBook("The Quiet Harbor", uidB, prose(77, 6, nil)), "b.epub", OutcomeNeedsInput).IntakeID
	answer := func(l *Library) func() (*IngestResult, error) {
		return func() (*IngestResult, error) { return l.ResolveIntake(id, "new") }
	}
	p.want("answered", p.atOnce(answer(p.a), answer(p.b)), OutcomeDuplicate, OutcomePublished)
	if got := p.versions(); !slices.Equal(got, []int{1, 1}) {
		t.Errorf("versions of the books in the library: %v, want two books", got)
	}
}

// TestOneQuestionPerFile: a file that waits for an answer may come again: it is
// dropped into the app once more, or gets another name in the Kobo folder. The
// app asks once.
func TestOneQuestionPerFile(t *testing.T) {
	l, clock := newTestLib(t)
	first := ingest(t, l, epubBook("The Quiet Harbor", uidA, prose(1, 6, nil)), "a.epub", OutcomePublished).BookID
	other := epubBook("The Quiet Harbor", uidB, prose(77, 6, nil))
	arrive := func(name, path string) int64 {
		t.Helper()
		clock.advance(time.Hour)
		r, err := l.Ingest(IngestRequest{Data: other, Filename: name, OriginPath: path})
		if err != nil || r.Outcome != OutcomeNeedsInput || r.Candidate != first || r.Reason != ReasonPossibleDup || r.Message == "" {
			t.Fatalf("%s: %+v, %v", name, r, err)
		}
		return r.IntakeID
	}
	id := arrive("b.epub", "/books/b.epub")
	for _, again := range []struct{ name, path string }{{"c.epub", "/books/c.epub"}, {"dropped.epub", ""}} {
		if got := arrive(again.name, again.path); got != id {
			t.Errorf("%s: question %d is asked too, besides %d", again.name, got, id)
		}
	}
	rows, err := l.Intake(10)
	if err != nil {
		t.Fatal(err)
	}
	var waiting []string
	for _, r := range rows {
		if r.Outcome == OutcomeNeedsInput {
			waiting = append(waiting, fmt.Sprint(r.ID, r.Filename, r.At))
		}
	}
	if want := []string{fmt.Sprint(id, "dropped.epub", "2026-12-01T15:00:00Z")}; !slices.Equal(waiting, want) {
		t.Errorf("waiting for an answer: %q, want %q", waiting, want)
	}

	// The book is linked to the files in the folder that hold it. There is
	// another one in b.epub's place by now.
	clock.advance(time.Hour)
	if r, err := l.Ingest(IngestRequest{Data: epubBook("Salt and Iron", "urn:isbn:9780000000002", prose(9, 6, nil)), Filename: "b.epub", OriginPath: "/books/b.epub"}); err != nil || r.Outcome != OutcomePublished {
		t.Fatalf("%+v, %v", r, err)
	}
	arrive("d.epub", "/books/d.epub")
	for _, name := range []string{"b", "c", "d"} {
		if _, err := l.S.DB.Exec(`INSERT INTO watched_files(path, size, mtime_ns, seen_at) VALUES ('/books/' || ? || '.epub', 1, 1, '')`, name); err != nil {
			t.Fatal(err)
		}
	}
	res, err := l.ResolveIntake(id, "new")
	if err != nil || res.Outcome != OutcomePublished {
		t.Fatalf("%+v, %v", res, err)
	}
	b, err := l.Book(nil, res.BookID)
	if err != nil || b.OriginPath != "/books/d.epub" {
		t.Errorf("the book comes from %q, %v", b.OriginPath, err)
	}
	var linked string
	err = l.S.DB.QueryRow(`SELECT group_concat(path, ' ') FROM (SELECT path FROM watched_files WHERE book_id = ? ORDER BY path)`, res.BookID).Scan(&linked)
	if err != nil || linked != "/books/c.epub /books/d.epub" {
		t.Errorf("the book is linked to %q, %v", linked, err)
	}
}

// openQuestions lists the files that wait for an answer.
func openQuestions(t *testing.T, l *Library) (names []string) {
	t.Helper()
	rows, err := l.Intake(100)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Outcome == OutcomeNeedsInput {
			names = append(names, r.Filename)
		}
	}
	return names
}

// TestTwoOldQuestions: versions before 1.2 could ask twice about one file. One
// answer is enough.
func TestTwoOldQuestions(t *testing.T) {
	l, _ := newTestLib(t)
	ingest(t, l, epubBook("The Quiet Harbor", uidA, prose(1, 6, nil)), "a.epub", OutcomePublished)
	id := ingest(t, l, epubBook("The Quiet Harbor", uidB, prose(77, 6, nil)), "b.epub", OutcomeNeedsInput).IntakeID
	if _, err := l.S.DB.Exec(`INSERT INTO intake(at, filename, source_sha256, created_by, outcome, reason, candidate, options, message)
		SELECT at, 'c.epub', source_sha256, created_by, outcome, reason, candidate, options, message FROM intake WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if got := openQuestions(t, l); len(got) != 2 {
		t.Fatalf("questions about %q", got)
	}
	if res, err := l.ResolveIntake(id, "new"); err != nil || res.Outcome != OutcomePublished {
		t.Fatalf("%+v, %v", res, err)
	}
	if got := openQuestions(t, l); got != nil {
		t.Errorf("still asked about %q", got)
	}
}

// TestQuestionSettledOtherwise: a question goes away when its file has got into
// the library without an answer: here the other book was deleted, and the file
// added again.
func TestQuestionSettledOtherwise(t *testing.T) {
	l, _ := newTestLib(t)
	first := ingest(t, l, epubBook("The Quiet Harbor", uidA, prose(1, 6, nil)), "a.epub", OutcomePublished).BookID
	other := epubBook("The Quiet Harbor", uidB, prose(77, 6, nil))
	id := ingest(t, l, other, "b.epub", OutcomeNeedsInput).IntakeID
	if err := l.Trash(first, true); err != nil {
		t.Fatal(err)
	}
	ingest(t, l, other, "b.epub", OutcomePublished)
	if got := openQuestions(t, l); got != nil {
		t.Errorf("still asked about %q", got)
	}
	if res, err := l.ResolveIntake(id, "new"); err == nil {
		t.Errorf("a question that is settled was answered: %+v", res)
	}
}

// TestTwoQuestionsAboutOneFile: a text file whose letters are in doubt may also
// look like a book that is there already. The second answer must not bring the
// first question back.
func TestTwoQuestionsAboutOneFile(t *testing.T) {
	const polish = "Zażółć gęślą jaźń, powiedział łódzki żeglarz i spojrzał na świecę."
	data, err := charmap.Windows1250.NewEncoder().Bytes([]byte(strings.Repeat("The first pages of this book are in plain English.\n\n", 30) + strings.Repeat(polish+"\n\n", 20)))
	if err != nil {
		t.Fatal(err)
	}
	for answer, want := range map[string][]int{"new": {1, 1}, "update": {2}} {
		t.Run(answer, func(t *testing.T) {
			l, _ := newTestLib(t)
			ingest(t, l, epubBook("Long Road", uidA, prose(1, 6, nil)), "a.epub", OutcomePublished)
			id := ingest(t, l, data, "Ada Writer - Long Road.txt", OutcomeNeedsInput).IntakeID
			res, err := l.ResolveIntake(id, "encoding:windows-1250")
			if err != nil || res.Outcome != OutcomeNeedsInput || res.Reason != ReasonPossibleDup || res.IntakeID != id {
				t.Fatalf("after the first answer: %+v, %v", res, err)
			}
			if res, err = l.ResolveIntake(id, answer); err != nil || res.Outcome != OutcomePublished {
				t.Fatalf("after the second answer: %+v, %v", res, err)
			}
			if got := revision(t, l, res.BookID, res.Rev).Source.FormatDetails.TxtEncoding; got != "windows-1250" {
				t.Errorf("read as %s", got)
			}
			if got := (&together{t, l, l}).versions(); !slices.Equal(got, want) {
				t.Errorf("versions of the books in the library: %v, want %v", got, want)
			}
			if got := openQuestions(t, l); got != nil {
				t.Errorf("still asked about %q", got)
			}
		})
	}
}

// TestDeletedWhileUpdating: a book is deleted in one program while the other
// makes a new version of it. The new version is not deleted with it.
func TestDeletedWhileUpdating(t *testing.T) {
	p := openTwice(t)
	first := ingest(t, p.a, epubBook("The Quiet Harbor", uidA, prose(1, 6, nil)), "a.epub", OutcomePublished).BookID
	added := make(chan *IngestResult, 1)
	err := p.a.tx(func(tx *sql.Tx) error {
		go func() {
			r, err := p.b.Ingest(IngestRequest{Data: epubBook("The Quiet Harbor", uidA, prose(1, 6, map[int]int{2: 1})), Filename: "a.epub"})
			if err != nil {
				t.Error(err)
			}
			added <- r
		}()
		time.Sleep(700 * time.Millisecond) // it waits to write
		for _, q := range []string{`UPDATE books SET status = 'trashed', restorable_until = '2026-12-31T00:00:00Z' WHERE book_id = ?`,
			`INSERT INTO changes(book_id, rev, kind, created_at) VALUES (?, 1, 'tombstone', '')`} {
			if _, err := tx.Exec(q, first); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if r := <-added; r == nil || r.Outcome != OutcomePublished || r.BookID == first {
		t.Errorf("%+v, want a book of its own", r)
	}
	if got := p.versions(); !slices.Equal(got, []int{1}) {
		t.Errorf("versions of the books in the library: %v, want one book", got)
	}
}

// TestSameBookAgain: when the record of a book is lost, because an older copy
// of the database took the place of a damaged one, the same file becomes the
// same book again. Otherwise the Kobos that have it would get it twice.
func TestSameBookAgain(t *testing.T) {
	l, _ := newTestLib(t)
	file := epubBook("Lantern Road", uidA, prose(5, 4, nil))
	id := ingest(t, l, file, "road.epub", OutcomePublished).BookID
	for _, table := range []string{"revisions", "identifiers", "changes", "intake", "events", "books"} {
		if _, err := l.S.DB.Exec(`DELETE FROM ` + table); err != nil {
			t.Fatal(err)
		}
	}
	if again := ingest(t, l, file, "road.epub", OutcomePublished).BookID; again != id {
		t.Errorf("added again as %s, before it was %s", again, id)
	}
	// It tells nothing about the file to those who do not know the library.
	other, _ := newTestLib(t)
	if elsewhere := ingest(t, other, file, "road.epub", OutcomePublished).BookID; elsewhere == id {
		t.Error("the book has the same ID in every library")
	}
}
