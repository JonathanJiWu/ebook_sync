package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestOddFolders: the library is kept in the folder it is given, whatever
// signs that folder's name has.
func TestOddFolders(t *testing.T) {
	names := []string{"plain", "with space", "J#Smith", "100%", "a%41b", "Bücher", "書籍", "it's & co; x=1"}
	if runtime.GOOS != "windows" {
		names = append(names, "what?", "a?mode=memory", `back\slash`)
	}
	for _, name := range names {
		parent := t.TempDir()
		dir := filepath.Join(parent, name)
		s, err := Open(dir)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		id := s.LibraryID()
		s.Close()
		if fi, err := os.Stat(filepath.Join(dir, "library.db")); err != nil || fi.Size() == 0 {
			t.Errorf("%s: no library in the folder: %v", name, err)
		}
		if left, _ := os.ReadDir(parent); len(left) != 1 {
			t.Errorf("%s: files outside the folder: %v", name, left)
		}
		if s, err = Open(dir); err != nil {
			t.Errorf("%s, again: %v", name, err)
			continue
		}
		if got := s.LibraryID(); got != id || id == "" {
			t.Errorf("%s: another library the second time: %q, %q", name, id, got)
		}
		s.Close()
	}
}

// TestNewerLibrary: a library that a newer version has changed is left alone.
func TestNewerLibrary(t *testing.T) {
	dir := t.TempDir()
	set := func(version string) {
		t.Helper()
		s, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if _, err := s.DB.Exec(`DROP TABLE kv`); err != nil { // as a newer version might
			t.Fatal(err)
		}
		if _, err := s.DB.Exec(`UPDATE meta SET value = ? WHERE key = 'schema_version'`, version); err != nil {
			t.Fatal(err)
		}
	}
	set("1")
	set("1") // the same version puts back what is missing, and opens
	set("2")
	before, err := os.ReadFile(filepath.Join(dir, "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err == nil {
		s.Close()
		t.Fatal("opened a library of a newer version")
	}
	for _, part := range []string{"newer version of ebook_sync", dir} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("the message lacks %q: %v", part, err)
		}
	}
	if after, _ := os.ReadFile(filepath.Join(dir, "library.db")); string(after) != string(before) {
		t.Error("the library of a newer version was changed")
	}
}

// TestDamagedLibrary: a damaged library is not used, and the message says
// which file it is.
func TestDamagedLibrary(t *testing.T) {
	for name, damage := range map[string]func(b []byte) []byte{
		"not a database": func([]byte) []byte { return []byte(strings.Repeat("not a database ", 500)) },
		"holes": func(b []byte) []byte {
			clear(b[8192:20480])
			return b
		},
		"cut short": func(b []byte) []byte { return b[:len(b)/2] },
	} {
		dir := t.TempDir()
		s, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		for range 200 {
			Event(s.DB, "", NewUUID(), "test", strings.Repeat("x", 200))
		}
		s.Close()
		p := filepath.Join(dir, "library.db")
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		b = damage(b)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		s, err = Open(dir)
		if err == nil {
			s.Close()
			t.Errorf("%s: opened a damaged library", name)
			continue
		}
		if !strings.Contains(err.Error(), p) || !strings.Contains(err.Error(), "damaged") {
			t.Errorf("%s: the message does not say what is damaged: %v", name, err)
		}
		if after, _ := os.ReadFile(p); string(after) != string(b) {
			t.Errorf("%s: the damaged library was changed", name)
		}
	}
}

// TestSavedForGood: a power cut takes back what the disk was not made to
// write, so each of the database's connections has to wait for the disk, but
// for the one that writes notes. And each waits for its turn for long enough:
// ten seconds were not enough on a slow disk that others kept busy. A note is
// not worth such a wait.
func TestSavedForGood(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, d := range []struct {
		name  string
		db    *sql.DB
		level int // 2 is FULL, 1 is NORMAL
		wait  int // in milliseconds
	}{{"DB", s.DB, 2, 60000}, {"Notes", s.Notes, 1, 2000}} {
		for i := range d.db.Stats().MaxOpenConnections {
			c, err := d.db.Conn(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close() // held, so that the next one is another
			var level, wait int
			if err := c.QueryRowContext(context.Background(), `PRAGMA synchronous`).Scan(&level); err != nil || level != d.level {
				t.Errorf("%s, connection %d: synchronous is %d (%v), want %d", d.name, i+1, level, err, d.level)
			}
			if err := c.QueryRowContext(context.Background(), `PRAGMA busy_timeout`).Scan(&wait); err != nil || wait != d.wait {
				t.Errorf("%s, connection %d: waits %d ms for its turn (%v), want %d", d.name, i+1, wait, err, d.wait)
			}
		}
	}
}

// TestOpenedTogether: programs that start at the same moment, the first time
// ever, make one library together.
func TestOpenedTogether(t *testing.T) {
	for range 20 {
		dir := t.TempDir()
		const programs = 5
		ids, errs := make(chan string, programs), make(chan error, programs)
		begin := make(chan struct{})
		for range programs {
			go func() {
				<-begin
				s, err := Open(dir)
				if err == nil {
					ids <- s.LibraryID()
					err = s.Close()
				}
				errs <- err
			}()
		}
		close(begin)
		for range programs {
			if err := <-errs; err != nil {
				t.Fatal(err)
			}
		}
		first := <-ids
		for range programs - 1 {
			if id := <-ids; id != first || id == "" {
				t.Fatalf("libraries %q and %q", first, id)
			}
		}
	}
}

// TestInUse: that another program does not let go of the library is told in
// plain words.
func TestInUse(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	hasty, err := sql.Open("sqlite", FileURI(filepath.Join(s.Dir, "library.db"))) // does not wait at all
	if err != nil {
		t.Fatal(err)
	}
	defer hasty.Close()
	err = s.Tx(context.Background(), func(*sql.Tx) error { return KVSet(hasty, "key", "value") })
	if err == nil || Why(err) != "another program is using the library" {
		t.Errorf("%v: %q", err, Why(err))
	}
}
