package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ErrInUse says that another ebook_sync runs with the library.
var ErrInUse = errors.New("in use by another ebook_sync")

// Lock marks the library in dir as in use, until unlock is called or this
// program ends, in whatever way. The database can be changed by several
// programs at once: this is for what only one may do at a time, which is to
// serve the library, and to put a copy in the database's place. Where files
// cannot be locked, as on some network drives, nothing is marked.
func Lock(dir string) (unlock func(), err error) {
	f, err := os.OpenFile(filepath.Join(dir, "library.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return func() {}, nil
	}
	if errors.Is(lock(f), locked) {
		f.Close()
		return nil, fmt.Errorf("the library in %s is %w: stop that one first", dir, ErrInUse)
	}
	return func() { f.Close() }, nil
}
