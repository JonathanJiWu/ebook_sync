package watch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/library"
	"github.com/JonathanJiWu/ebook_sync/internal/store"
	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
)

// folder is a watched Kobo folder whose clock the test turns.
type folder struct {
	*testing.T
	w    *Watcher
	l    *library.Library
	root string
	log  bytes.Buffer
	now  time.Time
}

func newFolder(t *testing.T) *folder {
	t.Helper()
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	f := &folder{T: t, l: library.New(s), root: filepath.Join(t.TempDir(), "Kobo"), now: time.Now()}
	f.w = New(f.l, f.root, slog.New(slog.NewTextHandler(&f.log, nil)))
	if err := os.MkdirAll(f.root, 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}

// put writes a file into the folder, with a modification time of its own.
func (f *folder) put(name string, data []byte) string {
	f.Helper()
	p := filepath.Join(f.root, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		f.Fatal(err)
	}
	f.now = f.now.Add(time.Second)
	if err := os.Chtimes(p, f.now, f.now); err != nil {
		f.Fatal(err)
	}
	return p
}

func (f *folder) remove(name string) {
	f.Helper()
	if err := os.Remove(filepath.Join(f.root, name)); err != nil {
		f.Fatal(err)
	}
}

func (f *folder) move(from, to string) {
	f.Helper()
	p := filepath.Join(f.root, to)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.Fatal(err)
	}
	if err := os.Rename(filepath.Join(f.root, from), p); err != nil {
		f.Fatal(err)
	}
}

// look has the watcher look at the folder, and again after some time.
func (f *folder) look(after time.Duration) {
	f.w.look(f.now)
	f.now = f.now.Add(after)
	f.w.Settle(context.Background(), f.now)
}

// settled is long enough for a new file to be added and for one that is gone
// to be asked about.
const settled = time.Minute

func (f *folder) books() []*library.Book {
	f.Helper()
	books, err := f.l.Books(nil, "active")
	if err != nil {
		f.Fatal(err)
	}
	return books
}

func (f *folder) wantBooks(n int, when string) {
	f.Helper()
	if got := len(f.books()); got != n {
		f.Fatalf("%s: %d books in the library, want %d\n%s", when, got, n, f.log.String())
	}
}

// wantMissing checks which files the app asks about, by the title of their
// book.
func (f *folder) wantMissing(when string, titles ...string) {
	f.Helper()
	m, err := MissingFiles(f.l)
	if err != nil {
		f.Fatal(err)
	}
	var got []string
	for _, x := range m {
		got = append(got, x.Title)
	}
	if fmt.Sprint(got) != fmt.Sprint(titles) {
		f.Fatalf("%s: the app asks about %v, want %v", when, got, titles)
	}
}

// wantRefused checks which files the app lists as not added, the latest
// first: "name: a part of the message".
func (f *folder) wantRefused(when string, want ...string) []Refused {
	f.Helper()
	list, err := RefusedFiles(f.l)
	if err != nil {
		f.Fatal(err)
	}
	ok := len(list) == len(want)
	for i := 0; ok && i < len(list); i++ {
		name, part, _ := strings.Cut(want[i], ": ")
		ok = list[i].Filename == name && strings.Contains(list[i].Message, part)
	}
	if !ok {
		f.Fatalf("%s: refused %+v, want %q\n%s", when, list, want, f.log.String())
	}
	return list
}

func (f *folder) intakeRows() int {
	f.Helper()
	rows, err := f.l.Intake(1000)
	if err != nil {
		f.Fatal(err)
	}
	return len(rows)
}

func book(edits map[int]int) []byte {
	return testbooks.EPUB(testbooks.Spec{Title: "Folder Book", Author: "Ada Writer", Language: "en",
		UniqueID: "urn:uuid:dddddddd-4444-4444-8444-444444444444", Chapters: testbooks.Prose(5, 4, edits), Cover: true})
}

