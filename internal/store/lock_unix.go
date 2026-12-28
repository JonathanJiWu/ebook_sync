//go:build !windows

package store

import (
	"os"

	"golang.org/x/sys/unix"
)

// locked is the system's error for a file that another program has locked.
const locked = unix.EWOULDBLOCK

// lock locks a file until it is closed.
func lock(f *os.File) error {
	for {
		if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != unix.EINTR {
			return err
		}
	}
}
