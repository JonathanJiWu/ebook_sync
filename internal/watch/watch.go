// Package watch adds the books that are copied into the Kobo folder (plan
// section 2.3). A file counts once its size and modification time have been
// stable for two seconds and it has no partial-download suffix. Deleting a
// file never removes a book by itself: it is reported so the user can decide.
// So is a file that cannot be added.
package watch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/JonathanJiWu/ebook_sync/internal/library"
	"github.com/JonathanJiWu/ebook_sync/internal/model"
	"github.com/JonathanJiWu/ebook_sync/internal/pipeline"
	"github.com/JonathanJiWu/ebook_sync/internal/store"
)

// Book file extensions the watcher picks up.
var extensions = map[string]bool{".epub": true, ".kepub": true, ".txt": true, ".mobi": true, ".azw": true, ".azw3": true, ".prc": true}

// Suffixes of files that are still being written.
var partial = []string{".crdownload", ".part", ".partial", ".download", ".tmp", ".ebsync-tmp"}

// Candidate reports whether a file name looks like a finished book. Formats
// that are not supported but that the user may expect to work count too, so
// that the app can say so.
func Candidate(name string) bool {
	base := filepath.Base(name)
	if strings.HasPrefix(base, ".") || strings.HasPrefix(base, "~$") {
		return false
	}
	lower := strings.ToLower(base)
	for _, s := range partial {
		if strings.HasSuffix(lower, s) {
			return false
		}
	}
	return extensions[filepath.Ext(lower)] || pipeline.Unsupported(lower) != nil
}

const (
	// The first pause before a file is tried again. It doubles each time.
	firstPause = 5 * time.Second
	// A file that cannot be read is mostly one that is still being copied.
	// The user hears of it when that takes longer than this.
	readableWithin = time.Minute
	// A file on which the program died this often is left alone.
	maxDeaths = 2
)

var errDeadly = model.Rejectf("FMT-007", model.RejectDamaged,
	"ebook_sync stopped working %d times while it was adding this file, so it leaves the file alone now. You can still try to add it with “Add books”.", maxDeaths)

// sig tells whether a file has changed.
type sig struct{ size, mtime int64 }

func sigOf(fi fs.FileInfo) sig { return sig{fi.Size(), fi.ModTime().UnixNano()} }

// never is the sig of no file: one that is known with it is looked at again.
var never = sig{-1, 0}

// waiting is a new or changed file that has not changed since then.
type waiting struct {
	sig
	since time.Time
}

// failure is a file that could not be read or saved for a reason that lies
// outside of it: another program still holds it, or the disk is full. It is
// tried again, at first soon, then less and less often.
type failure struct {
	sig
	since time.Time
	tries int
	next  time.Time
}

// attempt is a file that is being added. It is written down before that and
// crossed out afterwards. One that is still written down when the program
// starts is a file on which the program died.
type attempt struct {
	Size  int64 `json:"size"`
	Mtime int64 `json:"mtime_ns"`
	Times int   `json:"times"`
}

// Watcher watches one folder tree.
type Watcher struct {
	L      *library.Library
	Root   string
	Stable time.Duration // a file is complete when it has not changed for so long
	// GoneFor is when a known file counts as gone. Until then it may just be
	// on its way to another place in the folder, or about to be replaced.
	GoneFor time.Duration
	Rescan  time.Duration
	Log     *slog.Logger
	// Report is told when the folder cannot be opened (it is on a drive that
	// is not there, for example), and nil when it can be again.
	Report func(error)

	fw      *fsnotify.Watcher // nil: the system does not report changes
	watched bool              // the folder tree was added to fw
	away    bool              // the folder cannot be opened
	pending map[string]waiting
	failing map[string]failure
	gone    map[string]time.Time // known files that are not there, since when
	adding  map[string]attempt
}

// New creates a watcher for root.
func New(l *library.Library, root string, log *slog.Logger) *Watcher {
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	// Paths are stored as identities (watched_files, OriginPath), so they
	// must not depend on the working directory the hub started in.
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	w := &Watcher{L: l, Root: root, Stable: 2 * time.Second, GoneFor: 5 * time.Second, Rescan: time.Minute, Log: log,
		pending: map[string]waiting{}, failing: map[string]failure{}, gone: map[string]time.Time{}, adding: map[string]attempt{}}
	_ = json.Unmarshal([]byte(store.KVGet(l.S.DB, addingKey)), &w.adding)
	for p := range w.adding {
		if _, err := os.Stat(p); err != nil {
			delete(w.adding, p)
		}
	}
	w.tryRefused()
	return w
}

