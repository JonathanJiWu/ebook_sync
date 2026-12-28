//go:build !windows

package watch

import (
	"os"
	"testing"
)

// hold keeps the file from being read until release is called.
func hold(t *testing.T, path string) (release func()) {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	if os.Getuid() != 0 {
		must(os.Chmod(path, 0))
		return func() { t.Helper(); must(os.Chmod(path, 0o644)) }
	}
	// The superuser can read every file, but not this one.
	const unreadable = "/proc/self/mem"
	if _, err := os.Stat(unreadable); err != nil {
		t.Skip("the superuser can read every file here")
	}
	must(os.Rename(path, path+".held"))
	must(os.Symlink(unreadable, path))
	return func() { t.Helper(); must(os.Remove(path)); must(os.Rename(path+".held", path)) }
}
