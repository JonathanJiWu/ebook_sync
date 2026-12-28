package store

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"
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
	// The folder watcher passes over names like this one.
	tmp := filepath.Join(filepath.Dir(path), fmt.Sprintf(".%d.ebsync-tmp", time.Now().UnixNano()))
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
