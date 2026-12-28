package watch

import (
	"syscall"
	"testing"
)

// hold keeps the file from being read, as another program does that is still
// writing it, until release is called.
func hold(t *testing.T, path string) (release func()) {
	t.Helper()
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := syscall.CreateFile(name, syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.CloseHandle(h) })
	return func() { _ = syscall.CloseHandle(h); h = syscall.InvalidHandle }
}