// numbered makes different books.
func numbered(i int) []byte {
	return testbooks.EPUB(testbooks.Spec{Title: fmt.Sprintf("Harbor %02d", i), Author: "Ada Writer", Language: "en",
		UniqueID: fmt.Sprintf("urn:uuid:00000000-0000-4000-8000-%012d", i), Chapters: testbooks.Prose(uint64(i), 4, nil), Cover: true})
}

func TestFolderImport(t *testing.T) {
	f := newFolder(t)
	p := f.put("Series/folder-book.epub", book(nil))
	f.put("other.epub.crdownload", []byte("partial"))
	f.put("cover.jpg", []byte("a picture"))
	f.look(time.Second)
	f.wantBooks(0, "before the file was stable")
	f.look(3 * time.Second)
	f.wantBooks(1, "once it was")
	b := f.books()[0]
	if b.OriginPath != p {
		t.Fatalf("the book is from %s, want %s", b.OriginPath, p)
	}

	// The same path with new contents: an update of the same book (rule 3).
	f.put("Series/folder-book.epub", book(map[int]int{2: 1}))
	f.look(settled)
	if b, _ := f.l.Book(nil, b.BookID); b.CurrentRev != 2 {
		t.Fatalf("rev %d after the file changed", b.CurrentRev)
	}
	// An unchanged file is not imported again.
	f.look(settled)
	if n := f.intakeRows(); n != 2 {
		t.Fatalf("%d intake rows", n)
	}

	// Deleting the file is reported, not propagated.
	f.remove("Series/folder-book.epub")
	f.look(settled)
	f.wantMissing("after deleting the file", "Folder Book")
	f.wantBooks(1, "after deleting the file")
	if err := Forget(f.l, p); err != nil {
		t.Fatal(err)
	}
	f.wantMissing("after \"Keep it\"")
	f.look(settled)
	f.wantMissing("later")
}

// A file that cannot be added is listed for the user, with the reason, for as
// long as it lies in the folder and the user has not seen it.
func TestRefusedFiles(t *testing.T) {
	f := newFolder(t)
	f.put("broken.epub", book(nil)[:3000])
	f.put("paper.pdf", []byte("%PDF-1.7"))
	f.put("comic.cbz", []byte("PK\x03\x04"))
	large := f.put("large.epub", nil)
	if err := os.Truncate(large, 301<<20); err != nil {
		t.Fatal(err)
	}
	all := []string{"paper.pdf: PDF files are not supported", "large.epub: larger than 300 MB", "comic.cbz: Comic files (CBZ, CBR) are not supported", "broken.epub: damaged"}
	for range 3 {
		f.look(settled)
	}
	f.wantBooks(0, "with only files that cannot be added")
	list := f.wantRefused("after three looks", all...)
	if n := f.intakeRows(); n != 4 {
		t.Fatalf("%d intake rows for four files", n)
	}

	// A good file in its place, or none, ends it.
	f.put("broken.epub", book(nil))
	f.remove("large.epub")
	f.look(settled)
	f.wantBooks(1, "with a good file in place of the damaged one")
	f.wantRefused("then", all[0], all[2])

	// "OK" hides the files listed so far, but not what comes later.
	if err := Dismiss(f.l, list[0].ID); err != nil {
		t.Fatal(err)
	}
	f.wantRefused("after \"OK\"")
	f.look(settled)
	f.wantRefused("later")
	f.put("broken.epub", book(nil)[:2000])
	f.look(settled)
	f.wantRefused("when a file is damaged now", all[3])
	f.wantBooks(1, "then")
}

