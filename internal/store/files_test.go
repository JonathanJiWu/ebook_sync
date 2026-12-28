package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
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