// tryRefused has the files that an older version of the converter refused
// looked at again, once: this version may take them.
func (w *Watcher) tryRefused() {
	if store.KVGet(w.L.S.DB, triedKey) == pipeline.Version {
		return
	}
	_, err := w.L.S.DB.Exec(`UPDATE watched_files SET size = ?, mtime_ns = ? WHERE path IN (SELECT i.origin_path FROM intake i
		WHERE i.outcome = ? AND NOT EXISTS (SELECT 1 FROM intake later WHERE later.origin_path = i.origin_path AND later.id > i.id))`,
		never.size, never.mtime, library.OutcomeRejected)
	if err == nil {
		err = store.KVSet(w.L.S.DB, triedKey, pipeline.Version)
	}
	if err != nil {
		w.Log.Warn("cannot try again the files that an older version refused", "err", err)
	}
}

// Run watches until ctx is done. A file that is being added is finished, the
// others wait for the next start.
func (w *Watcher) Run(ctx context.Context) {
	var events chan fsnotify.Event
	var errs chan error
	if fw, err := fsnotify.NewWatcher(); err != nil {
		w.Log.Warn("the system does not report changes in the Kobo folder; looking at it every minute", "err", err)
	} else {
		defer fw.Close()
		w.fw, events, errs = fw, fw.Events, fw.Errors
	}
	w.look(time.Now())
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	rescan := time.NewTicker(w.Rescan)
	defer rescan.Stop()
	moved := false // files or folders came or went
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-events:
			switch fi, err := os.Lstat(ev.Name); {
			case ev.Has(fsnotify.Remove) || ev.Has(fsnotify.Rename):
				moved = true
			case ev.Has(fsnotify.Create) && err == nil && fi.IsDir():
				w.addTree(ev.Name)
				moved = true
			case Candidate(ev.Name):
				w.touch(ev.Name, time.Now())
			}
		case err := <-errs:
			w.Log.Warn("watch error", "err", err)
		case <-tick.C:
			if moved {
				moved = false
				w.look(time.Now())
			}
			w.Settle(ctx, time.Now())
		case <-rescan.C:
			w.look(time.Now())
		}
	}
}

func (w *Watcher) addTree(dir string) {
	if w.fw == nil {
		return
	}
	walk(dir, func(p string, d fs.DirEntry) {
		if !d.IsDir() {
			return
		}
		if err := w.fw.Add(p); err != nil {
			w.Log.Warn("cannot watch folder", "path", p, "err", err)
		}
	})
}

// walk goes through a folder, which may be a link to another one, and all it
// holds. It leaves out folders whose names begin with a dot, and does not
// follow links in the folder.
func walk(dir string, visit func(p string, d fs.DirEntry)) {
	root := dir
	if !os.IsPathSeparator(root[len(root)-1]) {
		root += string(filepath.Separator) // the folder, not the link
	}
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return nil
		case p == root:
			p = dir
		case d.IsDir() && strings.HasPrefix(d.Name(), "."):
			return filepath.SkipDir
		}
		visit(p, d)
		return nil
	})
}

// open makes sure that the folder is there and can be read.
func (w *Watcher) open() error {
	err := os.MkdirAll(w.Root, 0o755)
	if err == nil {
		var d *os.File
		if d, err = os.Open(w.Root); err == nil {
			_, err = d.Readdirnames(1)
			d.Close()
		}
	}
	if err == nil || err == io.EOF {
		return nil
	}
	return fmt.Errorf("%s cannot be opened: %s. ebook_sync tries again every minute", w.Root, store.Why(err))
}

// look goes through the folder: new or changed files become pending, and
// known files that are not there are noted as gone.
func (w *Watcher) look(now time.Time) {
	err := w.open()
	if away := err != nil; away != w.away {
		w.away = away
		if w.Report != nil {
			w.Report(err)
		}
	}
	if err != nil {
		w.watched = false
		return
	}
	if !w.watched {
		w.watched = true
		w.addTree(w.Root)
	}
	type row struct {
		sig
		missing bool
	}
	known := map[string]row{}
	if rows, err := w.L.S.DB.Query(`SELECT path, size, mtime_ns, missing_since IS NOT NULL FROM watched_files`); err == nil {
		for rows.Next() {
			var p string
			var r row
			if rows.Scan(&p, &r.size, &r.mtime, &r.missing) == nil {
				known[p] = r
			}
		}
		rows.Close()
	}
	seen := map[string]bool{}
	walk(w.Root, func(p string, d fs.DirEntry) {
		if d.IsDir() || !Candidate(p) {
			return
		}
		seen[p] = true
		if fi, err := d.Info(); err != nil || sigOf(fi) != known[p].sig {
			w.touch(p, now)
		}
	})
	back := false
	for p, k := range known {
		// Files from a folder watched before are not this watcher's to
		// report: changing the Kobo folder must not flag them as missing.
		if !within(w.Root, p) {
			continue
		}
		// A file that is there after all has another name on a system that
		// does not tell "a.epub" from "A.epub", or it is in a folder that
		// cannot be read now.
		if _, err := os.Lstat(p); seen[p] || !errors.Is(err, fs.ErrNotExist) {
			delete(w.gone, p)
			if k.missing && seen[p] {
				_, _ = w.L.S.DB.Exec(`UPDATE watched_files SET missing_since = NULL WHERE path = ?`, p)
				back = true
			}
			continue
		}
		if _, ok := w.gone[p]; !ok {
			w.gone[p] = now
		}
	}
	if back {
		w.L.Changed()
	}
}

