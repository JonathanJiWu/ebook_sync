package main

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestLogFile: the log goes on after a restart, starts afresh once it is old
// or long, and keeps the one before.
func TestLogFile(t *testing.T) {
	data := filepath.Join(t.TempDir(), "data")
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	start := func() *logFile {
		t.Helper()
		l, err := openLog(data, func() time.Time { return now })
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	line := func(l *logFile, text string) {
		t.Helper()
		if _, err := fmt.Fprintf(l, "time=%s level=INFO msg=%q\n", now.Format(time.RFC3339Nano), text); err != nil {
			t.Fatal(err)
		}
	}
	read := func(name string) string {
		b, _ := os.ReadFile(filepath.Join(data, name))
		return string(b)
	}
	check := func(when, current, before string) {
		t.Helper()
		for name, want := range map[string]string{"ebsync.log": current, "ebsync.log.1": before} {
			got := []string{}
			for l := range strings.Lines(read(name)) {
				_, msg, _ := strings.Cut(strings.TrimSpace(l), "msg=")
				got = append(got, strings.Trim(msg, `"`))
			}
			if s := strings.Join(got, " "); s != want {
				t.Errorf("%s: %s has %q, want %q", when, name, s, want)
			}
		}
	}

	l := start()
	line(l, "one")
	l.Close()
	now = now.AddDate(0, 0, 14)
	l = start()
	line(l, "two")
	check("started again after 14 days", "one two", "")
	now = now.AddDate(0, 0, 2)
	line(l, "three") // while the program runs
	check("after 16 days", "three", "one two")
	l.Close()
	now = now.AddDate(0, 0, 40)
	l = start()
	line(l, "four")
	check("started again after 40 days", "four", "three")

	long := strings.Repeat("x", 1<<20)
	for range 4 {
		line(l, long)
	}
	line(l, "five")
	l.Close()
	if fi, err := os.Stat(filepath.Join(data, "ebsync.log.1")); err != nil || fi.Size() < 4<<20 || fi.Size() > 6<<20 {
		t.Errorf("the long log was not kept: %v", err)
	}
	if got := read("ebsync.log"); !strings.Contains(got, "five") || len(got) > 1000 {
		t.Errorf("the log after a long one has %d bytes", len(got))
	}

	// The time of a line is where the program's own log has it.
	if err := os.RemoveAll(data); err != nil {
		t.Fatal(err)
	}
	now = time.Now()
	l = start()
	slog.New(slog.NewTextHandler(l, nil)).Info("six")
	l.Close()
	now = now.AddDate(0, 0, 16)
	l = start()
	line(l, "seven")
	l.Close()
	if !strings.Contains(read("ebsync.log.1"), "six") || strings.Contains(read("ebsync.log"), "six") {
		t.Errorf("the age of the program's own log was not seen")
	}
	// A log that cannot be moved goes on.
	if err := os.RemoveAll(filepath.Join(data, "ebsync.log.1")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(data, "ebsync.log.1", "in the way"), 0o700); err != nil {
		t.Fatal(err)
	}
	now = now.AddDate(0, 0, 16)
	l = start()
	line(l, "eight")
	line(l, "nine")
	l.Close()
	check("after a move that failed", "seven eight nine", "")
}
