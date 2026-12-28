// Package library owns books and their revisions: identity resolution,
// atomic publishing, metadata edits, rollback, deletion, and the desired
// state (manifest) of each device.
package library

import (
	"context"
	"crypto/sha1"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/model"
	"github.com/JonathanJiWu/ebook_sync/internal/pipeline"
	"github.com/JonathanJiWu/ebook_sync/internal/store"
)

// Tunables from the plan.
const (
	TrashDays          = 30
	ReadingHoldDays    = 21 // "Reading" means a Reading state received within this many days (plan 5.4)
	UpdateSimilarity   = 0.3
	FuzzyTitleMatch    = 0.9
	MinFingerprintText = 200 // characters needed before text identity is trusted
)

// Errors returned to callers.
var (
	ErrNotFound     = errors.New("not found")
	ErrNeedsConfirm = errors.New("needs confirmation")
	ErrExpired      = errors.New("the restore window has passed")
)

// Library is the book store.
type Library struct {
	S    *store.Store
	Opt  pipeline.Options
	Now  func() time.Time
	mu   sync.Mutex // serializes ingest, publish, edits and repairs
	subs []chan struct{}
	smu  sync.Mutex

	unrepaired map[string]failure   // damaged files, by their sums; guarded by mu
	titles     map[string]bookTitle // see activeTitles; guarded by mu
}

// New returns a library on a store.
func New(s *store.Store) *Library {
	return &Library{S: s, Now: time.Now}
}

func (l *Library) now() time.Time { return l.Now().UTC().Truncate(time.Second) }

// Subscribe returns a channel that receives a value after every change.
func (l *Library) Subscribe() chan struct{} {
	ch := make(chan struct{}, 1)
	l.smu.Lock()
	l.subs = append(l.subs, ch)
	l.smu.Unlock()
	return ch
}

// Unsubscribe removes a channel returned by Subscribe.
func (l *Library) Unsubscribe(ch chan struct{}) {
	l.smu.Lock()
	defer l.smu.Unlock()
	for i, c := range l.subs {
		if c == ch {
			l.subs = append(l.subs[:i], l.subs[i+1:]...)
			return
		}
	}
}

// Changed notifies subscribers.
func (l *Library) Changed() {
	l.smu.Lock()
	defer l.smu.Unlock()
	for _, c := range l.subs {
		select {
		case c <- struct{}{}:
		default:
		}
	}
}

// namespace for the hub's name-based UUIDs.
var namespace = [16]byte{0x3c, 0x8e, 0x7f, 0x0a, 0x2b, 0x54, 0x4d, 0x1e, 0x9a, 0x6f, 0x0e, 0x5b, 0x7c, 0x2d, 0x9a, 0x41}

// UUID5 returns a name-based (SHA-1) UUID in the hub's namespace.
func UUID5(name string) string {
	h := sha1.New()
	h.Write(namespace[:])
	h.Write([]byte(name))
	s := h.Sum(nil)[:16]
	s[6] = (s[6] & 0x0f) | 0x50
	s[8] = (s[8] & 0x3f) | 0x80
	x := hex.EncodeToString(s)
	return x[0:8] + "-" + x[8:12] + "-" + x[12:16] + "-" + x[16:20] + "-" + x[20:32]
}

// CoverImageID is the Kobo CoverImageId of a book's cover. It is UUID-shaped,
// like store image IDs, and changes whenever the cover bytes change.
func CoverImageID(bookID, coverSHA string) string { return UUID5("cover:" + bookID + ":" + coverSHA) }

// SeriesID groups books of a series on the device.
func SeriesID(name string) string {
	return UUID5("series:" + strings.ToLower(strings.Join(strings.Fields(name), " ")))
}

