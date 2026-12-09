//go:build windows

package pairing

import (
	"syscall"
	"unsafe"
)

var (
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	getLogicalDrives = kernel32.NewProc("GetLogicalDrives")
	getDriveType     = kernel32.NewProc("GetDriveTypeW")
)

// Drive types from GetDriveTypeW.
const (
	driveRemovable = 2
	driveFixed     = 3
)

// candidateRoots lists the drives a Kobo can be: removable or fixed disks.
// Network shares, CD drives and RAM disks are skipped, so looking for a Kobo
// never waits on a slow network drive. Drives A and B are floppy letters.
func candidateRoots() []string {
	mask, _, _ := getLogicalDrives.Call()
	var roots []string
	for i := 2; i < 26; i++ {
		if mask&(1<<uint(i)) == 0 {
			continue
		}
		root := string(rune('A'+i)) + `:\`
		p, err := syscall.UTF16PtrFromString(root)
		if err != nil {
			continue
		}
		t, _, _ := getDriveType.Call(uintptr(unsafe.Pointer(p)))
		if t == driveRemovable || t == driveFixed {
			roots = append(roots, root)
		}
	}
	return roots
}
