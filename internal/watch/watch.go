// Package watch imports books copied into the Kobo folder (plan section
// 2.3). A file counts once its size and modification time have been stable
// for two seconds and it has no partial-download suffix. Deleting a file
// never removes a book by itself: it is reported so the user can decide.
package watch

import (
	"context"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

// Candidate reports whether a file name looks like a finished book.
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
	return extensions[filepath.Ext(lower)]
}

type sig struct {
	size  int64
	mtime int64
	since time.Time
}

// Watcher watches one folder tree.
type Watcher struct {
	L      *library.Library
	Root   string
	Stable time.Duration
	Rescan time.Duration
	Log    *slog.Logger

	mu      sync.Mutex
	pending map[string]sig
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
	return &Watcher{L: l, Root: root, Stable: 2 * time.Second, Rescan: time.Minute, Log: log, pending: map[string]sig{}}
}

// Run watches until ctx is done.
func (w *Watcher) Run(ctx context.Context) error {
	if err := os.MkdirAll(w.Root, 0o755); err != nil {
		return err
	}
	fw, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer fw.Close()
	w.addTree(fw, w.Root)
	w.Scan()
	settle := time.NewTicker(500 * time.Millisecond)
	defer settle.Stop()
	rescan := time.NewTicker(w.Rescan)
	defer rescan.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case ev, ok := <-fw.Events:
			if !ok {
				return nil
			}
			if ev.Has(fsnotify.Create) {
				if fi, err := os.Stat(ev.Name); err == nil && fi.IsDir() {
					w.addTree(fw, ev.Name)
					w.Scan()
					continue
				}
			}
			if ev.Has(fsnotify.Remove) || ev.Has(fsnotify.Rename) {
				w.Scan()
				continue
			}
			if Candidate(ev.Name) {
				w.touch(ev.Name)
			}
		case err, ok := <-fw.Errors:
			if !ok {
				return nil
			}
			w.Log.Warn("watch error", "err", err)
		case <-settle.C:
			w.Settle(time.Now())
		case <-rescan.C:
			w.Scan()
		}
	}
}

func (w *Watcher) addTree(fw *fsnotify.Watcher, dir string) {
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != dir && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			if err := fw.Add(p); err != nil {
				w.Log.Warn("cannot watch folder", "path", p, "err", err)
			}
		}
		return nil
	})
}

// touch records that a file changed; it is imported once stable.
func (w *Watcher) touch(p string) {
	fi, err := os.Stat(p)
	if err != nil || !fi.Mode().IsRegular() {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	cur := sig{size: fi.Size(), mtime: fi.ModTime().UnixNano(), since: time.Now()}
	if old, ok := w.pending[p]; ok && old.size == cur.size && old.mtime == cur.mtime {
		return
	}
	w.pending[p] = cur
}

// Scan walks the folder: new or changed files become pending, and tracked
// files that disappeared are marked missing.
func (w *Watcher) Scan() {
	known := map[string][2]int64{}
	rows, err := w.L.S.DB.Query(`SELECT path, size, mtime_ns FROM watched_files`)
	if err == nil {
		for rows.Next() {
			var p string
			var s, m int64
			if rows.Scan(&p, &s, &m) == nil {
				known[p] = [2]int64{s, m}
			}
		}
		rows.Close()
	}
	seen := map[string]bool{}
	_ = filepath.WalkDir(w.Root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != w.Root && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !Candidate(p) {
			return nil
		}
		abs, _ := filepath.Abs(p)
		seen[abs] = true
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		if k, ok := known[abs]; ok && k[0] == fi.Size() && k[1] == fi.ModTime().UnixNano() {
			return nil
		}
		w.touch(abs)
		return nil
	})
	now := model.FormatTime(time.Now())
	for p := range known {
		// Files from a folder watched before are not this watcher's to
		// report: changing the Kobo folder must not flag them as missing.
		if !within(w.Root, p) {
			continue
		}
		if !seen[p] {
			if _, err := os.Lstat(p); err == nil {
				continue // still there (an evicted cloud file counts as present)
			}
			res, err := w.L.S.DB.Exec(`UPDATE watched_files SET missing_since = ? WHERE path = ? AND missing_since IS NULL`, now, p)
			if err == nil {
				if n, _ := res.RowsAffected(); n > 0 {
					w.L.Changed()
				}
			}
		}
	}
}

// within reports whether path p is inside the folder root.
func within(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// Settle imports pending files whose size and time have not changed for
// the stability window.
func (w *Watcher) Settle(now time.Time) {
	w.mu.Lock()
	var ready []string
	for p, s := range w.pending {
		fi, err := os.Stat(p)
		if err != nil {
			delete(w.pending, p)
			continue
		}
		if fi.Size() != s.size || fi.ModTime().UnixNano() != s.mtime {
			w.pending[p] = sig{size: fi.Size(), mtime: fi.ModTime().UnixNano(), since: now}
			continue
		}
		if now.Sub(s.since) >= w.Stable {
			ready = append(ready, p)
			delete(w.pending, p)
		}
	}
	w.mu.Unlock()
	for _, p := range ready {
		w.Import(p)
	}
}

// Import ingests one file from the folder.
func (w *Watcher) Import(p string) {
	fi, err := os.Stat(p)
	if err != nil {
		return
	}
	var res *library.IngestResult
	if fi.Size() > pipeline.MaxSourceBytes {
		w.Log.Warn("file too large", "path", p)
	} else if data, err := os.ReadFile(p); err == nil {
		res, err = w.L.Ingest(library.IngestRequest{Data: data, Filename: filepath.Base(p), OriginPath: p, CreatedBy: "watch_folder"})
		if err != nil {
			w.Log.Error("import failed", "path", p, "err", err)
			return
		}
		w.Log.Info("imported", "path", p, "outcome", res.Outcome, "book", res.BookID)
		src := store.SHA256Hex(data)
		_, _ = w.L.S.DB.Exec(`INSERT INTO watched_files(path, size, mtime_ns, source_sha256, book_id, seen_at, missing_since)
			VALUES (?, ?, ?, ?, NULLIF(?, ''), ?, NULL)
			ON CONFLICT(path) DO UPDATE SET size = excluded.size, mtime_ns = excluded.mtime_ns, source_sha256 = excluded.source_sha256,
				book_id = COALESCE(excluded.book_id, watched_files.book_id), seen_at = excluded.seen_at, missing_since = NULL`,
			p, fi.Size(), fi.ModTime().UnixNano(), src, res.BookID, model.FormatTime(time.Now()))
	}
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

// Forget stops tracking a missing file (the user chose to keep the book).
func Forget(l *library.Library, path string) error {
	_, err := l.S.DB.Exec(`DELETE FROM watched_files WHERE path = ? AND missing_since IS NOT NULL`, path)
	if err == nil {
		l.Changed()
	}
	return err
}