// Row is a book as the library's tables have it. Reading the record of its
// current version as well takes many times longer: with thousands of books,
// what needs no more than this must not wait for the records.
type Row struct {
	BookID       string
	Status       string
	CurrentRev   int
	ContentRev   int // of the current version, like MetadataRev
	MetadataRev  int
	CreatedAt    string
	UpdatedAt    string
	OriginPath   string
	MergedInto   string
	RendererPref string
	PushPolicy   string
	UserHold     string
	MetadataPush bool
	ForceRev     int
	TrashedAt    string
	Restorable   string
}

// Book is a book with the record of its current version.
type Book struct {
	Row
	Rec *model.RevisionRecord
}

const (
	rowCols = `b.book_id, b.status, b.current_rev, r.content_rev, r.metadata_rev, b.created_at, b.updated_at, COALESCE(b.origin_path,''),
	COALESCE(b.merged_into,''), b.renderer_pref, COALESCE(b.push_policy,''), COALESCE(b.user_hold,''), b.metadata_push, COALESCE(b.force_rev,0),
	COALESCE(b.trashed_at,''), COALESCE(b.restorable_until,'')`
	fromBooks = ` FROM books b JOIN revisions r ON r.book_id = b.book_id AND r.rev = b.current_rev`
)

// scan reads rowCols, and what follows them.
func (r *Row) scan(sc interface{ Scan(...any) error }, more ...any) error {
	return sc.Scan(append([]any{&r.BookID, &r.Status, &r.CurrentRev, &r.ContentRev, &r.MetadataRev, &r.CreatedAt, &r.UpdatedAt, &r.OriginPath,
		&r.MergedInto, &r.RendererPref, &r.PushPolicy, &r.UserHold, &r.MetadataPush, &r.ForceRev, &r.TrashedAt, &r.Restorable}, more...)...)
}

func scanBook(sc interface{ Scan(...any) error }) (*Book, error) {
	var b Book
	var rec string
	if err := b.scan(sc, &rec); err != nil {
		return nil, err
	}
	b.Rec = &model.RevisionRecord{}
	if err := json.Unmarshal([]byte(rec), b.Rec); err != nil {
		return nil, fmt.Errorf("revision record of %s: %w", b.BookID, err)
	}
	return &b, nil
}

