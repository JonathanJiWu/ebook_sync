//go:build !windows

package pairing

import (
	"os"
	"path/filepath"
	"runtime"
)

// candidateRoots lists the mount points a Kobo can be at.
func candidateRoots() []string {
	if runtime.GOOS == "darwin" {
		roots, _ := filepath.Glob("/Volumes/*")
		return roots
	}
	var roots []string
	user := os.Getenv("USER")
	for _, p := range []string{"/media/" + user + "/*", "/run/media/" + user + "/*", "/media/*", "/mnt/*"} {
		m, _ := filepath.Glob(p)
		roots = append(roots, m...)
	}
	return roots
}
