package store

import (
	"math"
	"os"

	"golang.org/x/sys/windows"
)

// locked is the system's error for a file that another program has locked.
const locked = windows.ERROR_LOCK_VIOLATION

// lock locks a file until it is closed. Windows lets nobody read what is
// locked, so that is one byte far beyond the end: a program that copies the
// whole folder does not stumble over it.
func lock(f *os.File) error {
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, 1, 0, &windows.Overlapped{OffsetHigh: math.MaxInt32})
}
