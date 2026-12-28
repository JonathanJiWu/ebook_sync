package store

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// WriteFile writes a file whole or not at all: whoever reads it finds all of
// the old text or all of the new one, also after a crash.
func WriteFile(path string, data []byte, perm os.FileMode) error {
	if fi, err := os.Stat(path); err == nil && !fi.Mode().IsRegular() {
		return os.WriteFile(path, data, perm) // a device, or a folder, which fails
	}
	if p, err := filepath.EvalSymlinks(path); err == nil {
		path = p // replace the file, not the link to it
	}
	tmp := tempName(filepath.Dir(path))
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		var pe *fs.PathError
		if errors.As(err, &pe) {
			pe.Path = path // the name the caller knows
		}
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// Full tells whether something could not be written because the disk is full.
func Full(err error) bool {
	var db *sqlite.Error
	if errors.As(err, &db) {
		// The second is the first thing that does not fit when a library is
		// opened: the index of what was written last.
		return db.Code()&0xff == sqlite3.SQLITE_FULL || db.Code() == sqlite3.SQLITE_IOERR_SHMSIZE
	}
	var sys syscall.Errno
	return errors.As(err, &sys) && slices.Contains(full, sys)
}

// Busy tells whether the database could not be used because of another program.
func Busy(err error) bool {
	var db *sqlite.Error
	return errors.As(err, &db) && db.Code()&0xff == sqlite3.SQLITE_BUSY
}

// Why says what went wrong with a file, for use in a sentence: without the
// name of the file, which is often that of a temporary one and tells the user
// nothing, and without the full stop that ends the messages of Windows.
func Why(err error) string {
	var path *fs.PathError
	var link *os.LinkError
	switch {
	case Full(err):
		return "the disk is full"
	case Busy(err):
		return "another program is using the library"
	case errors.As(err, &path):
		err = path.Err
	case errors.As(err, &link):
		err = link.Err
	}
	return strings.TrimSuffix(err.Error(), ".")
}

// Sweep deletes files that a program which was stopped left half-written, once
// they are a day old, and damaged ones that were set aside, after 30 days.
func (s *Store) Sweep(now time.Time) error {
	old := func(e fs.DirEntry, age time.Duration) bool {
		fi, err := e.Info()
		return err == nil && fi.Mode().IsRegular() && now.Sub(fi.ModTime()) > age
	}
	var failed error
	for _, dir := range []string{s.Dir, filepath.Join(s.Dir, copiesFolder), s.Blobs.tmp()} {
		list, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			failed = errors.Join(failed, err)
		}
		for _, e := range list {
			age := 24 * time.Hour
			switch {
			case strings.HasSuffix(e.Name(), ".ebsync-tmp"):
			case dir != s.Blobs.tmp():
				continue
			case strings.HasSuffix(e.Name(), ".corrupt"):
				age *= 30
			}
			if old(e, age) {
				failed = errors.Join(failed, os.Remove(filepath.Join(dir, e.Name())))
			}
		}
	}
	return failed
}

// tempName is a new name for a file that is still being written. The folder
// watcher passes over names like it.
func tempName(dir string) string {
	return filepath.Join(dir, fmt.Sprintf(".%d.ebsync-tmp", time.Now().UnixNano()))
}

// rename moves a file, over one that is there. Windows refuses that while
// another program, such as a virus scanner, has one of the two open, so it
// is tried for up to two seconds there.
func rename(from, to string) error {
	err := os.Rename(from, to)
	for try := 0; err != nil && runtime.GOOS == "windows" && try < 400; try++ {
		time.Sleep(5 * time.Millisecond)
		err = os.Rename(from, to)
	}
	return err
}
