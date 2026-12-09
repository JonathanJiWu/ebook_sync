//go:build linux || darwin

package pairing

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A drive that never answers (here: a version file that is a FIFO with no
// writer, so reading it blocks) must not hold up the search.
func TestFindInSkipsHangingDrive(t *testing.T) {
	good := fakeKobo(t)
	stuck := t.TempDir()
	if err := os.MkdirAll(filepath.Join(stuck, ".kobo"), 0o755); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(stuck, ".kobo", "version")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Skip("mkfifo:", err)
	}
	// Unblock the reader at the end so its goroutine ends.
	t.Cleanup(func() {
		if f, err := os.OpenFile(fifo, os.O_WRONLY, 0); err == nil {
			f.Close()
		}
	})
	start := time.Now()
	got := findIn([]string{stuck, good.Root}, 300*time.Millisecond)
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("findIn took %v", d)
	}
	if len(got) != 1 || got[0].Root != good.Root {
		t.Fatalf("findIn = %+v; want only the answering Kobo", got)
	}
}
