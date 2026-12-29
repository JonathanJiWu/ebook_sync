// Package store owns the hub's SQLite database and content-addressed blob store.
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"modernc.org/sqlite" // pure-Go SQLite driver
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/JonathanJiWu/ebook_sync/internal/model"
)

//go:embed schema.sql
var schemaSQL string

// schemaVersion is the version of the database's layout. A program that knows
// only an older one leaves the database alone.
const schemaVersion = 1

// Store is the hub's persistent state: one SQLite database plus blobs.
type Store struct {
	DB *sql.DB
	// Notes is the same database, for what nobody misses if it is lost: when
	// a Kobo last called, the lines of the Activity list. Writing it does not
	// wait for the disk, and not for long while something else is written.
	Notes *sql.DB
	Blobs *Blobs
	Dir   string
}

// Open opens (creating if needed) the store in dir.
func Open(dir string) (*Store, error) {
	path := filepath.Join(dir, "library.db")
	copied := len(copies(dir, time.Now())) > 0
	if fi, err := os.Stat(path); copied && (errors.Is(err, fs.ErrNotExist) || err == nil && fi.Size() == 0) {
		return nil, &Broken{path, "is missing", copied} // rather than start an empty library
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	blobs, err := OpenBlobs(filepath.Join(dir, "blobs"))
	if err != nil {
		return nil, err
	}
	// FULL, not NORMAL: a book that a power cut takes out of the library again
	// may be on a Kobo already, and would be there twice once it is added again.
	db, err := connect(path, "FULL", 4, patience)
	if err != nil {
		return nil, err
	}
	notes, err := connect(path, "NORMAL", 1, 2*time.Second)
	if err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{DB: db, Notes: notes, Blobs: blobs, Dir: dir}
	// Nothing is written before the check. SQLite does not wait while another
	// program makes the same new library.
	_, err = check(db)
	for end := time.Now().Add(5 * time.Second); Busy(err) && time.Now().Before(end); {
		time.Sleep(20 * time.Millisecond)
		_, err = check(db)
	}
	if err == nil {
		err = s.create()
	}
	if err != nil {
		s.Close()
		if d := damageOf(err); d != "" {
			return nil, &Broken{path, d.Error(), copied}
		}
		if Full(err) {
			return nil, fmt.Errorf("the disk with the library, %s, is full. Make some room on it, then start ebook_sync again (%w)", dir, err)
		}
		return nil, fmt.Errorf("the library's database, %s, %w", path, err)
	}
	return s, nil
}

// connect prepares connections to a library's database, at most so many.
// Each waits for its turn to write for the given time.
func connect(path, synchronous string, most int, wait time.Duration) (*sql.DB, error) {
	q := url.Values{}
	for _, p := range []string{"journal_mode(WAL)", "foreign_keys(1)", fmt.Sprintf("busy_timeout(%d)", wait.Milliseconds()), "synchronous(" + synchronous + ")"} {
		q.Add("_pragma", p)
	}
	q.Set("_txlock", "immediate")
	db, err := sql.Open("sqlite", FileURI(path)+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(most)
	return db, nil
}

// patience is how long a change waits for its turn. One of them can write at a
// time, of all programs that have the library open, and SQLite keeps no queue.
const patience = time.Minute

// FileURI names a file for SQLite, to which "%", "?" and "#" in a name mean
// something.
func FileURI(path string) string {
	return "file:" + strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(filepath.ToSlash(path))
}

// Close closes the database.
func (s *Store) Close() error { return errors.Join(s.Notes.Close(), s.DB.Close()) }

// errDamaged is what is wrong with a database that is not whole.
type errDamaged string

func (e errDamaged) Error() string {
	return "is damaged (" + strings.Join(strings.Fields(string(e)), " ") + ")"
}

// damageOf returns the damage that an error is about, if it is.
func damageOf(err error) errDamaged {
	var d errDamaged
	var se *sqlite.Error
	if !errors.As(err, &d) && errors.As(err, &se) && (se.Code()&0xff == sqlite3.SQLITE_CORRUPT || se.Code()&0xff == sqlite3.SQLITE_NOTADB) {
		d = errDamaged(se.Error())
	}
	return d
}

// check makes sure that a database is whole and that this program knows its
// layout. It reports whether there is a library in it: a new one is empty.
func check(db *sql.DB) (found bool, err error) {
	var state string
	if err := db.QueryRow(`PRAGMA integrity_check(1)`).Scan(&state); err != nil {
		if d := damageOf(err); d != "" {
			return false, d
		}
		return false, fmt.Errorf("cannot be opened: %w", err)
	}
	if state != "ok" {
		return false, errDamaged(state)
	}
	var tables, version int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'meta'`).Scan(&tables); err != nil {
		return false, fmt.Errorf("cannot be read: %w", err)
	}
	if tables == 0 {
		return false, nil
	}
	err = db.QueryRow(`SELECT value FROM meta WHERE key = 'schema_version'`).Scan(&version)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return true, fmt.Errorf("cannot be read: %w", err)
	}
	if version > schemaVersion {
		return true, errors.New("was last used by a newer version of ebook_sync. Install the newest version: this one could damage it")
	}
	return true, nil
}

// create makes the tables that are not there yet.
func (s *Store) create() error {
	return s.Tx(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec(schemaSQL); err != nil {
			return fmt.Errorf("cannot be set up: %w", err)
		}
		for key, value := range map[string]any{"schema_version": schemaVersion, "library_id": NewUUID()} {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO meta(key, value) VALUES (?, ?)`, key, value); err != nil {
				return fmt.Errorf("cannot be set up: %w", err)
			}
		}
		return nil
	})
}

// LibraryID returns the library's stable UUID.
func (s *Store) LibraryID() string {
	var v string
	_ = s.DB.QueryRow(`SELECT value FROM meta WHERE key = 'library_id'`).Scan(&v)
	return v
}

// Tx runs fn inside a write transaction.
func (s *Store) Tx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// Queryer is implemented by *sql.DB and *sql.Tx.
type Queryer interface {
	Exec(query string, args ...any) (sql.Result, error)
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

// KVGet reads a value from the kv table ("" if absent).
func KVGet(q Queryer, key string) string {
	var v string
	if err := q.QueryRow(`SELECT value FROM kv WHERE key = ?`, key).Scan(&v); err != nil {
		return ""
	}
	return v
}

// KVSet writes a value to the kv table.
func KVSet(q Queryer, key, value string) error {
	_, err := q.Exec(`INSERT INTO kv(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// Event appends to the audit log.
func Event(q Queryer, deviceID, bookID, kind, detail string) {
	_, _ = q.Exec(`INSERT INTO events(at, device_id, book_id, kind, detail) VALUES (?, NULLIF(?, ''), NULLIF(?, ''), ?, ?)`,
		model.FormatTime(time.Now()), deviceID, bookID, kind, detail)
}

// NewUUID returns a random lower-case UUIDv4.
func NewUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return UUID(4, b)
}

// UUID writes 16 bytes as a UUID of the given version.
func UUID(version byte, b [16]byte) string {
	b[6] = b[6]&0x0f | version<<4
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// ErrNotFound is returned when a row does not exist.
var ErrNotFound = errors.New("not found")
