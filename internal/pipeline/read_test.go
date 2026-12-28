package pipeline

import (
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/JonathanJiWu/ebook_sync/internal/model"
	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
)

// endless is a file that never ends.
type endless struct{}

func (endless) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// TestReadFile: a book file is read whole, and one that is too large is
// refused by its size, without reading it.
func TestReadFile(t *testing.T) {
	dir := t.TempDir()
	small := filepath.Join(dir, "small.txt")
	if err := os.WriteFile(small, []byte("a short book"), 0o644); err != nil {
		t.Fatal(err)
	}
	if b, err := ReadFile(small); err != nil || string(b) != "a short book" {
		t.Errorf("a small file: %q, %v", b, err)
	}
	if _, err := ReadFile(filepath.Join(dir, "none.epub")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a file that is not there: %v", err)
	}
	if _, err := ReadFile(dir); err == nil {
		t.Error("a folder was read as a book")
	}

	big := filepath.Join(dir, "big.epub")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(MaxSourceBytes + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if mb := testbooks.PeakMB(func() { _, err = ReadFile(big) }); mb > 5 {
		t.Errorf("refusing a file that is too large took %d MB", mb)
	}
	wantTooLarge(t, "a file that is too large", err)
}

func wantTooLarge(t *testing.T, what string, err error) {
	t.Helper()
	var rej *model.Reject
	if !errors.As(err, &rej) || rej.Code != "FMT-004" || !strings.Contains(rej.Message, "300 MB") {
		t.Errorf("%s: %v", what, err)
	}
}

// TestRead: what arrives counts, not the size that was announced.
func TestRead(t *testing.T) {
	for _, c := range []struct {
		name string
		size int64
	}{{"the right size", 5}, {"too small a size", 2}, {"too large a size", 1000}, {"no size", -1}, {"an absurd size", 1 << 62}} {
		if b, err := read(strings.NewReader("hello"), c.size, 1000); err != nil || string(b) != "hello" {
			t.Errorf("%s: %q, %v", c.name, b, err)
		}
	}
	if b, err := read(io.LimitReader(endless{}, 1000), 0, 1000); err != nil || len(b) != 1000 {
		t.Errorf("exactly the limit: %d bytes, %v", len(b), err)
	}
	_, err := read(endless{}, 10, 1000)
	wantTooLarge(t, "a file that never ends", err)
	// The announced size is reserved at once, so that a large file is not
	// copied from one buffer to the next while it arrives.
	const size = 60 << 20
	if mb := testbooks.PeakMB(func() { _, err = Read(io.LimitReader(endless{}, size), size) }); err != nil || mb > 70 {
		t.Errorf("reading 60 MB took %d MB, %v", mb, err)
	}
}

// TestLittleMemory: a server that has to get along with little memory refuses a
// book that is too large for it. It used to be killed while it converted one.
func TestLittleMemory(t *testing.T) {
	before := debug.SetMemoryLimit(400 << 20) // as in fly.toml
	t.Cleanup(func() { debug.SetMemoryLimit(before) })
	if got := MaxSource(); got != 100<<20 {
		t.Errorf("takes books of up to %d bytes", got)
	}
	path := filepath.Join(t.TempDir(), "large.epub")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(100<<20 + 1); err != nil {
		t.Fatal(err)
	}
	refused := map[string]error{}
	_, refused["a file"] = ReadFile(path)
	_, refused["an upload"] = Read(f, 100<<20+1)
	_, refused["a book of the library"] = Analyze(make([]byte, 100<<20+1), "large.epub", Options{})
	for what, err := range refused {
		var rej *model.Reject
		if !errors.As(err, &rej) || rej.Code != "FMT-004" || !strings.Contains(rej.Message, "100 MB") || !strings.Contains(rej.Message, "memory") {
			t.Errorf("%s: %v", what, err)
		}
	}
	for _, much := range []int64{4 << 30, math.MaxInt64} { // no limit is set: the largest number
		debug.SetMemoryLimit(much)
		if got := MaxSource(); got != MaxSourceBytes {
			t.Errorf("with %d bytes of memory: books of up to %d bytes", much, got)
		}
	}
}