// Book loads one book with its current revision.
func (l *Library) Book(q store.Queryer, bookID string) (*Book, error) {
	if q == nil {
		q = l.S.DB
	}
	row := q.QueryRow(`SELECT `+rowCols+`, r.record_json`+fromBooks+` WHERE b.book_id = ?`, bookID)
	b, err := scanBook(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return b, err
}

const newestFirst = ` ORDER BY b.updated_at DESC, b.book_id`

// Rows lists all books, most recent first, without their records.
func (l *Library) Rows(q store.Queryer) ([]*Row, error) {
	if q == nil {
		q = l.S.DB
	}
	rows, err := q.Query(`SELECT ` + rowCols + fromBooks + newestFirst)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Row
	for rows.Next() {
		var r Row
		if err := r.scan(rows); err != nil {
			return nil, err
		}
		out = append(out, &r)
	}
	return out, rows.Err()
}

// Read reads the record of the version that a row names, which stays as it is
// when the book changes meanwhile.
func (l *Library) Read(q store.Queryer, r *Row) (*Book, error) {
	rec, err := l.Revision(q, r.BookID, r.CurrentRev)
	if err != nil {
		return nil, fmt.Errorf("revision record of %s: %w", r.BookID, err)
	}
	return &Book{Row: *r, Rec: rec}, nil
}

// Books lists books with the given status ("" for all), most recent first.
func (l *Library) Books(q store.Queryer, status string) ([]*Book, error) {
	return l.booksWhere(q, `(? = '' OR b.status = ?)`, status, status)
}

// booksWhere lists the books that a condition is true of, most recent first.
func (l *Library) booksWhere(q store.Queryer, condition string, args ...any) ([]*Book, error) {
	if q == nil {
		q = l.S.DB
	}
	rows, err := q.Query(`SELECT `+rowCols+`, r.record_json`+fromBooks+` WHERE `+condition+newestFirst, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Book
	for rows.Next() {
		b, err := scanBook(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// Revision loads one revision record.
func (l *Library) Revision(q store.Queryer, bookID string, rev int) (*model.RevisionRecord, error) {
	if q == nil {
		q = l.S.DB
	}
	var js string
	err := q.QueryRow(`SELECT record_json FROM revisions WHERE book_id = ? AND rev = ?`, bookID, rev).Scan(&js)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var r model.RevisionRecord
	return &r, json.Unmarshal([]byte(js), &r)
}

// Revisions lists a book's revisions, newest first.
func (l *Library) Revisions(bookID string) ([]*model.RevisionRecord, error) {
	rows, err := l.S.DB.Query(`SELECT record_json FROM revisions WHERE book_id = ? ORDER BY rev DESC`, bookID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.RevisionRecord
	for rows.Next() {
		var js string
		if err := rows.Scan(&js); err != nil {
			return nil, err
		}
		var r model.RevisionRecord
		if err := json.Unmarshal([]byte(js), &r); err != nil {
			return nil, err
		}
		out = append(out, &r)
	}
	return out, rows.Err()
}

// RevisionByContent returns the newest revision of a book with a content_rev.
func (l *Library) RevisionByContent(q store.Queryer, bookID string, contentRev int) (*model.RevisionRecord, error) {
	if q == nil {
		q = l.S.DB
	}
	var rev int
	err := q.QueryRow(`SELECT rev FROM revisions WHERE book_id = ? AND content_rev = ? ORDER BY rev DESC LIMIT 1`, bookID, contentRev).Scan(&rev)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return l.Revision(q, bookID, rev)
}

// BookIDForCover maps a CoverImageId to its book and cover blob.
func (l *Library) BookIDForCover(imageID string) (bookID, coverSHA string, err error) {
	err = l.S.DB.QueryRow(`SELECT book_id, cover_sha256 FROM revisions WHERE cover_image_id = ? LIMIT 1`, imageID).Scan(&bookID, &coverSHA)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", ErrNotFound
	}
	return
}

// IsHubBook reports whether an ID belongs to the hub (any status).
func (l *Library) IsHubBook(id string) bool {
	if !model.IsBookID(id) {
		return false
	}
	var n int
	_ = l.S.DB.QueryRow(`SELECT COUNT(*) FROM books WHERE book_id = ?`, id).Scan(&n)
	return n > 0
}

// OriginHint shortens a path under the home directory to "~/...".
func OriginHint(p string) *string {
	if p == "" {
		return nil
	}
	if home, err := os.UserHomeDir(); err == nil {
		if rel, err := filepath.Rel(home, p); err == nil && !strings.HasPrefix(rel, "..") {
			p = "~/" + filepath.ToSlash(rel)
		}
	}
	if len(p) > 4096 {
		p = p[len(p)-4096:]
	}
	return &p
}

// Event records an audit event.
func (l *Library) Event(deviceID, bookID, kind, format string, args ...any) {
	store.Event(l.S.DB, deviceID, bookID, kind, fmt.Sprintf(format, args...))
}

// EventRow is one audit log entry.
type EventRow struct {
	ID       int64  `json:"id"`
	At       string `json:"at"`
	DeviceID string `json:"device_id,omitempty"`
	BookID   string `json:"book_id,omitempty"`
	Kind     string `json:"kind"`
	Detail   string `json:"detail"`
}

// Events returns recent events, optionally for one book.
func (l *Library) Events(bookID string, limit int) ([]EventRow, error) {
	rows, err := l.S.DB.Query(`SELECT id, at, COALESCE(device_id,''), COALESCE(book_id,''), kind, detail FROM events
		WHERE (? = '' OR book_id = ?) ORDER BY id DESC LIMIT ?`, bookID, bookID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EventRow
	for rows.Next() {
		var e EventRow
		if err := rows.Scan(&e.ID, &e.At, &e.DeviceID, &e.BookID, &e.Kind, &e.Detail); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (l *Library) tx(fn func(*sql.Tx) error) error {
	return l.S.Tx(context.Background(), fn)
}
