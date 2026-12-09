// Package desktop opens links in the default browser and folders in the
// file manager.
package desktop

import (
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// ErrDisabled is returned when EBSYNC_NO_BROWSER is set (tests, servers
// without a desktop): the caller shows the link instead.
var ErrDisabled = errors.New("opening apps is turned off (EBSYNC_NO_BROWSER)")

// Open opens an http(s) URL in the default browser, or a folder in the
// file manager. It does not wait for the app.
func Open(target string) error {
	if os.Getenv("EBSYNC_NO_BROWSER") != "" {
		return ErrDisabled
	}
	isURL := strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://")
	var c *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		c = exec.Command("open", target)
	case "windows":
		if isURL {
			c = exec.Command("rundll32", "url.dll,FileProtocolHandler", target)
		} else {
			c = exec.Command("explorer", target)
		}
	default:
		c = exec.Command("xdg-open", target)
	}
	if err := c.Start(); err != nil {
		return err
	}
	go func() { _ = c.Wait() }()
	return nil
}

// OpenFolder opens an existing folder in the file manager.
func OpenFolder(dir string) error {
	fi, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return errors.New(dir + " is not a folder")
	}
	return Open(dir)
}
