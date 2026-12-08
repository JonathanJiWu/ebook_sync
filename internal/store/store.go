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
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/model"
	_ "modernc.org/sqlite" // pure-Go SQLite driver
)

//go:embed schema.sql
var schemaSQL string

const schemaVersion = "1"

// Store is the hub's persistent state: one SQLite database plus blobs.
type Store struct {
	DB    *sql.DB
	Blobs *Blobs
	Dir   string
}

// Open opens (creating if needed) the store in dir.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	blobs, err := OpenBlobs(filepath.Join(dir, "blobs"))
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	for _, p := range []string{"journal_mode(WAL)", "foreign_keys(1)", "busy_timeout(10000)", "synchronous(NORMAL)"} {
		q.Add("_pragma", p)
	}
	q.Set("_txlock", "immediate")
	dsn := "file:" + filepath.ToSlash(filepath.Join(dir, "library.db")) + "?" + q.Encode()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	s := &Store{DB: db, Blobs: blobs, Dir: dir}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.DB.Close() }

func (s *Store) migrate() error {
	if _, err := s.DB.Exec(schemaSQL); err != nil {
		return fmt.Errorf("create schema: %w", err)
	}
	var ok string
	if err := s.DB.QueryRow(`PRAGMA integrity_check`).Scan(&ok); err != nil {
		return fmt.Errorf("integrity check: %w", err)
	}
	if ok != "ok" {
		return fmt.Errorf("database integrity check failed: %s", ok)
	}
	if _, err := s.DB.Exec(`INSERT OR IGNORE INTO meta(key, value) VALUES ('schema_version', ?)`, schemaVersion); err != nil {
		return err
	}
	if _, err := s.DB.Exec(`INSERT OR IGNORE INTO meta(key, value) VALUES ('library_id', ?)`, NewUUID()); err != nil {
		return err
	}
	return nil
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
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// ErrNotFound is returned when a row does not exist.
var ErrNotFound = errors.New("not found")

// NullString converts "" to NULL.
func NullString(s string) sql.NullString { return sql.NullString{String: s, Valid: s != ""} }
