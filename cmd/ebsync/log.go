package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// The log starts afresh when it is this old or long. The one before is kept,
// so what happened can be looked up for 15 days at least, and for 30 at most.
const (
	logDays = 15
	logSize = 4 << 20
)

// logFile is ebsync.log in the data folder; the one before is ebsync.log.1.
type logFile struct {
	path string
	now  func() time.Time

	mu    sync.Mutex
	f     *os.File
	size  int64
	since time.Time // when its first line was written
}

func openLog(data string, now func() time.Time) (*logFile, error) {
	if err := os.MkdirAll(data, 0o700); err != nil {
		return nil, err
	}
	l := &logFile{path: filepath.Join(data, "ebsync.log"), now: now}
	return l, l.open()
}

// open goes on with the log that is there, or starts one.
func (l *logFile) open() error {
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	l.f, l.size, l.since = f, 0, l.now()
	if fi, err := f.Stat(); err == nil {
		l.size = fi.Size()
	}
	// The first line starts with "time=2026-12-28T10:15:00.000Z ".
	head := make([]byte, 64)
	n, _ := io.ReadFull(f, head)
	stamp, _, _ := strings.Cut(strings.TrimPrefix(string(head[:n]), "time="), " ")
	if t, err := time.Parse(time.RFC3339, stamp); err == nil {
		l.since = t
	}
	return nil
}

func (l *logFile) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.size > logSize || l.now().Sub(l.since) > logDays*24*time.Hour {
		l.f.Close()
		moved := os.Rename(l.path, l.path+".1")
		if err := l.open(); err != nil {
			return 0, err
		}
		if moved != nil { // go on with it, and try again another time
			l.size, l.since = 0, l.now()
		}
	}
	n, err := l.f.Write(b)
	l.size += int64(n)
	return n, err
}

func (l *logFile) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.f.Close()
}
