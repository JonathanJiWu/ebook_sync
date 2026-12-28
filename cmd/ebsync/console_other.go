//go:build !windows

package main

// ownConsole reports whether the program has a window of its own that
// closes when it exits; only on Windows can that happen.
var ownConsole = func() bool { return false }

func setConsoleTitle(string) {}

func pauseIfOwnConsole() {}
