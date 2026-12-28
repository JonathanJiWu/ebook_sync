package store

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// TestStartOnFullDisk: a library on a disk without a free byte is not called
// damaged, and opens again as soon as there is room.
func TestStartOnFullDisk(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mount("tmpfs", dir, "tmpfs", 0, "size=2m"); err != nil {
		t.Skip("only root can make a small disk: ", err)
	}
	defer syscall.Unmount(dir, 0)
	open := func() error {
		s, err := Open(dir)
		if err == nil {
			s.Close()
		}
		return err
	}
	if err := open(); err != nil {
		t.Fatal(err)
	}
	filler := filepath.Join(dir, "filler")
	if err := os.WriteFile(filler, make([]byte, 4<<20), 0o600); !Full(err) {
		t.Fatalf("filling the disk: %v", err)
	}
	if n, err := Room(dir); err != nil || n != 0 {
		t.Errorf("room for %d bytes, %v", n, err)
	}
	if err := open(); err == nil || !strings.HasPrefix(err.Error(), "the disk with the library, "+dir+", is full. Make some room on it, then start ebook_sync again") {
		t.Errorf("opening the library: %v", err)
	}
	if err := os.Remove(filler); err != nil {
		t.Fatal(err)
	}
	if err := open(); err != nil {
		t.Errorf("once there is room: %v", err)
	}
}
