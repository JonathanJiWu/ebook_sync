package main

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/gateway"
)

func TestHostRefusesBadSettings(t *testing.T) {
	data, _ := dataDir(t)
	for _, c := range []struct {
		name string
		env  []string
		args []string
		want string
	}{
		{"no address", []string{"EBSYNC_PUBLIC_URL=", "EBSYNC_PASSWORD=correct horse battery"}, nil, "set EBSYNC_PUBLIC_URL"},
		{"an address with a path", []string{"EBSYNC_PUBLIC_URL=https://example.com/books", "EBSYNC_PASSWORD=correct horse battery"}, nil, "must be only the address"},
		{"no password", []string{"EBSYNC_PUBLIC_URL=https://books.example.com", "EBSYNC_PASSWORD="}, nil, "set EBSYNC_PASSWORD"},
		{"a short password", []string{"EBSYNC_PUBLIC_URL=https://books.example.com", "EBSYNC_PASSWORD=short"}, nil, "at least 12 characters"},
		{"a flag over the environment", []string{"EBSYNC_PUBLIC_URL=https://books.example.com", "EBSYNC_PASSWORD=correct horse battery"},
			[]string{"--public-url", "ftp://books.example.com"}, "not a web address"},
	} {
		out, code := ebsync(t, c.env, append([]string{"--data", data, "host"}, c.args...)...)
		want(t, c.name, out, code, 1, "ebsync host: ", c.want)
	}
}

// TestHostRecovers: a server that starts with a damaged library, and that no
// one watches, goes on with the newest daily copy.
func TestHostRecovers(t *testing.T) {
	data, _ := damagedLibrary(t)
	port := freePort(t)
	cmd := command([]string{fmt.Sprintf("EBSYNC_PUBLIC_URL=http://127.0.0.1:%d", port), "EBSYNC_PASSWORD=correct horse battery", fmt.Sprintf("PORT=%d", port)},
		"--data", data, "host")
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); pw.Close(); close(done) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
	out := follow(pr)
	out.waitFor(t, regexp.MustCompile(`library\.db, is damaged`))
	out.waitFor(t, regexp.MustCompile(`as it was on 5 December 2026`))
	out.waitFor(t, regexp.MustCompile(`App and Kobo address:`))
}

// TestHost runs ebsync online, as a container would, and uses it as a
// browser and a Kobo would.
func TestHost(t *testing.T) {
	data, _ := dataDir(t)
	port := freePort(t)
	origin := fmt.Sprintf("http://127.0.0.1:%d", port)
	const password = "correct horse battery"
	cmd := command([]string{"EBSYNC_PUBLIC_URL=" + origin, "EBSYNC_PASSWORD=" + password, fmt.Sprintf("PORT=%d", port)}, "--data", data, "host")
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var waitErr error
	done := make(chan struct{})
	go func() {
		waitErr = cmd.Wait()
		pw.Close()
		close(done)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-done
	})
	out := follow(pr)
	out.waitFor(t, regexp.MustCompile(`App and Kobo address:\s+`+regexp.QuoteMeta(origin)+`$`))
	out.waitFor(t, regexp.MustCompile(`The address is not https`))

	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(path string, cookie *http.Cookie) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest("GET", origin+path, nil)
		if cookie != nil {
			req.AddCookie(cookie)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, string(b)
	}
	if resp, body := get("/healthz", nil); resp.StatusCode != 200 || body != "ok\n" {
		t.Errorf("/healthz: %s %q", resp.Status, body)
	}
	if resp, body := get("/", nil); resp.StatusCode != http.StatusUnauthorized || !strings.Contains(body, `id="password"`) {
		t.Errorf("the sign-in page: %s", resp.Status)
	}
	if resp, body := get(gateway.CheckPath, nil); resp.StatusCode != 200 || body != string(gateway.CheckReply()) {
		t.Errorf("the address check: %s", resp.Status)
	}

	resp, err := client.PostForm(origin+"/signin", url.Values{"password": {password}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	i := slices.IndexFunc(resp.Cookies(), func(c *http.Cookie) bool { return c.Name == "ebsync_session" })
	if resp.StatusCode != http.StatusSeeOther || i < 0 {
		t.Fatalf("sign in: %s, cookies %v", resp.Status, resp.Cookies())
	}
	session := resp.Cookies()[i]
	if resp, body := get("/api/state", session); resp.StatusCode != 200 || !strings.Contains(body, `"online":{"origin":"`+origin+`"`) {
		t.Errorf("state: %s %.300s", resp.Status, body)
	}
	// Soon after it starts, the server checks its own public address.
	out.waitFor(t, regexp.MustCompile(`public address check passed`))
	if _, body := get("/api/state", session); !strings.Contains(body, `"ok":true`) {
		t.Errorf("the check is not in the state: %.500s", body)
	}

	if runtime.GOOS == "windows" {
		return // no Ctrl+C to send; the cleanup stops it
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("did not stop after Ctrl+C")
	}
	if text := out.rest(); waitErr != nil || !strings.Contains(text, "ebook_sync stopped.") {
		t.Errorf("after Ctrl+C: %v\n%s", waitErr, text)
	}
}
