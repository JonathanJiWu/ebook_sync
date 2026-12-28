//go:build !windows

package store

import (
	"errors"
	"syscall"

	"golang.org/x/sys/unix"
)

// full are the system's errors for a disk, or a share of one, that is full.
var full = []syscall.Errno{unix.ENOSPC, unix.EDQUOT}

// Room is how many bytes can still be written to the disk that holds dir.
func Room(dir string) (int64, error) {
	var s unix.Statfs_t
	if err := unix.Statfs(dir, &s); err != nil {
		return 0, err
	}
	if s.Blocks == 0 {
		return 0, errors.ErrUnsupported // the disk does not say
	}
	return int64(s.Bavail) * int64(s.Bsize), nil
}
