package library

import (
	"bytes"
	"encoding/json"
	"errors"
	"image/color"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/text/encoding/charmap"

	"github.com/JonathanJiWu/ebook_sync/internal/model"
	"github.com/JonathanJiWu/ebook_sync/internal/store"
	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
)

const aKobo = "11111111-2222-4333-8444-555555555555"

// spoil damages a stored file: it is gone, cut short, or one bit is wrong.
func spoil(t *testing.T, l *Library, sum, how string) {
	t.Helper()
	p := l.S.Blobs.Path(sum)
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	switch how {
	case "missing":
		err = os.Remove(p)
	case "cut":
		err = os.WriteFile(p, data[:len(data)/2], 0o600)
	default:
		data[len(data)/2] ^= 1
		err = os.WriteFile(p, data, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func current(t *testing.T, l *Library, id string) *Book {
	t.Helper()
	b, err := l.Book(nil, id)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// open returns what the file of a version holds, as a Kobo or a browser gets it.
func open(l *Library, rec *model.RevisionRecord, device string) ([]byte, error) {
	f, err := l.OpenFile(rec, device)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

func countEvents(t *testing.T, l *Library, id, kind string) int {
	t.Helper()
	events, err := l.Events(id, 1000)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range events {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

// TestDamagedFiles: the file of a book that is damaged or gone is made again
// from the book's original. It is the same to the last byte, so that the
// Kobos notice nothing.
func TestDamagedFiles(t *testing.T) {
	l, clock := newTestLib(t)
	edited, _ := editedBook(t, l, clock) // its file still has the first title
	epub := ingest(t, l, epubBook("Standard EPUB", uidB, prose(6, 3, nil)), "epub.epub", OutcomePublished).BookID
	if _, err := l.SetRenderer(epub, "epub"); err != nil {
		t.Fatal(err)
	}
	mobi := ingest(t, l, testbooks.MOBI(testbooks.MOBISpec{Title: "Kindle Book", Author: "Ada Writer",
		HTML: "<html><body><p>" + strings.Join(prose(8, 3, nil), "</p><p>") + "</p></body></html>"}), "kindle.mobi", OutcomePublished).BookID
	text, err := charmap.Windows1252.NewEncoder().Bytes([]byte("Kapitel 1\n\nÜber den Dächern der Stadt.\n\nKapitel 2\n\nDie Straße war naß.\n"))
	if err != nil {
		t.Fatal(err)
	}
	asked := ingest(t, l, text, "dächer.txt", OutcomeNeedsInput)
	answer, err := l.ResolveIntake(asked.IntakeID, "encoding:windows-1252")
	if err != nil || answer.Outcome != OutcomePublished {
		t.Fatalf("text book: %+v, %v", answer, err)
	}
	for _, id := range []string{edited, epub, mobi, answer.BookID} {
		title := current(t, l, id).Rec.Metadata.Title
		for i, how := range []string{"changed", "cut", "missing"} {
			b := current(t, l, id)
			want, err := l.S.Blobs.Get(b.Rec.Artifact.SHA256)
			if err != nil {
				t.Fatal(err)
			}
			spoil(t, l, b.Rec.Artifact.SHA256, how)
			got, err := open(l, b.Rec, "")
			if err != nil {
				t.Errorf("%s, %s: %v", title, how, err)
				continue
			}
			if !bytes.Equal(got, want) {
				t.Errorf("%s, %s: another file", title, how)
			}
			checkFiles(t, l, how, id)
			if now := current(t, l, id); now.CurrentRev != b.CurrentRev {
				t.Errorf("%s, %s: version %d, was %d", title, how, now.CurrentRev, b.CurrentRev)
			}
			if n := countEvents(t, l, id, "file_repaired"); n != i+1 {
				t.Errorf("%s, %s: %d repairs recorded, want %d", title, how, n, i+1)
			}
		}
	}
}

// olderBuild makes the file of a book's current version look as if version 1.1.0
// of ebook_sync had made it: made again today, it has other bytes.
func olderBuild(t *testing.T, l *Library, id string) *model.RevisionRecord {
	t.Helper()
	b := current(t, l, id)
	data, err := l.S.Blobs.Get(b.Rec.Artifact.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, 0)
	sum, err := l.S.Blobs.Put(data)
	if err != nil {
		t.Fatal(err)
	}
	revs, err := l.Revisions(id)
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range revs {
		if rec.Artifact.SHA256 != b.Rec.Artifact.SHA256 { // later versions without a file of their own share it
			continue
		}
		rec.Artifact.SHA256, rec.Artifact.Size, rec.Pipeline.Version = sum, int64(len(data)), "0.1.0"
		rec.IdempotencyKey = idempotencyKey(id, rec.Source.SHA256, rec.MetadataSHA256, rec.Pipeline.Version, rec.Artifact.Format)
		js, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := l.S.DB.Exec(`UPDATE revisions SET artifact_sha256 = ?, artifact_size = ?, idempotency_key = ?, record_json = ? WHERE book_id = ? AND rev = ?`,
			sum, len(data), rec.IdempotencyKey, string(js), id, rec.Rev); err != nil {
			t.Fatal(err)
		}
	}
	return current(t, l, id).Rec
}

// TestDamagedFileOfAnOlderVersion: a file that an older ebook_sync made can
// come out differently now. Then it becomes a new version.
func TestDamagedFileOfAnOlderVersion(t *testing.T) {
	for _, asks := range []string{aKobo, ""} { // a Kobo, or a browser
		l, clock := newTestLib(t)
		id, cover := editedBook(t, l, clock)
		addDevice(t, l, aKobo)
		old := olderBuild(t, l, id)
		deliver(t, l, aKobo, id)
		if err := l.Decide(id, DecisionHold); err != nil {
			t.Fatal(err)
		}
		spoil(t, l, old.Artifact.SHA256, "changed")
		clock.advance(time.Hour)
		if _, err := open(l, old, asks); !errors.Is(err, ErrReplaced) {
			t.Fatalf("asked by %q: %v, want ErrReplaced", asks, err)
		}
		b := checkEdited(t, l, id, "after the repair", cover)
		rec := revision(t, l, id, b.CurrentRev)
		if rec.Rev != old.Rev+1 || rec.ContentRev != old.ContentRev+1 || rec.CreatedBy != "pipeline_fix" || !slices.Equal(rec.ChangeKinds, []string{"pipeline"}) {
			t.Errorf("version %d (content %d) created by %s: %v", rec.Rev, rec.ContentRev, rec.CreatedBy, rec.ChangeKinds)
		}
		if _, err := open(l, rec, asks); err != nil {
			t.Errorf("the new version's file: %v", err)
		}
		if n := countEvents(t, l, id, "file_repaired"); n != 1 {
			t.Errorf("%d repairs recorded", n)
		}
		// The user holds updates. That still counts, unless a Kobo waits for
		// the file.
		want := PolicyHoldUser
		if asks != "" {
			want = PolicyDeliver
		}
		if e := entryFor(t, l, aKobo, id); !e.NeedsContent || e.Policy != want {
			t.Errorf("asked by %q: update waits %v, %s, want %s", asks, e.NeedsContent, e.Policy, want)
		}
		// Asking for the old file again makes no further version.
		if _, err := open(l, old, aKobo); !errors.Is(err, ErrReplaced) {
			t.Errorf("the old file again: %v", err)
		}
		if now := current(t, l, id); now.CurrentRev != rec.Rev {
			t.Errorf("version %d after asking again", now.CurrentRev)
		}
		if e := entryFor(t, l, aKobo, id); e.Policy != PolicyDeliver {
			t.Errorf("a Kobo waits for a file that is gone, and its update is held: %s", e.HoldReason)
		}
	}
}

// TestDamagedOriginal: if the original is damaged too, the user hears about
// it, and adding the book again repairs both.
func TestDamagedOriginal(t *testing.T) {
	l, clock := newTestLib(t)
	file := epubBook("Harbor", uidA, prose(1, 5, nil))
	id := ingest(t, l, file, "harbor.epub", OutcomePublished).BookID
	rec := current(t, l, id).Rec
	spoil(t, l, rec.Artifact.SHA256, "changed")
	spoil(t, l, rec.Source.SHA256, "changed")
	for i := range 3 {
		if _, err := open(l, rec, aKobo); err == nil || errors.Is(err, ErrReplaced) {
			t.Fatalf("try %d: %v", i, err)
		}
	}
	if n := countEvents(t, l, id, "file_damaged"); n != 1 {
		t.Errorf("%d events after three tries in a row, want 1", n)
	}
	clock.advance(time.Hour)
	if _, err := open(l, rec, aKobo); err == nil {
		t.Fatal("opened a damaged file")
	}
	if n := countEvents(t, l, id, "file_damaged"); n != 2 {
		t.Errorf("%d events an hour later, want 2", n)
	}
	if _, err := l.SetRenderer(id, "epub"); err == nil || !strings.Contains(err.Error(), "Add the book again") {
		t.Errorf("switching the renderer without the original: %v", err)
	}

	res := ingest(t, l, file, "harbor.epub", OutcomeDuplicate)
	if res.BookID != id || !strings.Contains(res.Message, "repaired") {
		t.Errorf("added again: %+v", res)
	}
	checkFiles(t, l, "after adding it again", id)
	if _, err := open(l, rec, aKobo); err != nil {
		t.Error(err)
	}
	if now := current(t, l, id); now.CurrentRev != 1 {
		t.Errorf("version %d after the repair", now.CurrentRev)
	}
	if res := ingest(t, l, file, "harbor.epub", OutcomeDuplicate); res.Message != "Already in your library." {
		t.Errorf("added once more: %s", res.Message)
	}
	if _, err := l.SetRenderer(id, "epub"); err != nil {
		t.Errorf("switching the renderer after the repair: %v", err)
	}
}

// TestAddAgainRepairs: adding a book that is there already brings back any
// stored file of it that is damaged or missing.
func TestAddAgainRepairs(t *testing.T) {
	l, clock := newTestLib(t)
	withCover := epubBook("Harbor", uidA, prose(1, 5, nil))
	drawn := testbooks.EPUB(testbooks.Spec{Title: "Field Notes", Author: "Ada Writer", Language: "en", UniqueID: uidB, Chapters: prose(4, 3, nil)})
	for _, file := range [][]byte{withCover, drawn} {
		id := ingest(t, l, file, "book.epub", OutcomePublished).BookID
		title := "A Better Title"
		if _, err := l.EditMetadata(id, MetadataPatch{Title: &title}); err != nil {
			t.Fatal(err)
		}
		rec := current(t, l, id).Rec
		for what, sum := range map[string]string{
			"original": rec.Source.SHA256, "file": rec.Artifact.SHA256, "cover": rec.Cover.SHA256,
			"text": rec.ContentFingerprint.Spine[1].ParagraphHashesBlob,
		} {
			for _, how := range []string{"changed", "missing"} {
				spoil(t, l, sum, how)
				if res := ingest(t, l, file, "book.epub", OutcomeDuplicate); !strings.Contains(res.Message, "repaired") {
					t.Errorf("%s %s: %s", what, how, res.Message)
				}
				if err := l.S.Blobs.Verify(sum); err != nil {
					t.Errorf("%s %s: %v", what, how, err)
				}
			}
		}
		if now := current(t, l, id); now.CurrentRev != 2 {
			t.Errorf("version %d after the repairs", now.CurrentRev)
		}
		// In the Trash too: it can be restored from there.
		if err := l.Trash(id, true); err != nil {
			t.Fatal(err)
		}
		spoil(t, l, rec.Artifact.SHA256, "missing")
		if res := ingest(t, l, file, "book.epub", OutcomeDuplicate); res.Reason != ReasonInTrash {
			t.Errorf("in the Trash: %+v", res)
		}
		if err := l.S.Blobs.Verify(rec.Artifact.SHA256); err != nil {
			t.Errorf("in the Trash: %v", err)
		}
		clock.advance(time.Minute)
	}
}

// TestCoverChosenAgain: a cover that the user chose is not in the book's
// original. If it is damaged, choosing the same picture again brings it back.
func TestCoverChosenAgain(t *testing.T) {
	l, _ := newTestLib(t)
	id := ingest(t, l, epubBook("Harbor", uidA, prose(1, 5, nil)), "harbor.epub", OutcomePublished).BookID
	picture := MetadataPatch{CoverImage: jpegCover(t, color.RGBA{200, 30, 30, 255})}
	if _, err := l.EditMetadata(id, picture); err != nil {
		t.Fatal(err)
	}
	spoil(t, l, current(t, l, id).Rec.Cover.SHA256, "changed")
	if _, err := l.EditMetadata(id, picture); err != nil {
		t.Fatal(err)
	}
	b := current(t, l, id)
	if err := l.S.Blobs.Verify(b.Rec.Cover.SHA256); err != nil || b.CurrentRev != 2 {
		t.Errorf("version %d: %v", b.CurrentRev, err)
	}
}

// TestRollbackToADamagedVersion: going back to an earlier version works if its
// file can be made again, and changes nothing if not.
func TestRollbackToADamagedVersion(t *testing.T) {
	l, clock := newTestLib(t)
	id := ingest(t, l, epubBook("Harbor", uidA, prose(1, 5, nil)), "harbor.epub", OutcomePublished).BookID
	clock.advance(time.Hour)
	ingest(t, l, epubBook("Harbor", uidA, prose(1, 5, map[int]int{2: 1})), "harbor-2.epub", OutcomePublished)
	first := revision(t, l, id, 1)

	spoil(t, l, first.Artifact.SHA256, "missing")
	source, err := l.S.Blobs.Get(first.Source.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	spoil(t, l, first.Source.SHA256, "missing")
	if _, err := l.Rollback(id, 1); err == nil || current(t, l, id).CurrentRev != 2 {
		t.Fatalf("version %d, %v: went back to a version without a file", current(t, l, id).CurrentRev, err)
	}
	if _, err := l.S.Blobs.Put(source); err != nil {
		t.Fatal(err)
	}
	clock.advance(time.Hour)
	if _, err := l.Rollback(id, 1); err != nil {
		t.Fatal(err)
	}
	if b := current(t, l, id); b.CurrentRev != 3 || b.Rec.Artifact.SHA256 != first.Artifact.SHA256 {
		t.Errorf("version %d with file %s", b.CurrentRev, b.Rec.Artifact.SHA256)
	}
	checkFiles(t, l, "after going back", id)
}

// TestRepairOnce: several Kobos that ask for a damaged file at once cause one
// repair, and all get the file.
func TestRepairOnce(t *testing.T) {
	l, _ := newTestLib(t)
	id := ingest(t, l, epubBook("Harbor", uidA, prose(1, 5, nil)), "harbor.epub", OutcomePublished).BookID
	rec := current(t, l, id).Rec
	spoil(t, l, rec.Artifact.SHA256, "changed")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if data, err := open(l, rec, aKobo); err != nil || store.SHA256Hex(data) != rec.Artifact.SHA256 {
				t.Errorf("%d bytes, %v", len(data), err)
			}
		})
	}
	wg.Wait()
	if n := countEvents(t, l, id, "file_repaired"); n != 1 {
		t.Errorf("%d repairs", n)
	}
}