// A refused file stays on the list, and a new version tries it again, however
// long it has been in the folder. Older records of it are not needed.
func TestRefusedLongAgo(t *testing.T) {
	f := newFolder(t)
	good := numbered(1)
	p := f.put("broken.epub", append([]byte("??"), good[2:]...))
	written := f.now
	f.put("replaced.epub", book(nil)[:2000])
	f.put("deleted.pdf", []byte("%PDF-1.7"))
	f.look(settled)
	f.put("replaced.epub", book(nil)[:3000])
	f.look(settled)
	f.remove("deleted.pdf")
	f.look(settled)
	f.wantRefused("at first", "replaced.epub: damaged", "broken.epub: damaged")
	if n := f.intakeRows(); n != 4 {
		t.Fatalf("%d records at first", n)
	}
	for day := 1; day <= 60; day++ {
		f.l.Now = func() time.Time { return time.Now().AddDate(0, 0, day) }
		if err := f.l.CleanUp(); err != nil {
			t.Fatal(err)
		}
	}
	f.wantRefused("60 days later", "replaced.epub: damaged", "broken.epub: damaged")
	if n := f.intakeRows(); n != 2 {
		t.Errorf("%d records of two files", n)
	}

	if err := errors.Join(os.WriteFile(p, good, 0o644), os.Chtimes(p, written, written), store.KVSet(f.l.S.DB, triedKey, "0.1.0")); err != nil {
		t.Fatal(err)
	}
	f.w = New(f.l, f.root, slog.New(slog.NewTextHandler(&f.log, nil)))
	f.look(settled)
	f.wantBooks(1, "with a version that can read it")
	f.wantRefused("then", "replaced.epub: damaged")
}

// The app looks at the list each time it hears of a change. After the last
// one, it must have seen every file.
func TestToldOfRefusedFiles(t *testing.T) {
	f := newFolder(t)
	news := f.l.Subscribe()
	for i := range 20 {
		seen, stop, stopped := 0, make(chan struct{}), make(chan struct{})
		look := func() {
			list, err := RefusedFiles(f.l)
			if err != nil {
				t.Error(err)
			}
			seen = len(list)
		}
		go func() {
			defer close(stopped)
			for {
				select {
				case <-news:
					look()
				case <-stop:
					if len(news) > 0 {
						<-news
						look()
					}
					return
				}
			}
		}()
		f.put(fmt.Sprintf("paper %d.pdf", i), []byte("%PDF-1.7"))
		f.look(settled)
		close(stop)
		<-stopped
		if seen != i+1 {
			t.Fatalf("the app has seen %d of %d files", seen, i+1)
		}
	}
}

