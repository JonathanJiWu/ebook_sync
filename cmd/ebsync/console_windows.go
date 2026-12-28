//go:build windows

package main

import (
	"bufio"
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

var (
	kernel32                  = syscall.NewLazyDLL("kernel32.dll")
	procGetConsoleProcessList = kernel32.NewProc("GetConsoleProcessList")
	procSetConsoleTitleW      = kernel32.NewProc("SetConsoleTitleW")
)

// ownConsole reports whether this process is alone in its console window,
// which means Windows opened the window for it: the program was started by
// double-clicking it, not from a Command Prompt or PowerShell.
var ownConsole = func() bool {
	var ids [4]uint32
	n, _, _ := procGetConsoleProcessList.Call(uintptr(unsafe.Pointer(&ids[0])), uintptr(len(ids)))
	return n == 1
}

func setConsoleTitle(title string) {
	if p, err := syscall.UTF16PtrFromString(title); err == nil {
		_, _, _ = procSetConsoleTitleW.Call(uintptr(unsafe.Pointer(p)))
	}
}

// pauseIfOwnConsole keeps a double-clicked program's window open after an
// error, so the message can be read before Windows closes the window.
func pauseIfOwnConsole() {
	if !ownConsole() {
		return
	}
	fmt.Fprint(os.Stderr, "\nPress Enter to close this window.")
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
}
