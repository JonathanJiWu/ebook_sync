package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestWriteFile: whoever reads a file while it is replaced, or after the
// program was stopped in the middle, finds all of the old text or all of the
// new one.
func TestWriteFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "settings.json")
	texts := []string{`{"a": 1}`, `{"a": "` + strings.Repeat("long ", 50_000) + `"}`, `{}`}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if b, err := os.ReadFile(p); err == nil && !json.Valid(b) {
				t.Errorf("read half a file: %d bytes", len(b))
				return
			}
		}
	}()
	for i := range 200 {
		text := texts[i%len(texts)]
		if err := WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if b, err := os.ReadFile(p); err != nil || string(b) != text {
			t.Fatalf("write %d: %d bytes, %v", i, len(b), err)
		}
	}
	close(stop)
	<-done
	if fi, err := os.Stat(p); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, %v", fi.Mode(), err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 1 {
		t.Errorf("files left behind: %v", left)
	}
}

// TestFullDisk: that the disk is full is told in the same plain words, whoever
// finds out.
func TestFullDisk(t *testing.T) {
	_, s := library(t, 0)
	s.DB.SetMaxOpenConns(1)
	if _, err := s.DB.Exec(`PRAGMA max_page_count = 1`); err != nil { // no more than there is
		t.Fatal(err)
	}
	var full error = syscall.ENOSPC
	if runtime.GOOS == "windows" {
		full = syscall.Errno(112) // ERROR_DISK_FULL
	}
	file := &fs.PathError{Op: "write", Path: "/data/blobs/tmp/put-1", Err: full}
	errs := []error{KVSet(s.DB, "large", strings.Repeat("x", 1<<20)), file, fmt.Errorf("saving the settings: %w", file)}
	if _, err := os.Stat("/dev/full"); err == nil {
		errs = append(errs, WriteFile("/dev/full", []byte("x"), 0o600))
	}
	for _, err := range errs {
		if !Full(err) || Why(err) != "the disk is full" {
			t.Errorf("%v: full %v, %q", err, Full(err), Why(err))
		}
	}
	for _, err := range []error{nil, io.EOF, os.Remove(filepath.Join(s.Dir, "nothing")), KVSet(s.DB, "\x00", "")} {
		if Full(err) {
			t.Errorf("%v: taken for a full disk", err)
		}
	}
}

// TestRoom: the room on a disk is that of the folder asked about.
func TestRoom(t *testing.T) {
	dir := t.TempDir()
	if n, err := Room(dir); err != nil || n < 1<<20 {
		t.Errorf("room for %d bytes, %v", n, err)
	}
	if n, err := Room(filepath.Join(dir, "nothing")); err == nil {
		t.Errorf("room for %d bytes in a folder that is not there", n)
	}
}

// TestWriteFileFails: what cannot be written changes nothing.
func TestWriteFileFails(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "folder")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{sub, filepath.Join(dir, "no such folder", "x")} {
		if err := WriteFile(p, []byte("x"), 0o600); err == nil {
			t.Errorf("wrote %s", p)
		}
	}
	if left, _ := os.ReadDir(dir); len(left) != 1 || !left[0].IsDir() {
		t.Errorf("files left behind: %v", left)
	}
}