// within reports whether path p is inside the folder root.
func within(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// touch notes that a file is new or has changed; it is added once it has been
// the same for a while.
func (w *Watcher) touch(p string, now time.Time) {
	fi, err := os.Stat(p)
	if err != nil || !fi.Mode().IsRegular() {
		return
	}
	delete(w.gone, p)
	s := sigOf(fi)
	if w.pending[p].sig == s || w.failing[p].sig == s && w.failing[p].tries > 0 || w.known(p) == s {
		return
	}
	delete(w.failing, p)
	w.pending[p] = waiting{s, now}
}

// known is what is known of a file that was looked at.
func (w *Watcher) known(p string) sig {
	s := never
	_ = w.L.S.DB.QueryRow(`SELECT size, mtime_ns FROM watched_files WHERE path = ?`, p).Scan(&s.size, &s.mtime)
	return s
}

// Settle adds the files that are complete, or due for another try, and has
// the app ask about those that are gone.
func (w *Watcher) Settle(ctx context.Context, now time.Time) {
	var ready []string
	for p, f := range w.pending {
		fi, err := os.Stat(p)
		switch {
		case err != nil:
			delete(w.pending, p)
		case sigOf(fi) != f.sig:
			w.pending[p] = waiting{sigOf(fi), now}
		case now.Sub(f.since) >= w.Stable:
			delete(w.pending, p)
			ready = append(ready, p)
		}
	}
	for p, f := range w.failing {
		if !now.Before(f.next) {
			ready = append(ready, p)
		}
	}
	slices.Sort(ready)
	for _, p := range ready {
		if ctx.Err() != nil {
			return
		}
		w.add(p, now)
	}
	left := false
	for p, since := range w.gone {
		if now.Sub(since) >= w.GoneFor {
			delete(w.gone, p)
			left = w.left(p, since) || left
		}
	}
	if left {
		w.L.Changed()
	}
}

// add adds one file to the library, or notes why that cannot be done.
func (w *Watcher) add(p string, now time.Time) {
	fi, err := os.Stat(p)
	if err != nil {
		delete(w.failing, p)
		return
	}
	file := sigOf(fi)
	f := w.failing[p]
	if f.sig != file || f.tries == 0 {
		f = failure{sig: file, since: now}
	}

	req := library.IngestRequest{Filename: filepath.Base(p), OriginPath: p, CreatedBy: "watch_folder"}
	var res *library.IngestResult
	refusal := pipeline.Unsupported(p)
	if refusal == nil {
		refusal = w.begin(p, file)
	}
	if refusal == nil {
		w.Log.Info("adding a file", "path", p)
		req.Data, refusal = pipeline.ReadFile(p)
	}
	var rejected *model.Reject
	switch {
	case refusal == nil:
		res, err = w.L.Ingest(req)
	case errors.As(refusal, &rejected) || now.Sub(f.since) >= readableWithin:
		res, err = w.L.Refuse(req, refusal)
	default:
		err = refusal
	}
	w.end(p)

	if err == nil {
		w.Log.Info("looked at a file", "path", p, "outcome", res.Outcome, "book", res.BookID, "message", res.Message)
	} else {
		w.Log.Warn("cannot add a file yet", "path", p, "err", err)
	}
	if err == nil && res.Outcome != library.OutcomeFailed {
		delete(w.failing, p)
	} else {
		f.tries++
		f.next = now.Add(min(firstPause<<min(f.tries-1, 10), time.Hour))
		w.failing[p] = f
		file = never
	}
	book := ""
	if res != nil {
		book = res.BookID
	}
	_, _ = w.L.S.DB.Exec(`INSERT INTO watched_files(path, size, mtime_ns, book_id, seen_at, missing_since)
		VALUES (?, ?, ?, NULLIF(?, ''), ?, NULL)
		ON CONFLICT(path) DO UPDATE SET size = excluded.size, mtime_ns = excluded.mtime_ns,
			book_id = COALESCE(excluded.book_id, watched_files.book_id), seen_at = excluded.seen_at, missing_since = NULL`,
		p, file.size, file.mtime, book, model.FormatTime(time.Now()))
	w.L.Changed() // only now is a refused file on the list
}

const addingKey = "adding_from_folder"

// triedKey holds the version of the converter that the files in the folder
// were last tried with.
const triedKey = "folder_tried_with"

// begin writes down that a file is being added. It refuses one on which the
// program has died too often: with it, no start would ever succeed.
func (w *Watcher) begin(p string, file sig) error {
	a := w.adding[p]
	if a.Size != file.size || a.Mtime != file.mtime {
		a = attempt{Size: file.size, Mtime: file.mtime}
	}
	if a.Times >= maxDeaths {
		return errDeadly
	}
	a.Times++
	w.adding[p] = a
	w.saveAdding()
	return nil
}

// end crosses it out.
func (w *Watcher) end(p string) {
	if _, ok := w.adding[p]; ok {
		delete(w.adding, p)
		w.saveAdding()
	}
}

func (w *Watcher) saveAdding() {
	b, _ := json.Marshal(w.adding)
	_ = store.KVSet(w.L.S.DB, addingKey, string(b))
}

// left handles a known file that stays away. When it has no book, or when
// another file in the folder holds its book (it was moved, or was a copy), it
// is forgotten. Otherwise the app asks what to do with the book.
func (w *Watcher) left(p string, since time.Time) (changed bool) {
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`DELETE FROM watched_files WHERE path = ?1 AND (book_id IS NULL OR EXISTS (SELECT 1 FROM watched_files o
			WHERE o.book_id = watched_files.book_id AND o.path != ?1 AND o.missing_since IS NULL))`, []any{p}},
		{`UPDATE watched_files SET missing_since = ? WHERE path = ? AND missing_since IS NULL`, []any{model.FormatTime(since), p}},
	} {
		if res, err := w.L.S.DB.Exec(q.sql, q.args...); err == nil {
			n, _ := res.RowsAffected()
			changed = changed || n > 0
		}
	}
	return changed
}

