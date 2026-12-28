package library

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/model"
	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
)

// jpegCover is a plain picture in one color.
func jpegCover(t *testing.T, c color.Color) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 300, 400))
	for y := range 400 {
		for x := range 300 {
			img.Set(x, y, c)
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// A book deleted longer ago than the Trash keeps it is gone. Adding its
// file again adds the book, instead of pointing at a Trash that can no
// longer give it back.
func TestAddAgainAfterTheTrashExpired(t *testing.T) {
	l, clock := newTestLib(t)
	file := epubBook("Lantern Road", uidA, prose(5, 4, nil))
	old := ingest(t, l, file, "road.epub", OutcomePublished)
	if err := l.Trash(old.BookID, false); err != nil {
		t.Fatal(err)
	}
	clock.advance(TrashDays*24*time.Hour - time.Minute)
	if res := ingest(t, l, file, "road.epub", OutcomeDuplicate); res.Reason != ReasonInTrash {
		t.Fatalf("still in the Trash, but: %+v", res)
	}
	clock.advance(2 * time.Minute)
	again := ingest(t, l, file, "road.epub", OutcomePublished)
	if again.BookID == old.BookID || again.Rev != 1 {
		t.Fatalf("added as %s rev %d, want a new book", again.BookID, again.Rev)
	}
}

// Switching a book to the other renderer and back rebuilds it each time.
func TestSwitchRendererThereAndBack(t *testing.T) {
	l, clock := newTestLib(t)
	id := ingest(t, l, epubBook("Two Renderers", uidA, prose(6, 3, nil)), "two.epub", OutcomePublished).BookID
	for i, step := range []struct{ pref, format string }{
		{"epub", model.FormatEPUB}, {"auto", model.FormatKEPUB}, {"epub", model.FormatEPUB},
	} {
		clock.advance(time.Minute)
		res, err := l.SetRenderer(id, step.pref)
		if err != nil {
			t.Fatal(err)
		}
		b, err := l.Book(nil, id)
		if err != nil {
			t.Fatal(err)
		}
		if b.Rec.Artifact.Format != step.format || b.RendererPref != step.pref || b.CurrentRev != i+2 {
			t.Fatalf("switch %d to %q: format %s, preference %q, version %d (%s)", i+1, step.pref, b.Rec.Artifact.Format, b.RendererPref, b.CurrentRev, res.Message)
		}
		rec := revision(t, l, id, b.CurrentRev)
		if !slices.Contains(rec.ChangeKinds, "renderer") {
			t.Fatalf("change kinds %v", rec.ChangeKinds)
		}
	}
	// Choosing the renderer the book already has changes nothing.
	if _, err := l.SetRenderer(id, "epub"); err != nil {
		t.Fatal(err)
	}
	if b, _ := l.Book(nil, id); b.CurrentRev != 4 {
		t.Fatalf("version %d after choosing the same renderer", b.CurrentRev)
	}
}

// TestConvertAgain: a book that an older ebook_sync converted stays as it is,
// until the user asks to convert it again. Nothing is sent to a Kobo by itself.
func TestConvertAgain(t *testing.T) {
	for _, when := range []string{"before the update", "after the update"} { // the details were edited
		l, clock := newTestLib(t)
		id := ingest(t, l, epubBook("quiet_harbor_final", uidA, prose(1, 5, nil)), "harbor.epub", OutcomePublished).BookID
		edit := func() {
			clock.advance(time.Minute)
			title := "The Quiet Harbor"
			if _, err := l.EditMetadata(id, MetadataPatch{Title: &title}); err != nil {
				t.Fatal(err)
			}
		}
		if when == "before the update" {
			edit()
		}
		olderBuild(t, l, id)
		if when == "after the update" {
			edit()
		}
		addDevice(t, l, aKobo)
		deliver(t, l, aKobo, id)
		old := current(t, l, id).Rec
		file, err := l.S.Blobs.Get(old.Source.SHA256)
		if err != nil {
			t.Fatal(err)
		}
		clock.advance(time.Hour)
		ingest(t, l, file, "harbor.epub", OutcomeDuplicate)
		if b, e := current(t, l, id), entryFor(t, l, aKobo, id); b.CurrentRev != old.Rev || e.NeedsContent {
			t.Fatalf("%s: version %d was made by itself (sent: %v)", when, b.CurrentRev, e.NeedsContent)
		}

		if res, err := l.SetRenderer(id, "auto"); err != nil || res.Outcome != OutcomePublished {
			t.Fatalf("%s: converting again: %+v %v", when, res, err)
		}
		rec := current(t, l, id).Rec
		if rec.Rev != old.Rev+1 || rec.ContentRev != old.ContentRev+1 || rec.MetadataRev != old.MetadataRev || rec.Metadata.Title != "The Quiet Harbor" ||
			rec.Pipeline.Version == "0.1.0" || !slices.Equal(rec.ChangeKinds, []string{"pipeline"}) {
			t.Errorf("%s: version %d (%d, %d) %q, %s, %v", when, rec.Rev, rec.ContentRev, rec.MetadataRev, rec.Metadata.Title, rec.Pipeline.Version, rec.ChangeKinds)
		}
		if e := entryFor(t, l, aKobo, id); !e.NeedsContent || e.Policy != PolicyDeliver {
			t.Errorf("%s: the new conversion is not sent: %v %s", when, e.NeedsContent, e.Policy)
		}
		if res, err := l.SetRenderer(id, "auto"); err != nil || res.Outcome != OutcomeDuplicate {
			t.Errorf("%s: converting a third time: %+v %v", when, res, err)
		}
	}
}

// If a book cannot be rebuilt, the renderer setting stays as it was and
// the caller is told.
func TestSwitchRendererFails(t *testing.T) {
	l, _ := newTestLib(t)
	id := ingest(t, l, epubBook("No Source", uidA, prose(6, 3, nil)), "no.epub", OutcomePublished).BookID
	b, _ := l.Book(nil, id)
	if err := l.S.Blobs.Remove(b.Rec.Source.SHA256); err != nil {
		t.Fatal(err)
	}
	if _, err := l.SetRenderer(id, "epub"); err == nil {
		t.Error("no error, though the original file is missing")
	}
	if b, _ = l.Book(nil, id); b.RendererPref != "auto" || b.CurrentRev != 1 {
		t.Errorf("preference %q, version %d after a failed switch", b.RendererPref, b.CurrentRev)
	}

	trashed := ingest(t, l, epubBook("In the Trash", uidB, prose(8, 3, nil)), "trash.epub", OutcomePublished).BookID
	if err := l.Trash(trashed, true); err != nil {
		t.Fatal(err)
	}
	if _, err := l.SetRenderer(trashed, "epub"); err == nil {
		t.Error("switched the renderer of a book in the Trash")
	}
}

// editedBook is a book whose title, author, series and cover the user has
// corrected.
func editedBook(t *testing.T, l *Library, clock *testClock) (id string, cover *model.Cover) {
	t.Helper()
	id = ingest(t, l, epubBook("quiet_harbor_final", uidA, prose(1, 5, nil)), "harbor.epub", OutcomePublished).BookID
	title, authors, series, index := "The Quiet Harbor", []string{"Grace Holloway"}, "Harbor Tales", 2.0
	clock.advance(time.Minute)
	if _, err := l.EditMetadata(id, MetadataPatch{Title: &title, Authors: &authors, SeriesName: &series, SeriesIndex: &index}); err != nil {
		t.Fatal(err)
	}
	clock.advance(time.Minute)
	if _, err := l.EditMetadata(id, MetadataPatch{CoverImage: jpegCover(t, color.RGBA{200, 30, 30, 255})}); err != nil {
		t.Fatal(err)
	}
	b, err := l.Book(nil, id)
	if err != nil {
		t.Fatal(err)
	}
	return id, b.Rec.Cover
}

func checkEdited(t *testing.T, l *Library, id, when string, cover *model.Cover) *Book {
	t.Helper()
	b, err := l.Book(nil, id)
	if err != nil {
		t.Fatal(err)
	}
	m := b.Rec.Metadata
	if m.Title != "The Quiet Harbor" || m.SortTitle != "Quiet Harbor, The" {
		t.Errorf("%s: title %q, sorted as %q", when, m.Title, m.SortTitle)
	}
	if !slices.Equal(m.AuthorNames(), []string{"Grace Holloway"}) {
		t.Errorf("%s: authors %q", when, m.AuthorNames())
	}
	if m.Series == nil || m.Series.Name != "Harbor Tales" || m.Series.Index == nil || *m.Series.Index != 2 {
		t.Errorf("%s: series %+v", when, m.Series)
	}
	if b.Rec.Cover == nil || b.Rec.Cover.SHA256 != cover.SHA256 {
		t.Errorf("%s: the user's cover was replaced", when)
	}
	revision(t, l, id, b.CurrentRev)
	return b
}

// What the user corrected stays when a new version of the file arrives or
// the book is rebuilt (plan section 4.9: user edits win over the file).
// What they did not touch follows the file.
func TestEditsSurviveNewVersions(t *testing.T) {
	l, clock := newTestLib(t)
	id, cover := editedBook(t, l, clock)

	version := func(change map[int]int, tags string) []byte {
		return testbooks.EPUB(testbooks.Spec{Title: "quiet_harbor_final_2", Author: "Unknown Scanner", Language: "de", UniqueID: uidA,
			Chapters: prose(1, 5, change), Cover: true, Series: tags})
	}
	clock.advance(time.Hour)
	up := ingest(t, l, version(map[int]int{3: 4}, ""), "harbor-v2.epub", OutcomePublished)
	if up.BookID != id {
		t.Fatalf("updated %s, want %s", up.BookID, id)
	}
	b := checkEdited(t, l, id, "after a new version", cover)
	if b.Rec.Metadata.Language != "de" {
		t.Errorf("language %q; the user did not set it, so it follows the file", b.Rec.Metadata.Language)
	}

	clock.advance(time.Hour)
	ingest(t, l, version(map[int]int{3: 4, 4: 1}, "Scans"), "harbor-v3.epub", OutcomePublished)
	checkEdited(t, l, id, "after a second new version", cover)

	clock.advance(time.Hour)
	if _, err := l.SetRenderer(id, "epub"); err != nil {
		t.Fatal(err)
	}
	checkEdited(t, l, id, "after switching the renderer", cover)

	// Going back to version 1 undoes the edits, so the next version of the
	// file names the book again.
	clock.advance(time.Hour)
	if _, err := l.Rollback(id, 1); err != nil {
		t.Fatal(err)
	}
	clock.advance(time.Hour)
	ingest(t, l, version(map[int]int{3: 4, 4: 1, 5: 2}, ""), "harbor-v4.epub", OutcomePublished)
	if b, _ = l.Book(nil, id); b.Rec.Metadata.Title != "quiet_harbor_final_2" || b.Rec.Metadata.Series != nil {
		t.Errorf("after restoring version 1: title %q, series %+v", b.Rec.Metadata.Title, b.Rec.Metadata.Series)
	}
}

// Books edited by a version of ebook_sync that did not record which
// details the user set keep those edits too.
func TestEditsMadeByOlderVersionsSurvive(t *testing.T) {
	l, clock := newTestLib(t)
	id, cover := editedBook(t, l, clock)
	if _, err := l.S.DB.Exec(`UPDATE revisions SET record_json = json_remove(record_json, '$.user_edits')`); err != nil {
		t.Fatal(err)
	}
	clock.advance(time.Hour)
	ingest(t, l, epubBook("quiet_harbor_final", uidA, prose(1, 5, map[int]int{2: 1})), "harbor-v2.epub", OutcomePublished)
	checkEdited(t, l, id, "after a new version", cover)
}

// A drawn cover shows the title the user chose, also on a new version.
func TestDrawnCoverUsesTheEditedTitle(t *testing.T) {
	l, clock := newTestLib(t)
	noCover := func(change map[int]int) []byte {
		return testbooks.EPUB(testbooks.Spec{Title: "notes_final", Author: "Ada Writer", Language: "en", UniqueID: uidA, Chapters: prose(4, 3, change)})
	}
	id := ingest(t, l, noCover(nil), "notes.epub", OutcomePublished).BookID
	title := "Field Notes"
	if _, err := l.EditMetadata(id, MetadataPatch{Title: &title}); err != nil {
		t.Fatal(err)
	}
	edited, _ := l.Book(nil, id)
	clock.advance(time.Hour)
	ingest(t, l, noCover(map[int]int{2: 1}), "notes-v2.epub", OutcomePublished)
	b, _ := l.Book(nil, id)
	if !b.Rec.Cover.Generated || b.Rec.Cover.SHA256 != edited.Rec.Cover.SHA256 {
		t.Errorf("the drawn cover changed although the title did not")
	}
}

// Answering the same question twice at once (a double click, or two open
// windows) adds one book.
func TestResolveIntakeOnce(t *testing.T) {
	l, _ := newTestLib(t)
	ingest(t, l, epubBook("The Quiet Harbor", uidA, prose(1, 5, nil)), "a.epub", OutcomePublished)
	ask := ingest(t, l, epubBook("The Quiet Harbour", uidB, prose(500, 4, nil)), "b.epub", OutcomeNeedsInput)
	var wg sync.WaitGroup
	var mu sync.Mutex
	published := 0
	for range 6 {
		wg.Go(func() {
			if res, err := l.ResolveIntake(ask.IntakeID, "new"); err == nil && res.Outcome == OutcomePublished {
				mu.Lock()
				published++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	books, _ := l.Books(nil, "active")
	if published != 1 || len(books) != 2 {
		var titles []string
		for _, b := range books {
			titles = append(titles, b.Rec.Metadata.Title)
		}
		t.Fatalf("answered %d times; the library has %s", published, strings.Join(titles, ", "))
	}
}
