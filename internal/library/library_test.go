package library

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/text/encoding/charmap"

	"github.com/JonathanJiWu/ebook_sync/internal/model"
	"github.com/JonathanJiWu/ebook_sync/internal/schematest"
	"github.com/JonathanJiWu/ebook_sync/internal/store"
	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
)

type testClock struct{ t time.Time }

func (c *testClock) now() time.Time          { return c.t }
func (c *testClock) advance(d time.Duration) { c.t = c.t.Add(d) }

func newTestLib(t *testing.T) (*Library, *testClock) {
	t.Helper()
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	l := New(s)
	c := &testClock{t: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	l.Now = c.now
	return l, c
}

var prose = testbooks.Prose

func epubBook(title, uid string, chapters []string) []byte {
	return testbooks.EPUB(testbooks.Spec{Title: title, Author: "Ada Writer", Language: "en", UniqueID: uid, Chapters: chapters, Cover: true})
}

func ingest(t *testing.T, l *Library, data []byte, name, want string) *IngestResult {
	t.Helper()
	res, err := l.Ingest(IngestRequest{Data: data, Filename: name})
	if err != nil {
		t.Fatalf("ingest %s: %v", name, err)
	}
	if res.Outcome != want {
		t.Fatalf("ingest %s: outcome %s (%s: %s), want %s", name, res.Outcome, res.Reason, res.Message, want)
	}
	return res
}

func revision(t *testing.T, l *Library, bookID string, rev int) *model.RevisionRecord {
	t.Helper()
	rec, err := l.Revision(nil, bookID, rev)
	if err != nil {
		t.Fatalf("revision %s@%d: %v", bookID, rev, err)
	}
	schematest.Validate(t, "book-revision", rec)
	return rec
}

const (
	uidA = "urn:uuid:aaaaaaaa-1111-4111-8111-111111111111"
	uidB = "urn:uuid:bbbbbbbb-2222-4222-8222-222222222222"
)

func TestIdentityAndUpdates(t *testing.T) {
	l, clock := newTestLib(t)
	v1 := epubBook("The Quiet Harbor", uidA, prose(1, 5, nil))
	first := ingest(t, l, v1, "harbor.epub", OutcomePublished)
	if first.Rev != 1 {
		t.Fatalf("rev = %d", first.Rev)
	}
	r1 := revision(t, l, first.BookID, 1)
	if !slices.Equal(r1.ChangeKinds, []string{"initial"}) || r1.ContentRev != 1 || r1.Artifact.Format != model.FormatKEPUB {
		t.Fatalf("rev 1: kinds %v content_rev %d format %s", r1.ChangeKinds, r1.ContentRev, r1.Artifact.Format)
	}
	if r1.Cover == nil || r1.Cover.ImageID != CoverImageID(first.BookID, r1.Cover.SHA256) {
		t.Fatalf("cover %+v", r1.Cover)
	}

	// Rule 1: the same bytes again.
	if res := ingest(t, l, v1, "harbor copy.epub", OutcomeDuplicate); res.BookID != first.BookID {
		t.Fatalf("duplicate of %s, want %s", res.BookID, first.BookID)
	}
	// Rule 2: the same text in different packaging.
	repack := testbooks.EPUB(testbooks.Spec{Title: "The Quiet Harbor", Author: "Ada Writer", Language: "en", UniqueID: uidA, Chapters: prose(1, 5, nil)})
	ingest(t, l, repack, "harbor-nocover.epub", OutcomeDuplicate)

	// Rule 4: same identifier, one paragraph of chapter 3 changed.
	clock.advance(time.Hour)
	v2 := epubBook("The Quiet Harbor", uidA, prose(1, 5, map[int]int{3: 4}))
	up := ingest(t, l, v2, "harbor-v2.epub", OutcomePublished)
	if up.BookID != first.BookID || up.Rev != 2 {
		t.Fatalf("update went to %s@%d", up.BookID, up.Rev)
	}
	r2 := revision(t, l, first.BookID, 2)
	if r2.ContentRev != 2 || !slices.Contains(r2.ChangeKinds, "content") || r2.DiffFromParent == nil {
		t.Fatalf("rev 2: content_rev %d kinds %v", r2.ContentRev, r2.ChangeKinds)
	}
	for _, sc := range r2.DiffFromParent.SpineChanges {
		want := model.ChangeUnchanged
		if strings.HasSuffix(sc.Href, "ch3.xhtml") {
			want = model.ChangeTextChanged
			if sc.FirstChangedParagraph == nil || *sc.FirstChangedParagraph != 5 {
				t.Errorf("first changed paragraph of %s = %v, want 5 (h1 is paragraph 0)", sc.Href, sc.FirstChangedParagraph)
			}
		}
		if sc.Change != want {
			t.Errorf("%s: %s, want %s", sc.Href, sc.Change, want)
		}
	}
	old := revision(t, l, first.BookID, 1)
	if old.State != "superseded" {
		t.Errorf("rev 1 state %s", old.State)
	}

	// Rule 4 with very different text: ask, then add as a separate book.
	other := epubBook("The Quiet Harbor", uidA, prose(99, 5, nil))
	ask := ingest(t, l, other, "harbor-other.epub", OutcomeNeedsInput)
	if ask.Reason != ReasonLowSimilarity || ask.Candidate != first.BookID {
		t.Fatalf("ask: %+v", ask)
	}
	sep, err := l.ResolveIntake(ask.IntakeID, "new")
	if err != nil || sep.Outcome != OutcomePublished || sep.BookID == first.BookID {
		t.Fatalf("resolve new: %+v %v", sep, err)
	}
	revision(t, l, sep.BookID, 1)

	// Rule 5: same title and author, different identifier and text.
	third := epubBook("The Quiet Harbour", uidB, prose(500, 4, nil))
	maybe := ingest(t, l, third, "quiet-harbour.epub", OutcomeNeedsInput)
	if maybe.Reason != ReasonPossibleDup {
		t.Fatalf("reason %s", maybe.Reason)
	}
	if res, err := l.ResolveIntake(maybe.IntakeID, "dismiss"); err != nil || res.Outcome != OutcomeResolved {
		t.Fatalf("dismiss: %+v %v", res, err)
	}
	if _, err := l.ResolveIntake(maybe.IntakeID, "new"); err == nil {
		t.Fatal("a dismissed file was resolved again")
	}

	// The original book and the separate one; the dismissed file added nothing.
	books, _ := l.Books(nil, "active")
	if len(books) != 2 {
		t.Fatalf("%d active books", len(books))
	}
}

func TestNumberedVolumesAreSeparateBooks(t *testing.T) {
	l, _ := newTestLib(t)
	ingest(t, l, epubBook("Lanterns, Volume 1", uidA, prose(11, 3, nil)), "v1.epub", OutcomePublished)
	ingest(t, l, epubBook("Lanterns, Volume 2", uidB, prose(12, 3, nil)), "v2.epub", OutcomePublished)
	// Same number, near-identical title, different text: still asked.
	res := ingest(t, l, epubBook("Lanterns, Volume 01", "urn:uuid:cccccccc-3333-4333-8333-333333333333", prose(13, 3, nil)), "v1b.epub", OutcomeNeedsInput)
	if res.Reason != ReasonPossibleDup {
		t.Fatalf("reason %s", res.Reason)
	}
}

// A series number tells volumes apart only when both copies have one; a
// copy whose metadata lacks it is asked about, not added silently.
func TestSeriesNumberInDuplicateCheck(t *testing.T) {
	l, _ := newTestLib(t)
	series := func(uid, idx string, seed uint64) []byte {
		return testbooks.EPUB(testbooks.Spec{Title: "Harbour Lights", Author: "Ada Writer", UniqueID: uid, Chapters: prose(seed, 3, nil),
			Series: "Harbour", SeriesIdx: idx})
	}
	ingest(t, l, series(uidA, "1", 21), "one.epub", OutcomePublished)
	ingest(t, l, series(uidB, "2", 22), "two.epub", OutcomePublished)
	res := ingest(t, l, epubBook("Harbour Lights", "urn:uuid:dddddddd-4444-4444-8444-444444444444", prose(23, 3, nil)), "plain.epub", OutcomeNeedsInput)
	if res.Reason != ReasonPossibleDup {
		t.Fatalf("reason %s", res.Reason)
	}
	// The other way around: only the new copy has a number.
	l, _ = newTestLib(t)
	ingest(t, l, epubBook("Harbour Lights", uidA, prose(21, 3, nil)), "plain.epub", OutcomePublished)
	res = ingest(t, l, series(uidB, "1", 22), "one.epub", OutcomeNeedsInput)
	if res.Reason != ReasonPossibleDup {
		t.Fatalf("reason %s", res.Reason)
	}
}

// Versions before 1.2.0 kept several authors in one name, as many files do.
func TestJointAuthorsInDuplicateCheck(t *testing.T) {
	l, _ := newTestLib(t)
	first := ingest(t, l, epubBook("Harbour Lights", uidA, prose(21, 3, nil)), "one.epub", OutcomePublished)
	if _, err := l.EditMetadata(first.BookID, MetadataPatch{Authors: &[]string{"Ada Writer & Bo Reader"}}); err != nil {
		t.Fatal(err)
	}
	res := ingest(t, l, epubBook("Harbour Lights", uidB, prose(22, 3, nil)), "two.epub", OutcomeNeedsInput)
	if res.Reason != ReasonPossibleDup {
		t.Fatalf("reason %s", res.Reason)
	}
}

func TestOwnArtifactRoundTrip(t *testing.T) {
	l, _ := newTestLib(t)
	res := ingest(t, l, epubBook("Round Trip", uidA, prose(3, 3, nil)), "rt.epub", OutcomePublished)
	rec := revision(t, l, res.BookID, 1)
	art, err := l.S.Blobs.Get(rec.Artifact.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	// Re-adding the hub's own KEPUB finds the same book by its text.
	again := ingest(t, l, art, "Round Trip.kepub.epub", OutcomeDuplicate)
	if again.BookID != res.BookID {
		t.Fatalf("matched %s", again.BookID)
	}
}

func TestEditRollbackTrash(t *testing.T) {
	l, clock := newTestLib(t)
	res := ingest(t, l, epubBook("Lantern Road", uidA, prose(5, 4, nil)), "road.epub", OutcomePublished)
	id := res.BookID
	r1 := revision(t, l, id, 1)

	title := "The Lantern Road"
	clock.advance(time.Minute)
	rec, err := l.EditMetadata(id, MetadataPatch{Title: &title})
	if err != nil {
		t.Fatal(err)
	}
	r2 := revision(t, l, id, rec.Rev)
	if r2.Rev != 2 || r2.ContentRev != 1 || r2.MetadataRev != 2 || r2.ArtifactRebuilt || r2.Artifact != r1.Artifact {
		t.Fatalf("metadata edit: rev %d content %d metadata %d rebuilt %v", r2.Rev, r2.ContentRev, r2.MetadataRev, r2.ArtifactRebuilt)
	}
	if r2.Metadata.Title != title || r2.Metadata.SortTitle != "Lantern Road, The" {
		t.Fatalf("title %q sort %q", r2.Metadata.Title, r2.Metadata.SortTitle)
	}

	clock.advance(time.Minute)
	ingest(t, l, epubBook("Lantern Road", uidA, prose(5, 4, map[int]int{2: 0})), "road-v2.epub", OutcomePublished)
	r3 := revision(t, l, id, 3)
	if r3.ContentRev != 2 {
		t.Fatalf("content_rev %d", r3.ContentRev)
	}

	clock.advance(time.Minute)
	rb, err := l.Rollback(id, 1)
	if err != nil {
		t.Fatal(err)
	}
	r4 := revision(t, l, id, rb.Rev)
	if r4.Rev != 4 || r4.RollbackOfRev == nil || *r4.RollbackOfRev != 1 || !slices.Equal(r4.ChangeKinds, []string{"rollback"}) {
		t.Fatalf("rollback record: rev %d of %v kinds %v", r4.Rev, r4.RollbackOfRev, r4.ChangeKinds)
	}
	if r4.Artifact != r1.Artifact || r4.ContentRev != 3 || r4.ContentFingerprint.OverallSHA256 != r1.ContentFingerprint.OverallSHA256 {
		t.Fatalf("rollback content: artifact %v content_rev %d", r4.Artifact == r1.Artifact, r4.ContentRev)
	}
	if _, err := l.Rollback(id, 4); err == nil {
		t.Error("rollback to the current revision succeeded")
	}

	// Trash, re-add (in trash), restore.
	if err := l.Trash(id, false); err != nil {
		t.Fatal(err)
	}
	b, _ := l.Book(nil, id)
	if b.Status != "trashed" {
		t.Fatalf("status %s", b.Status)
	}
	dup, _ := l.Ingest(IngestRequest{Data: epubBook("Lantern Road", uidA, prose(5, 4, nil)), Filename: "road.epub"})
	if dup.Outcome != OutcomeDuplicate || dup.Reason != ReasonInTrash {
		t.Fatalf("re-add of trashed book: %+v", dup)
	}
	if err := l.Restore(id); err != nil {
		t.Fatal(err)
	}
	if b, _ = l.Book(nil, id); b.Status != "active" {
		t.Fatalf("status after restore %s", b.Status)
	}

	// CR7: trashing a book that is being read needs confirmation.
	if _, err := l.RecordReadingState(l.S.DB, "dev", id, ReadingState{Status: "Reading", Progress: 0.4}, `{"a":1}`); err != nil {
		t.Fatal(err)
	}
	if err := l.Trash(id, false); !errors.Is(err, ErrNeedsConfirm) {
		t.Fatalf("trash while reading: %v", err)
	}
	if err := l.Trash(id, true); err != nil {
		t.Fatal(err)
	}
	clock.advance((TrashDays + 1) * 24 * time.Hour)
	if err := l.Restore(id); !errors.Is(err, ErrExpired) {
		t.Fatalf("restore after the window: %v", err)
	}
}

func addDevice(t *testing.T, l *Library, id string) {
	t.Helper()
	if _, err := l.S.DB.Exec(`INSERT INTO devices(device_id, token_hash, hmac_key, created_at) VALUES (?, ?, ?, ?)`,
		id, "hash-"+id, []byte("key"), "2026-12-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
}

func deliver(t *testing.T, l *Library, dev, bookID string) {
	t.Helper()
	b, err := l.Book(nil, bookID)
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyEnvelope(l.S.DB, dev, LedgerEnvelope{BookID: bookID, Kind: EnvNew, Rev: b.CurrentRev, ContentRev: b.Rec.ContentRev,
		MetadataRev: b.Rec.MetadataRev}, "2026-12-01T12:00:00Z"); err != nil {
		t.Fatal(err)
	}
}

func entryFor(t *testing.T, l *Library, dev, bookID string) *Entry {
	t.Helper()
	st, err := l.DeviceState(nil, dev)
	if err != nil {
		t.Fatal(err)
	}
	m, err := l.FullManifest(dev)
	if err != nil {
		t.Fatal(err)
	}
	schematest.Validate(t, "library-manifest", m)
	for _, e := range st.Entries {
		if e.Book.BookID == bookID {
			return e
		}
	}
	return nil
}

func TestDeliveryPolicies(t *testing.T) {
	l, clock := newTestLib(t)
	const dev = "11111111-2222-4333-8444-555555555555"
	addDevice(t, l, dev)
	res := ingest(t, l, epubBook("Policy Book", uidA, prose(7, 5, nil)), "p.epub", OutcomePublished)
	id := res.BookID

	if e := entryFor(t, l, dev, id); e == nil || !e.NeedsNew || e.Policy != PolicyDeliver {
		t.Fatalf("new book entry %+v", e)
	}
	deliver(t, l, dev, id)
	if e := entryFor(t, l, dev, id); e.NeedsNew || e.NeedsContent || e.NeedsMetadata {
		t.Fatalf("delivered book still pending: %+v", e)
	}

	// The reader is in chapter 3.
	state := func(status, source string) {
		raw := fmt.Sprintf(`{"s":%q,"src":%q,"t":%q}`, status, source, clock.now())
		if _, err := l.RecordReadingState(l.S.DB, dev, id, ReadingState{Status: status, Progress: 0.43, LocationSource: source}, raw); err != nil {
			t.Fatal(err)
		}
	}
	state("Reading", "OEBPS/text/ch3.xhtml")

	// CR2: an update that changes only chapter 5 keeps the place safe.
	clock.advance(time.Hour)
	ingest(t, l, epubBook("Policy Book", uidA, prose(7, 5, map[int]int{5: 2})), "p2.epub", OutcomePublished)
	e := entryFor(t, l, dev, id)
	if !e.NeedsContent || e.Policy != PolicyDeliver || !e.PlaceSafe {
		t.Fatalf("CR2: %+v", e)
	}
	if m, err := l.FullManifest(dev); err != nil || m.Entries[0].(ManifestEntry).Delivery.AnchorRisk != "low" || m.Entries[0].(ManifestEntry).Delivery.UpdateMode != "manual_redownload" {
		t.Fatalf("CR2: %+v %v", m, err)
	}
	deliver(t, l, dev, id)

	// CR3: an update that changes the chapter being read is held.
	clock.advance(time.Hour)
	ingest(t, l, epubBook("Policy Book", uidA, prose(7, 5, map[int]int{5: 2, 3: 1})), "p3.epub", OutcomePublished)
	e = entryFor(t, l, dev, id)
	if e.Policy != PolicyHoldReading || e.HoldReason != "You're reading a chapter this update changes." {
		t.Fatalf("CR3: %+v", e)
	}
	// Unknown location also holds.
	state("Reading", "")
	if e = entryFor(t, l, dev, id); e.Policy != PolicyHoldReading || !strings.Contains(e.HoldReason, "can't tell which chapter") {
		t.Fatalf("CR3 unknown location: %+v", e)
	}
	// "Update now" overrides the hold for this revision.
	if err := l.Decide(id, DecisionUpdateNow); err != nil {
		t.Fatal(err)
	}
	if e = entryFor(t, l, dev, id); e.Policy != PolicyDeliver {
		t.Fatalf("update now: %+v", e)
	}
	// A manual hold wins until released.
	if err := l.Decide(id, DecisionHold); err != nil {
		t.Fatal(err)
	}
	if e = entryFor(t, l, dev, id); e.Policy != PolicyHoldUser {
		t.Fatalf("hold: %+v", e)
	}
	if err := l.Decide(id, DecisionRelease); err != nil {
		t.Fatal(err)
	}
	// CR1: no reading activity for longer than the window releases the hold.
	clock.advance((ReadingHoldDays + 1) * 24 * time.Hour)
	if e = entryFor(t, l, dev, id); e.Policy != PolicyDeliver {
		t.Fatalf("CR1 after the window: %+v", e)
	}
	// Push policy "immediate" delivers even while reading.
	state("Reading", "OEBPS/text/ch3.xhtml")
	if e = entryFor(t, l, dev, id); e.Policy != PolicyHoldReading {
		t.Fatalf("reading again: %+v", e)
	}
	if err := l.SetPushPolicy(id, model.PushImmediate); err != nil {
		t.Fatal(err)
	}
	if e = entryFor(t, l, dev, id); e.Policy != PolicyDeliver {
		t.Fatalf("immediate: %+v", e)
	}
	deliver(t, l, dev, id)

	// H5: a metadata-only change waits unless the user pushes it.
	title := "Policy Book (Revised)"
	if _, err := l.EditMetadata(id, MetadataPatch{Title: &title}); err != nil {
		t.Fatal(err)
	}
	if e = entryFor(t, l, dev, id); !e.MetadataWaits || e.NeedsMetadata {
		t.Fatalf("metadata waits: %+v", e)
	}
	if err := l.Decide(id, DecisionPushMetadata); err != nil {
		t.Fatal(err)
	}
	if e = entryFor(t, l, dev, id); !e.NeedsMetadata {
		t.Fatalf("metadata push: %+v", e)
	}
	deliver(t, l, dev, id)

	// CR6: removal on the Kobo wins until "Send again".
	if err := RemovedOnKobo(l.S.DB, dev, id, "2026-12-30T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if e = entryFor(t, l, dev, id); e != nil {
		t.Fatalf("removed on Kobo but still wanted: %+v", e)
	}
	if err := l.SendAgain(id, dev); err != nil {
		t.Fatal(err)
	}
	if e = entryFor(t, l, dev, id); e == nil || !e.NeedsNew {
		t.Fatalf("send again: %+v", e)
	}
	deliver(t, l, dev, id)

	// Trash: the device must remove the book.
	if err := l.Trash(id, true); err != nil {
		t.Fatal(err)
	}
	st, _ := l.DeviceState(nil, dev)
	if len(st.Removals) != 1 || st.Removals[0].BookID != id {
		t.Fatalf("removals %+v", st.Removals)
	}
	if err := ApplyEnvelope(l.S.DB, dev, LedgerEnvelope{BookID: id, Kind: EnvRemove}, "2026-12-30T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if st, _ = l.DeviceState(nil, dev); len(st.Removals) != 0 {
		t.Fatalf("removal not acknowledged: %+v", st.Removals)
	}
	// Restore: delivered again as a new entitlement.
	if err := l.Restore(id); err != nil {
		t.Fatal(err)
	}
	if e = entryFor(t, l, dev, id); e == nil || !e.NeedsNew {
		t.Fatalf("restored: %+v", e)
	}
}

// TestTakeOverPlaces: a Kobo that was reset is sent every book again. What was
// being read stays known, even if it is paired again before it has one of them.
func TestTakeOverPlaces(t *testing.T) {
	l, _ := newTestLib(t)
	book := ingest(t, l, epubBook("The Quiet Harbor", uidA, prose(1, 5, nil)), "harbor.epub", OutcomePublished).BookID
	for _, id := range []string{"before", "now"} {
		addDevice(t, l, id)
	}
	if _, err := l.S.DB.Exec(`UPDATE devices SET serial = '1'`); err != nil {
		t.Fatal(err)
	}
	deliver(t, l, "before", book)
	if _, err := l.RecordReadingState(l.S.DB, "before", book, ReadingState{Status: "Reading", Progress: 0.4}, `{}`); err != nil {
		t.Fatal(err)
	}
	if err := ResetLedger(l.S.DB, "before"); err != nil {
		t.Fatal(err)
	}
	if err := TakeOver(l.S.DB, "now", "2026-12-02T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	var places string
	if err := l.S.DB.QueryRow(`SELECT group_concat(device_id || ' ' || progress) FROM reading_states`).Scan(&places); err != nil || places != "now 0.4" {
		t.Errorf("known places: %s, %v", places, err)
	}
}

func TestTXTNeedsEncoding(t *testing.T) {
	l, _ := newTestLib(t)
	// Short Latin-1 text: too little evidence to be sure of the encoding.
	data := []byte("Caf\xe9 au lait, cr\xe8me br\xfbl\xe9e.\n\nNa\xefve fa\xe7ade.\n")
	res, err := l.Ingest(IngestRequest{Data: data, Filename: "Someone - Short Notes.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome == OutcomeNeedsInput {
		if res.Reason != ReasonTxtEncoding || res.Options["previews"] == nil {
			t.Fatalf("needs input: %+v", res)
		}
		res, err = l.ResolveIntake(res.IntakeID, "encoding:windows-1252")
		if err != nil {
			t.Fatal(err)
		}
	}
	if res.Outcome != OutcomePublished {
		t.Fatalf("outcome %+v", res)
	}
	rec := revision(t, l, res.BookID, 1)
	if rec.Metadata.Title != "Short Notes" || len(rec.Metadata.Authors) != 1 || rec.Metadata.Authors[0].Name != "Someone" {
		t.Fatalf("metadata %+v", rec.Metadata)
	}
}

// The user can only choose an encoding if the right one is offered, and if the
// previews show letters that the encodings disagree about.
func TestEncodingChoices(t *testing.T) {
	l, _ := newTestLib(t)
	const polish = "Zażółć gęślą jaźń, powiedział łódzki żeglarz i spojrzał na świecę."
	opening := strings.Repeat("The first pages of this book are in plain English.\n\n", 30)
	for name, c := range map[string]struct {
		enc  *charmap.Charmap
		text string
	}{
		"windows-1250": {charmap.Windows1250, polish},
		"ibm850":       {charmap.CodePage850, "Über die Brücke führte früher ein Weg für müde Füße."},
	} {
		data, err := c.enc.NewEncoder().Bytes([]byte(opening + strings.Repeat(c.text+"\n\n", 20)))
		if err != nil {
			t.Fatal(err)
		}
		res := ingest(t, l, data, name+".txt", OutcomeNeedsInput)
		previews, _ := res.Options["previews"].(map[string]string)
		if !strings.Contains(previews[name], c.text) {
			t.Errorf("%s is not among the choices, or does not show its letters: %q", name, previews)
			continue
		}
		res, err = l.ResolveIntake(res.IntakeID, "encoding:"+name)
		if err != nil || res.Outcome != OutcomePublished {
			t.Errorf("%s: %+v, %v", name, res, err)
		}
	}
}

func TestRejectedFilesAreLogged(t *testing.T) {
	l, _ := newTestLib(t)
	drm := testbooks.EPUB(testbooks.Spec{Title: "Locked", Author: "X", Chapters: prose(9, 1, nil), Rights: true})
	res := ingest(t, l, drm, "locked.epub", OutcomeRejected)
	if !strings.HasPrefix(res.Code, "DRM-") {
		t.Fatalf("code %s", res.Code)
	}
	ingest(t, l, []byte("%PDF-1.7\n"), "scan.pdf", OutcomeRejected)
	rows, err := l.Intake(10)
	if err != nil || len(rows) != 2 {
		t.Fatalf("intake rows %d %v", len(rows), err)
	}
	if books, _ := l.Books(nil, ""); len(books) != 0 {
		t.Fatalf("%d books", len(books))
	}
}