// Missing is a book whose file left the Kobo folder.
type Missing struct {
	Path   string `json:"path"`
	BookID string `json:"book_id"`
	Title  string `json:"title"`
	Since  string `json:"since"`
}

// MissingFiles lists files that disappeared from the folder and still map
// to a live book.
func MissingFiles(l *library.Library) ([]Missing, error) {
	rows, err := l.S.DB.Query(`SELECT w.path, w.book_id, b.title, w.missing_since FROM watched_files w JOIN books b ON b.book_id = w.book_id
		WHERE w.missing_since IS NOT NULL AND b.status = 'active' ORDER BY w.missing_since`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Missing
	for rows.Next() {
		var m Missing
		if err := rows.Scan(&m.Path, &m.BookID, &m.Title, &m.Since); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// Forget stops tracking missing files (the user chose to keep their books).
func Forget(l *library.Library, paths ...string) error {
	defer l.Changed()
	for _, p := range paths {
		if _, err := l.S.DB.Exec(`DELETE FROM watched_files WHERE path = ? AND missing_since IS NOT NULL`, p); err != nil {
			return err
		}
	}
	return nil
}

// Refused is a file in the Kobo folder that could not be added.
type Refused struct {
	ID       int64  `json:"id"`
	At       string `json:"at"`
	Filename string `json:"filename"`
	Message  string `json:"message"`
}

// dismissed is the reason on the record of a refused file that the user has
// seen.
const dismissed = "dismissed"

// RefusedFiles lists the files in the folder that could not be added and that
// the user has not seen in the list yet, the latest first.
func RefusedFiles(l *library.Library) ([]Refused, error) {
	rows, err := l.S.DB.Query(`SELECT i.id, i.at, i.filename, i.message FROM intake i
		WHERE i.outcome IN (?, ?) AND i.created_by = 'watch_folder' AND i.reason != ?
			AND EXISTS (SELECT 1 FROM watched_files w WHERE w.path = i.origin_path AND w.missing_since IS NULL)
			AND NOT EXISTS (SELECT 1 FROM intake later WHERE later.origin_path = i.origin_path AND later.id > i.id)
		ORDER BY i.id DESC`, library.OutcomeRejected, library.OutcomeFailed, dismissed)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Refused
	for rows.Next() {
		var r Refused
		if err := rows.Scan(&r.ID, &r.At, &r.Filename, &r.Message); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Dismiss takes the files refused so far, up to the one with the given ID,
// off the list. A file comes back to it when it changes and is refused again.
func Dismiss(l *library.Library, upTo int64) error {
	_, err := l.S.DB.Exec(`UPDATE intake SET reason = ? WHERE outcome IN (?, ?) AND created_by = 'watch_folder' AND id <= ?`,
		dismissed, library.OutcomeRejected, library.OutcomeFailed, upTo)
	if err == nil {
		l.Changed()
	}
	return err
}
