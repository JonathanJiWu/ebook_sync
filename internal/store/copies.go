package store

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// The database is copied into this folder of the data folder once a day, and
// the newest copies are kept. (The folder "backups" holds the Kobos' settings.)
const (
	copiesFolder = "library-copies"
	copiesKept   = 7
)

// Broken is why a library cannot be opened when its database is damaged, or
// is missing although it has been copied before.
type Broken struct {
	Path    string // of the database
	Problem string
	Copies  bool // whether there are daily copies, for Recover
}

func (b *Broken) Error() string {
	s := fmt.Sprintf("the library's database, %s, %s", b.Path, b.Problem)
	if b.Copies {
		s += ". To put its newest daily copy in its place, run ebsync recover"
	}
	return s
}

// copyName is the name of a day's copy.
func copyName(day time.Time) string { return "library-" + day.Format(time.DateOnly) + ".db" }

// copies lists the daily copies of a library's database, oldest first. One
// from a day still to come was made while the computer's clock was wrong: it
// counts as older than the others.
func copies(dir string, today time.Time) []string {
	folder := filepath.Join(dir, copiesFolder)
	list, _ := os.ReadDir(folder) // by name
	var ahead, out []string
	for _, e := range list {
		if ok, _ := filepath.Match("library-????-??-??.db", e.Name()); !ok || !e.Type().IsRegular() {
			continue
		}
		if p := filepath.Join(folder, e.Name()); e.Name() > copyName(today) {
			ahead = append(ahead, p)
		} else {
			out = append(out, p)
		}
	}
	return append(ahead, out...)
}

// Copy makes the day's copy of the database, unless there is one, and deletes
// the oldest copies. It reports whether it made one.
func (s *Store) Copy(now time.Time) (bool, error) {
	folder := filepath.Join(s.Dir, copiesFolder)
	path := filepath.Join(folder, copyName(now))
	if fi, err := os.Stat(path); err == nil && fi.Mode().IsRegular() {
		return false, nil
	}
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return false, err
	}
	tmp := tempName(folder)
	defer os.Remove(tmp) // if it did not get its name
	if _, err := s.DB.Exec(`VACUUM INTO ?`, tmp); err != nil {
		return false, err
	}
	if err := flush(tmp); err != nil {
		return false, err
	}
	if err := checkCopy(tmp); err != nil {
		return false, fmt.Errorf("the copy %w", err)
	}
	if err := rename(tmp, path); err != nil {
		return false, err
	}
	var err error
	for list := copies(s.Dir, now); len(list) > copiesKept; list = list[1:] {
		err = errors.Join(err, os.Remove(list[0]))
	}
	return true, err
}

// checkCopy makes sure that a copy is whole and holds a library.
func checkCopy(path string) error {
	db, err := sql.Open("sqlite", FileURI(path)+"?mode=ro&immutable=1")
	if err != nil {
		return err
	}
	defer db.Close()
	found, err := check(db)
	if err == nil && !found {
		err = errors.New("holds no library")
	}
	return err
}

// Recovery is what Recover did.
type Recovery struct {
	Copy string    // the name of the copy that is in use now
	Day  time.Time // the day it was made
	Kept string    // the folder that has the files that were there before
}

// Recover puts the newest daily copy that is whole in the place of a database
// that is damaged or missing. It changes nothing else, and nothing at all if
// the library can be used or is in use, or no copy can.
func Recover(dir string, now time.Time) (*Recovery, error) {
	path := filepath.Join(dir, "library.db")
	list := copies(dir, now)
	if _, err := os.Stat(path); err != nil && len(list) == 0 {
		return nil, fmt.Errorf("there is no library in %s", dir)
	}
	unlock, err := Lock(dir)
	if err != nil {
		return nil, err
	}
	defer unlock()
	s, err := Open(dir)
	if err == nil {
		s.Close()
		return nil, fmt.Errorf("the library in %s is whole: nothing was changed", dir)
	}
	var broken *Broken
	if !errors.As(err, &broken) {
		return nil, err // in use, or of a newer version
	}
	problem := fmt.Errorf("the library's database, %s, %s", path, broken.Problem)
	if len(list) == 0 {
		return nil, fmt.Errorf("%w, and there is no daily copy of it", problem)
	}
	problem = fmt.Errorf("%w, and so are its daily copies", problem)
	for i := len(list) - 1; i >= 0; i-- {
		name := filepath.Base(list[i])
		if err := checkCopy(list[i]); err != nil {
			problem = fmt.Errorf("%w; %s %w", problem, name, err)
			continue
		}
		kept := filepath.Join(dir, "library-damaged-"+now.Format("20060102-150405"))
		if err := replace(path, list[i], kept); err != nil {
			return nil, err
		}
		day, _ := time.Parse("library-"+time.DateOnly+".db", name)
		s, err := Open(dir)
		if err != nil {
			return nil, err
		}
		defer s.Close()
		Event(s.DB, "", "", "recovered", day.Format(time.DateOnly))
		return &Recovery{Copy: name, Day: day, Kept: kept}, nil
	}
	return nil, problem
}

// replace puts a copy in the place of the database, whose files go to the
// folder kept; if one of them cannot be moved, all stay.
func replace(path, copied, kept string) (err error) {
	tmp := tempName(filepath.Dir(path))
	defer os.Remove(tmp)
	if err := copyFile(copied, tmp); err != nil {
		return err
	}
	if err := os.Mkdir(kept, 0o700); err != nil {
		return err
	}
	type move struct{ from, to string }
	var moved []move
	defer func() {
		if err == nil {
			return
		}
		for i := len(moved) - 1; i >= 0; i-- {
			err = errors.Join(err, rename(moved[i].to, moved[i].from))
		}
		os.Remove(kept) // which is empty again
	}()
	// The database goes last: with a -wal file of the old one next to it, the
	// copy would be damaged too.
	for _, end := range []string{"-wal", "-shm", ""} {
		m := move{path + end, filepath.Join(kept, "library.db"+end)}
		if err := rename(m.from, m.to); err == nil {
			moved = append(moved, m)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return rename(tmp, path)
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Sync(), out.Close())
}

// flush makes sure that a file is on the disk, not only on its way there.
func flush(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}