// A new version may read what an older one refused: it tries such files once
// more. It asks nothing again that the user has answered.
func TestRefusedByAnOlderVersion(t *testing.T) {
	f := newFolder(t)
	// refused puts a good book in the folder that ebook_sync has refused.
	refused := func(name string, i int) {
		good := numbered(i)
		p := f.put(name, append([]byte("??"), good[2:]...))
		written := f.now
		f.look(settled)
		if err := errors.Join(os.WriteFile(p, good, 0o644), os.Chtimes(p, written, written)); err != nil {
			t.Fatal(err)
		}
	}
	refused("seen.epub", 1)
	f.put("seen.pdf", []byte("%PDF-1.7"))
	f.look(settled)
	if err := Dismiss(f.l, f.wantRefused("at first", "seen.pdf: not supported", "seen.epub: damaged")[0].ID); err != nil {
		t.Fatal(err)
	}
	refused("new.epub", 2)
	f.put("new.pdf", []byte("%PDF-1.7"))
	f.put("notes.txt", []byte("caf\xe9 na\xefve"))
	f.look(settled)
	list, err := f.l.Intake(10)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range list {
		if r.Outcome == library.OutcomeNeedsInput {
			if _, err := f.l.ResolveIntake(r.ID, "dismiss"); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.wantRefused("before the update", "new.pdf: not supported", "new.epub: damaged")
	rows := f.intakeRows()

	restart := func() {
		f.w = New(f.l, f.root, slog.New(slog.NewTextHandler(&f.log, nil)))
		f.look(settled)
		f.look(settled)
	}
	restart()
	f.wantBooks(0, "after a restart of the same version")
	if err := store.KVSet(f.l.S.DB, triedKey, "0.1.0"); err != nil {
		t.Fatal(err)
	}
	restart()
	f.wantBooks(2, "after the update")
	f.wantRefused("after the update", "new.pdf: not supported")
	tried := strings.Count(f.log.String(), "looked at a file")
	restart()
	if n := strings.Count(f.log.String(), "looked at a file"); n != tried {
		t.Errorf("%d files were tried again at the next start", n-tried)
	}
	// The PDF files are refused as before, and the text was not asked about.
	if n := f.intakeRows(); n != rows+2 {
		t.Errorf("%d more records for two new books", n-rows)
	}
}

// A file that another program still holds is added as soon as it can be read.
// The user hears of it only when that takes long.
func TestFileInUse(t *testing.T) {
	f := newFolder(t)
	release := hold(t, f.put("copying.epub", book(nil)))
	f.look(3 * time.Second)
	f.wantRefused("at first")
	for range 30 {
		f.look(3 * time.Second)
	}
	f.wantRefused("after more than a minute", "copying.epub: could not be read")
	if n := f.intakeRows(); n != 1 {
		t.Fatalf("%d intake rows for one file", n)
	}
	release()
	f.look(2 * time.Minute)
	f.look(3 * time.Second)
	f.wantBooks(1, "once the file can be read")
	f.wantRefused("then")
}

// A book that could not be saved, for want of space, is tried again: at first
// soon, then less and less often.
func TestTriedAgain(t *testing.T) {
	f := newFolder(t)
	tmp := filepath.Join(f.l.S.Dir, "blobs", "tmp")
	if err := os.RemoveAll(tmp); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmp, []byte("in the way"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.put("book.epub", book(nil))
	f.look(3 * time.Second)
	list := f.wantRefused("when it could not be saved", "book.epub: could not be published")
	tries := func() int { return strings.Count(f.log.String(), "adding a file") }
	if n := tries(); n != 1 {
		t.Fatalf("%d tries at first", n)
	}
	for range 60 * 60 / 5 {
		f.look(5 * time.Second)
	}
	if n := tries(); n < 5 || n > 12 {
		t.Errorf("%d tries in an hour", n)
	}
	if n := f.intakeRows(); n != 1 {
		t.Errorf("%d intake rows for one file", n)
	}
	if err := Dismiss(f.l, list[0].ID); err != nil {
		t.Fatal(err)
	}
	f.look(2 * time.Hour)
	f.wantRefused("tried again after \"OK\"")

	if err := os.Remove(tmp); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	f.look(2 * time.Hour)
	f.wantBooks(1, "once there is space")
	f.look(settled)
	if n := f.intakeRows(); n != 2 {
		t.Errorf("%d intake rows: added more than once?", n)
	}
}

// The app does not ask about a file that was moved or renamed in the folder,
// or whose copy is still there.
func TestMovedFile(t *testing.T) {
	f := newFolder(t)
	f.put("a.epub", numbered(1))
	f.look(settled)
	f.move("a.epub", "Series/one.epub")
	f.look(settled)
	f.wantMissing("after moving the file")
	f.put("copy.epub", numbered(1))
	f.look(settled)
	f.remove("Series/one.epub")
	f.look(settled)
	f.wantMissing("with a copy left")
	f.put("one.epub", numbered(1))
	f.look(settled)
	f.remove("copy.epub")
	f.remove("one.epub")
	f.look(settled)
	f.wantMissing("without any copy", "Harbor 01")
	f.wantBooks(1, "in the end")

	// It asks no longer once the file is back, wherever that is.
	f.put("back/one.epub", numbered(1))
	f.look(settled)
	f.look(settled)
	f.wantMissing("with the file back in another place")
}

// Some programs save a file by deleting it first. That is not a deletion.
func TestReplacedFile(t *testing.T) {
	f := newFolder(t)
	f.put("a.epub", book(nil))
	f.look(settled)
	f.remove("a.epub")
	f.look(3 * time.Second)
	f.wantMissing("three seconds after it went")
	f.put("a.epub", book(map[int]int{2: 1}))
	f.look(settled)
	f.wantMissing("with the file back")
	if b := f.books()[0]; b.CurrentRev != 2 {
		t.Fatalf("rev %d", b.CurrentRev)
	}

	// The system says right away that the file is back. The watcher does not
	// wait for its next look at the whole folder, a minute later.
	for i, back := range []func(){
		func() { f.move("../away.epub", "a.epub") },
		func() { f.put("a.epub", book(map[int]int{2: 1})) },
		func() { f.put("a.epub", book(map[int]int{2: 2})) },
	} {
		f.move("a.epub", "../away.epub")
		f.look(time.Second)
		back()
		f.w.touch(filepath.Join(f.root, "a.epub"), f.now)
		f.now = f.now.Add(settled)
		f.w.Settle(context.Background(), f.now)
		f.wantMissing(fmt.Sprintf("back in time (%d)", i+1))
	}
	if b := f.books()[0]; b.CurrentRev != 3 {
		t.Fatalf("rev %d in the end", b.CurrentRev)
	}
}

// The folder can be on a drive that is not always there. Its books are not
// "removed" then, and the watcher goes on when the drive is back.
func TestFolderAway(t *testing.T) {
	f := newFolder(t)
	var problems []error
	f.w.Report = func(err error) { problems = append(problems, err) }
	for i := range 3 {
		f.put(fmt.Sprintf("%d.epub", i), numbered(i))
	}
	f.look(settled)
	f.wantBooks(3, "at first")
	if len(problems) != 0 {
		t.Fatalf("problems with a good folder: %v", problems)
	}

	// A file where the folder was: the folder cannot be opened or made.
	if err := os.Rename(f.root, f.root+" away"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.root, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		f.look(settled)
	}
	f.wantMissing("while the folder is away")
	if len(problems) != 1 || problems[0] == nil || !strings.Contains(problems[0].Error(), f.root) {
		t.Fatalf("reported %v, want one problem with the folder", problems)
	}

	if err := os.Remove(f.root); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(f.root+" away", f.root); err != nil {
		t.Fatal(err)
	}
	f.put("new.epub", numbered(9))
	f.look(settled)
	f.wantBooks(4, "with the folder back")
	if len(problems) != 2 || problems[1] != nil {
		t.Fatalf("reported %v, want the end of the problem", problems)
	}

	// An empty folder in its place (a drive that is not mounted) asks about
	// the files, but no longer once they are back.
	if err := os.Rename(f.root, f.root+" away"); err != nil {
		t.Fatal(err)
	}
	f.look(settled)
	if m, _ := MissingFiles(f.l); len(m) != 4 {
		t.Fatalf("%d files missing from an empty folder", len(m))
	}
	if err := os.Remove(f.root); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(f.root+" away", f.root); err != nil {
		t.Fatal(err)
	}
	f.look(settled)
	f.wantMissing("with the files back")
	if n := f.intakeRows(); n != 4 {
		t.Fatalf("%d intake rows for four books", n)
	}
}

// A link to a book elsewhere is added once, not every minute.
func TestLinkedFile(t *testing.T) {
	f := newFolder(t)
	real := filepath.Join(t.TempDir(), "real.epub")
	if err := os.WriteFile(real, book(nil), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(f.root, "link.epub")); err != nil {
		t.Skip("no links here: ", err)
	}
	for range 3 {
		f.look(settled)
	}
	f.wantBooks(1, "with a link")
	if n := f.intakeRows(); n != 1 {
		t.Fatalf("%d intake rows after three looks", n)
	}
	if err := os.WriteFile(real, book(map[int]int{2: 1}), 0o600); err != nil {
		t.Fatal(err)
	}
	f.look(settled)
	if b := f.books()[0]; b.CurrentRev != 2 {
		t.Fatalf("rev %d after the linked file changed", b.CurrentRev)
	}
}

// The Kobo folder can be a link to a folder on another disk.
func TestLinkedFolder(t *testing.T) {
	f := newFolder(t)
	real := filepath.Join(t.TempDir(), "Books")
	if err := errors.Join(os.Mkdir(real, 0o755), os.Remove(f.root)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, f.root); err != nil {
		t.Skip("no links here: ", err)
	}
	p := f.put("Series/one.epub", numbered(1))
	f.look(settled)
	f.wantBooks(1, "with a linked folder")
	if b := f.books()[0]; b.OriginPath != p {
		t.Errorf("the book is from %s, want %s", b.OriginPath, p)
	}
	f.look(settled)
	f.wantMissing("later")
	f.remove("Series/one.epub")
	f.look(settled)
	f.wantMissing("after deleting the file", "Harbor 01")

	// The system tells about changes in it, too.
	w := New(f.l, f.root, nil)
	w.Stable, w.Rescan = 50*time.Millisecond, time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); w.Run(ctx) }()
	defer func() { cancel(); <-done }()
	for i := 2; len(f.books()) < 3; i++ { // the first may be there before the watcher is
		if i > 200 {
			t.Fatalf("%d books after 20 seconds", len(f.books()))
		}
		f.put(fmt.Sprintf("Series/%d.epub", i%2+2), numbered(i%2+2))
		time.Sleep(100 * time.Millisecond)
	}
}

// A file that waited for the user's answer counts as the file of its book
// afterwards, also when it got another name meanwhile.
func TestAnsweredFile(t *testing.T) {
	f := newFolder(t)
	second := testbooks.EPUB(testbooks.Spec{Title: "Folder Book", Author: "Ada Writer", Language: "en",
		UniqueID: "urn:uuid:eeeeeeee-4444-4444-8444-444444444444", Chapters: testbooks.Prose(6, 4, nil)})
	f.put("a.epub", book(nil))
	f.put("c.epub", second[:3000])
	f.look(settled)
	f.wantRefused("at first", "c.epub: damaged")
	f.put("b.epub", second)
	f.look(settled)
	f.move("b.epub", "c.epub")
	f.look(settled)
	f.wantRefused("with a good file in its place, which waits for an answer")
	rows, err := f.l.Intake(100)
	if err != nil {
		t.Fatal(err)
	}
	var asked []int64
	for _, r := range rows {
		if r.Outcome == library.OutcomeNeedsInput {
			asked = append(asked, r.ID)
		}
	}
	if len(asked) != 1 {
		t.Fatalf("%d questions about the second file: %+v", len(asked), rows)
	}
	if _, err := f.l.ResolveIntake(asked[0], "new"); err != nil {
		t.Fatal(err)
	}
	f.wantBooks(2, "after \"Add as a separate book\"")
	f.remove("c.epub")
	f.look(settled)
	f.wantMissing("after deleting the second file", "Folder Book")
}

// Stopping the watcher (the program ends, or the user chooses another folder)
// does not wait until all new files are added. The next start goes on.
func TestStopWhileAdding(t *testing.T) {
	f := newFolder(t)
	const n = 8
	for i := range n {
		f.put(fmt.Sprintf("%02d.epub", i), numbered(i))
	}
	// stopAfter runs the watcher and stops it when it has looked at so many
	// files. It gives up after two minutes.
	stopAfter := func(files int) {
		ctx, stop := context.WithTimeout(context.Background(), 2*time.Minute)
		defer stop()
		looked := 0
		w := New(f.l, f.root, slog.New(slog.NewTextHandler(lines(func(line string) {
			if strings.Contains(line, "looked at a file") {
				if looked++; looked == files {
					stop()
				}
			}
		}), nil)))
		w.Stable = 50 * time.Millisecond
		w.Run(ctx)
	}
	stopAfter(1)
	f.wantBooks(1, "after stopping the watcher at the first file")
	stopAfter(n - 1)
	f.wantBooks(n, "after the next start")
}

// lines is told each line of a log.
type lines func(line string)

func (f lines) Write(b []byte) (int, error) {
	f(string(b))
	return len(b), nil
}
