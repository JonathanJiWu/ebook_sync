package store

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestLock: one ebook_sync at a time runs with a library. Another one, and
// putting a copy in the database's place, have to wait until it ends.
func TestLock(t *testing.T) {
	dir, s := library(t, 1)
	s.Close()
	unlock, err := Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Lock(dir); !errors.Is(err, ErrInUse) || !strings.Contains(err.Error(), dir) {
		t.Errorf("a second ebook_sync with the library: %v", err)
	}
	if other, err := Lock(t.TempDir()); err != nil {
		t.Errorf("one with another library: %v", err)
	} else {
		other()
	}
	// Backup programs read all files.
	if _, err := os.ReadFile(filepath.Join(dir, "library.lock")); err != nil {
		t.Error(err)
	}

	damage(t, filepath.Join(dir, "library.db"))
	before := names(t, dir)
	if done, err := Recover(dir, firstDay); !errors.Is(err, ErrInUse) {
		t.Errorf("recovered while the library is in use: %+v, %v", done, err)
	}
	if after := names(t, dir); !slices.Equal(before, after) {
		t.Errorf("changed while the library is in use: %q, before %q", after, before)
	}
	unlock()
	if _, err := Recover(dir, firstDay); err != nil {
		t.Errorf("once it has ended: %v", err)
	}
	if unlock, err = Lock(dir); err != nil {
		t.Errorf("an ebook_sync after that: %v", err)
	} else {
		unlock()
	}
}

// TestLockless: where files cannot be locked, or not by this user, ebook_sync
// runs all the same.
func TestLockless(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "library.lock"), 0o700); err != nil { // in the way
		t.Fatal(err)
	}
	unlock, err := Lock(filepath.Join(dir, "library.lock", "not there"))
	if err != nil {
		t.Fatal(err)
	}
	unlock()
}