// TestWriteFileLinks: a link stays a link, and a device stays a device.
func TestWriteFileLinks(t *testing.T) {
	dir := t.TempDir()
	target, link := filepath.Join(dir, "target"), filepath.Join(dir, "link")
	if err := os.WriteFile(target, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("no links here: %v", err)
	}
	if err := WriteFile(link, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(target); string(b) != "new" {
		t.Errorf("the file behind the link holds %q", b)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link is gone: %v, %v", fi.Mode(), err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	device := filepath.Join(dir, "device")
	if err := os.Symlink(os.DevNull, device); err != nil {
		t.Fatal(err)
	}
	if err := WriteFile(device, []byte("x"), 0o600); err != nil {
		t.Error(err)
	}
	if fi, err := os.Stat(os.DevNull); err != nil || fi.Mode()&os.ModeDevice == 0 {
		t.Fatalf("%s is no device any more: %v, %v", os.DevNull, fi.Mode(), err)
	}
}

// TestSweep: files that a program left half-written, and damaged ones that
// were set aside, go after a while; nothing else does.
func TestSweep(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	kept, err := s.Blobs.Put([]byte("a book"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	const day = 24 * time.Hour
	for name, f := range map[string]struct {
		age  time.Duration
		goes bool
	}{
		"blobs/tmp/put-123":                    {25 * time.Hour, true},
		"blobs/tmp/put-124":                    {23 * time.Hour, false},
		"blobs/tmp/" + kept + ".corrupt":       {29 * day, false},
		"blobs/tmp/" + kept[1:] + "0.corrupt":  {31 * day, true},
		".17.ebsync-tmp":                       {25 * time.Hour, true},
		".18.ebsync-tmp":                       {time.Minute, false},
		"library-copies/.19.ebsync-tmp":        {25 * time.Hour, true},
		"library-copies/library-2026-01-01.db": {90 * day, false},
		"backups/N418/Kobo eReader.conf.1":     {900 * day, false},
		"config.json":                          {900 * day, false},
		"mine.txt":                             {900 * day, false},
	} {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, now, now.Add(-f.age)); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := os.Stat(p); (err != nil) != f.goes {
				t.Errorf("%s: %v; it should go: %v", name, err, f.goes)
			}
		}()
	}
	if err := os.Chtimes(s.Blobs.Path(kept), now, now.Add(-900*day)); err != nil {
		t.Fatal(err)
	}
	if err := s.Sweep(now); err != nil {
		t.Error(err)
	}
	if err := s.Blobs.Verify(kept); err != nil {
		t.Error(err)
	}
}

// TestDamagedBlobs: a damaged file is never handed out, storing the same
// content again replaces it, and one that is set aside stays for 30 days.
func TestDamagedBlobs(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	book := []byte("the text of a book")
	sum, err := s.Blobs.Put(book)
	if err != nil {
		t.Fatal(err)
	}
	damage := func(data string) {
		t.Helper()
		p := s.Blobs.Path(sum)
		if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		long := time.Now().AddDate(0, -3, 0)
		if err := os.Chtimes(p, long, long); err != nil {
			t.Fatal(err)
		}
	}
	for _, data := range []string{"the text of a b00k", "the text"} {
		damage(data)
		if f, err := s.Blobs.OpenWhole(sum); !errors.Is(err, ErrDamaged) {
			f.Close()
			t.Errorf("%q: opened, %v", data, err)
		}
		if _, err := s.Blobs.Get(sum); !errors.Is(err, ErrDamaged) {
			t.Errorf("%q: read, %v", data, err)
		}
		if _, err := s.Blobs.Put(book); err != nil {
			t.Fatal(err)
		}
		if got, err := s.Blobs.Get(sum); err != nil || !bytes.Equal(got, book) {
			t.Errorf("%q: stored again, and it is %q, %v", data, got, err)
		}
	}

	damage("the text of a b00k")
	if err := s.Blobs.SetAside(sum); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Blobs.OpenWhole(sum); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("after it was set aside: %v", err)
	}
	aside := filepath.Join(s.Dir, "blobs", "tmp", sum+".corrupt")
	for _, after := range []struct {
		days  int
		there bool
	}{{0, true}, {29, true}, {31, false}} {
		if err := s.Sweep(time.Now().AddDate(0, 0, after.days)); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(aside); (err == nil) != after.there {
			t.Errorf("%d days later: %v", after.days, err)
		}
	}
	if _, err := s.Blobs.Put(book); err != nil {
		t.Fatal(err)
	}
	f, err := s.Blobs.OpenWhole(sum)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if got, _ := io.ReadAll(f); !bytes.Equal(got, book) {
		t.Errorf("opened, and it is %q", got)
	}
}
