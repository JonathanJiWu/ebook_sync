package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// names lists what is in a folder, by name.
func names(t *testing.T, dir string) []string {
	t.Helper()
	list, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	var out []string
	for _, e := range list {
		out = append(out, e.Name())
	}
	return out
}

func count(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = 'test'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

var firstDay = time.Date(2026, 12, 1, 23, 30, 0, 0, time.UTC)

// library makes a library with one more event on each of some days, and a copy
// of each day.
func library(t *testing.T, days int) (dir string, s *Store) {
	t.Helper()
	dir = t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	for i := range days {
		Event(s.DB, "", "", "test", strings.Repeat("x", 3000))
		if made, err := s.Copy(firstDay.AddDate(0, 0, i)); err != nil || !made {
			t.Fatalf("day %d: a copy was made: %v, %v", i, made, err)
		}
	}
	return dir, s
}

// TestDailyCopies: the database is copied once a day, and the newest seven
// copies are kept.
func TestDailyCopies(t *testing.T) {
	dir, s := library(t, 10)
	if made, err := s.Copy(firstDay.AddDate(0, 0, 9).Add(29 * time.Minute)); err != nil || made {
		t.Errorf("a second copy on one day: %v, %v", made, err)
	}
	var want []string
	for day := 4; day <= 10; day++ {
		want = append(want, fmt.Sprintf("library-2026-12-%02d.db", day))
	}
	copies := filepath.Join(dir, "library-copies")
	if got := names(t, copies); !slices.Equal(got, want) {
		t.Fatalf("copies: %q, want %q", got, want)
	}
	for i, name := range want {
		db, err := sql.Open("sqlite", FileURI(filepath.Join(copies, name))+"?mode=ro&immutable=1")
		if err != nil {
			t.Fatal(err)
		}
		if got := count(t, db); got != 4+i {
			t.Errorf("%s has %d events, want %d", name, got, 4+i)
		}
		db.Close()
	}
}

// TestCopyFails: a copy that cannot be written leaves the older ones alone,
// and nothing half-written.
func TestCopyFails(t *testing.T) {
	dir, s := library(t, 0)
	if err := os.WriteFile(filepath.Join(dir, "library-copies"), nil, 0o600); err != nil { // in the way
		t.Fatal(err)
	}
	if made, err := s.Copy(firstDay); err == nil || made {
		t.Errorf("a copy where none can be: %v, %v", made, err)
	}

	dir, s = library(t, 2)
	copies := filepath.Join(dir, "library-copies")
	if err := os.MkdirAll(filepath.Join(copies, "library-2026-12-03.db", "x"), 0o700); err != nil { // in the way
		t.Fatal(err)
	}
	if made, err := s.Copy(firstDay.AddDate(0, 0, 2)); err == nil || made {
		t.Errorf("a copy over a folder: %v, %v", made, err)
	}
	if got := names(t, copies); !slices.Equal(got, []string{"library-2026-12-01.db", "library-2026-12-02.db", "library-2026-12-03.db"}) {
		t.Errorf("left after a failure: %q", got)
	}
}

// damage makes a file unusable, as a failing disk may.
func damage(t *testing.T, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	clear(b[4096:20480])
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestRecover: the newest whole copy takes the place of a damaged or missing
// database, which is kept.
func TestRecover(t *testing.T) {
	for name, harm := range map[string]func(t *testing.T, db string){
		"damaged": damage,
		"missing": func(t *testing.T, db string) {
			if err := os.Remove(db); err != nil {
				t.Fatal(err)
			}
		},
		"empty": func(t *testing.T, db string) {
			if err := os.Truncate(db, 0); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir, s := library(t, 3)
			id := s.LibraryID()
			Event(s.DB, "", "", "test", "after the last copy")
			s.Close()
			db := filepath.Join(dir, "library.db")
			harm(t, db)
			before, _ := os.ReadFile(db)
			// What a program that stopped short leaves next to the database
			// must not be used with the copy.
			for _, end := range []string{"-wal", "-shm"} {
				if err := os.WriteFile(db+end, []byte("old "+end), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			damage(t, filepath.Join(dir, "library-copies", "library-2026-12-03.db"))

			_, err := Open(dir)
			var broken *Broken
			if !errors.As(err, &broken) || !broken.Copies {
				t.Fatalf("opening it: %v", err)
			}
			if !strings.Contains(err.Error(), db) || !strings.Contains(err.Error(), "ebsync recover") {
				t.Errorf("the message does not say what to do: %v", err)
			}

			got, err := Recover(dir, firstDay.AddDate(0, 0, 3))
			if err != nil {
				t.Fatal(err)
			}
			if got.Copy != "library-2026-12-02.db" || got.Day.Format(time.DateOnly) != "2026-12-02" {
				t.Errorf("took %q of %v, not the newest whole copy", got.Copy, got.Day)
			}
			s, err = Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if n := count(t, s.DB); n != 2 || s.LibraryID() != id {
				t.Errorf("%d events, library %q; want 2, %q", n, s.LibraryID(), id)
			}
			var told string
			if err := s.DB.QueryRow(`SELECT detail FROM events WHERE kind = 'recovered'`).Scan(&told); err != nil || told != "2026-12-02" {
				t.Errorf("the list of events does not tell: %q, %v", told, err)
			}
			if len(names(t, filepath.Join(dir, "library-copies"))) != 3 {
				t.Error("a copy is gone")
			}
			kept, err := os.ReadFile(filepath.Join(got.Kept, "library.db"))
			if name == "missing" {
				if err == nil {
					t.Error("kept a database that was not there")
				}
			} else if err != nil || string(kept) != string(before) {
				t.Errorf("the damaged database was not kept: %v", err)
			}
			// SQLite itself clears the file of a database that it opens.
			if wal, _ := os.ReadFile(filepath.Join(got.Kept, "library.db-wal")); string(wal) != "old -wal" && name != "damaged" {
				t.Errorf("the -wal file was not kept: %q", wal)
			}
		})
	}
}

// TestCopiesWrongClock: when the computer's clock was ahead for some days, the
// copies of those days neither stop the later ones nor count as newer.
func TestCopiesWrongClock(t *testing.T) {
	dir, s := library(t, 3)
	for i := range 7 {
		if made, err := s.Copy(firstDay.AddDate(1, 0, i)); err != nil || !made {
			t.Fatal(made, err)
		}
	}
	for i := 3; i < 6; i++ {
		Event(s.DB, "", "", "test", "with the clock right again")
		if made, err := s.Copy(firstDay.AddDate(0, 0, i)); err != nil || !made {
			t.Fatal(made, err)
		}
	}
	want := []string{"library-2026-12-04.db", "library-2026-12-05.db", "library-2026-12-06.db",
		"library-2027-12-04.db", "library-2027-12-05.db", "library-2027-12-06.db", "library-2027-12-07.db"}
	if got := names(t, filepath.Join(dir, "library-copies")); !slices.Equal(got, want) {
		t.Fatalf("copies: %q, want %q", got, want)
	}
	s.Close()
	for i, name := range []string{"library-2026-12-06.db", "library-2026-12-05.db", "library-2026-12-04.db", "library-2027-12-07.db"} {
		damage(t, filepath.Join(dir, "library.db"))
		got, err := Recover(dir, firstDay.AddDate(0, 0, 6).Add(time.Duration(i)*time.Second))
		if err != nil || got.Copy != name {
			t.Fatalf("took %+v, %v; want %s", got, err, name)
		}
		damage(t, filepath.Join(dir, "library-copies", name))
	}
}

// TestRecoverRefuses: a library that needs no copy, or has none that can be
// used, is left as it is.
func TestRecoverRefuses(t *testing.T) {
	tree := func(dir string) string {
		out := ""
		_ = filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
			if err == nil && !fi.IsDir() && fi.Name() != "library.lock" {
				b, _ := os.ReadFile(p)
				out += p + " " + SHA256Hex(b) + "\n"
			}
			return nil
		})
		return out
	}
	for name, c := range map[string]struct {
		days int
		harm func(t *testing.T, dir string)
		want string
	}{
		"whole": {2, func(*testing.T, string) {}, "nothing was changed"},
		"newer version": {2, func(t *testing.T, dir string) {
			s, err := Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if _, err := s.DB.Exec(`UPDATE meta SET value = '2' WHERE key = 'schema_version'`); err != nil {
				t.Fatal(err)
			}
		}, "newer version"},
		"no copies": {0, func(t *testing.T, dir string) { damage(t, filepath.Join(dir, "library.db")) }, "no daily copy"},
		"no whole copy": {1, func(t *testing.T, dir string) {
			damage(t, filepath.Join(dir, "library.db"))
			damage(t, filepath.Join(dir, "library-copies", "library-2026-12-01.db"))
		}, "library-2026-12-01.db"},
		"nothing": {0, func(t *testing.T, dir string) {
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
		}, "no library"},
	} {
		t.Run(name, func(t *testing.T) {
			dir, s := library(t, c.days)
			s.Close()
			c.harm(t, dir)
			before := tree(dir)
			got, err := Recover(dir, firstDay)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("recovered %+v, %v; want %q", got, err, c.want)
			}
			if after := tree(dir); after != before {
				t.Errorf("files changed:\n%s\n%s", before, after)
			}
		})
	}
}
