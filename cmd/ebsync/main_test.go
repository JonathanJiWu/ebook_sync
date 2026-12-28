package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/hub"
	"github.com/JonathanJiWu/ebook_sync/internal/kobosim"
	"github.com/JonathanJiWu/ebook_sync/internal/pairing"
	"github.com/JonathanJiWu/ebook_sync/internal/store"
	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
)

// The tests run this test binary as ebsync itself.
func TestMain(m *testing.M) {
	if os.Getenv("EBSYNC_TEST_MAIN") == "1" {
		if os.Getenv("EBSYNC_TEST_CONSOLE") == "1" { // as when double-clicked on Windows
			ownConsole = func() bool { return true }
		}
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// command prepares ebsync with a fixed network address and no browser.
func command(env []string, args ...string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), "EBSYNC_TEST_MAIN=1", "EBSYNC_NO_BROWSER=1", "EBSYNC_ADDRESS=192.168.1.20")
	cmd.Env = append(cmd.Env, env...)
	return cmd
}

// ebsync runs one command and returns its output and exit code.
func ebsync(t *testing.T, env []string, args ...string) (string, int) {
	t.Helper()
	out, err := command(env, args...).CombinedOutput()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		return string(out), exit.ExitCode()
	case err != nil:
		t.Fatalf("ebsync %v: %v", args, err)
	}
	return string(out), 0
}

// program is "ebsync serve", running.
type program struct {
	cmd    *exec.Cmd
	output output
	ended  chan struct{}
}

// output is what a program says, readable while it runs.
type output struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.String()
}

// startServe starts "ebsync serve" and waits until a Kobo can reach it.
func startServe(t *testing.T, data string, cfg hub.Config, args ...string) *program {
	t.Helper()
	p := &program{cmd: command(nil, append([]string{"--data", data, "serve"}, args...)...), ended: make(chan struct{})}
	p.cmd.Stdout, p.cmd.Stderr = &p.output, &p.output
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = p.cmd.Wait(); close(p.ended) }()
	t.Cleanup(func() { p.kill() })
	for !hubAnswers(cfg.GatewayPort) {
		select {
		case <-p.ended:
			t.Fatalf("ebsync ended by itself:\n%s", p.output.String())
		case <-time.After(5 * time.Millisecond):
		}
	}
	return p
}

// kill stops the program at once, and returns what it has said.
func (p *program) kill() string {
	_ = p.cmd.Process.Kill()
	<-p.ended
	return p.output.String()
}

// freePort returns a port that nothing listens on, a different one each
// time. It counts up from 21000, below the ports the system hands out by
// itself (from 32768 on Linux, 49152 on Windows and macOS, by default): a
// port the system handed out could go to another test's connection before
// the program under test listens on it. The hub's tests, which run at the
// same time, count up from 24000.
func freePort(t *testing.T) int {
	t.Helper()
	ports.Lock()
	defer ports.Unlock()
	for ports.next < 3000 {
		p := 21000 + ports.next
		ports.next++
		if l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p)); err == nil {
			l.Close()
			return p
		}
	}
	t.Fatal("no free port from 21000 to 23999")
	return 0
}

var ports struct {
	sync.Mutex
	next int
}

// dataDir makes a data folder whose hub uses free ports and an unreachable
// Kobo store.
func dataDir(t *testing.T) (string, hub.Config) {
	t.Helper()
	data := filepath.Join(t.TempDir(), "data")
	cfg := hub.DefaultConfig()
	cfg.KoboFolder = filepath.Join(t.TempDir(), "Kobo folder")
	cfg.GatewayPort, cfg.UIPort = freePort(t), freePort(t)
	cfg.Upstream = "http://127.0.0.1:1"
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := hub.SaveConfig(data, cfg); err != nil {
		t.Fatal(err)
	}
	return data, cfg
}

func want(t *testing.T, what, out string, code, wantCode int, parts ...string) {
	t.Helper()
	if code != wantCode {
		t.Errorf("%s: exit code %d, want %d\n%s", what, code, wantCode, out)
		return
	}
	for _, p := range parts {
		if !strings.Contains(out, p) {
			t.Errorf("%s: output lacks %q:\n%s", what, p, out)
		}
	}
}

func TestVersionAndUsage(t *testing.T) {
	out, code := ebsync(t, nil, "--version")
	want(t, "--version", out, code, 0, "ebsync dev")
	out, code = ebsync(t, nil, "version")
	want(t, "version", out, code, 0, "ebsync dev")
	out, code = ebsync(t, nil, "frobnicate")
	want(t, "an unknown command", out, code, 2, `unknown command "frobnicate"`, "Usage: ebsync")
}

func TestLibraryCommands(t *testing.T) {
	data, _ := dataDir(t)
	dir := t.TempDir()
	book := filepath.Join(dir, "Harbour Lights.epub")
	epub := testbooks.EPUB(testbooks.Spec{Title: "Harbour Lights", Author: "Mara Ellison", Language: "en",
		UniqueID: "urn:uuid:00000000-0000-4000-8000-000000000501", Chapters: testbooks.Prose(501, 3, nil), Cover: true})
	broken := filepath.Join(dir, "broken.epub")
	if err := os.WriteFile(book, epub, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(broken, []byte("this is not a book"), 0o644); err != nil {
		t.Fatal(err)
	}

	out, code := ebsync(t, nil, "--data", data, "add", book)
	want(t, "add", out, code, 0, "added as")
	m := regexp.MustCompile(`added as (\S+) \(rev 1\)`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no book ID in %q", out)
	}
	id := m[1]
	out, code = ebsync(t, nil, "--data", data, "add", book)
	want(t, "adding the same file again", out, code, 0, "Already in your library.")
	out, code = ebsync(t, nil, "--data", data, "add", broken)
	want(t, "adding a broken file", out, code, 1, "1 file not added")

	out, code = ebsync(t, nil, "--data", data, "list")
	want(t, "list", out, code, 0, id, "Harbour Lights", "Mara Ellison", "kepub", "active")
	out, code = ebsync(t, nil, "--data", data, "show", id[:4])
	want(t, "show", out, code, 0, "Harbour Lights", "by Mara Ellison", "Revisions (newest first):", "rev 1")
	out, code = ebsync(t, nil, "--data", data, "rm", id)
	want(t, "rm", out, code, 0, `Moved "Harbour Lights" to the Trash`)
	out, code = ebsync(t, nil, "--data", data, "list")
	want(t, "list after rm", out, code, 0, "trashed")
	out, code = ebsync(t, nil, "--data", data, "restore", id)
	want(t, "restore", out, code, 0, `Restored "Harbour Lights"`)
	out, code = ebsync(t, nil, "--data", data, "rm", "nope")
	want(t, "rm of an unknown book", out, code, 1, `no book "nope"`)
}

// TestConvertCommand: convert writes a new book next to the old one. It never
// touches the file it reads, nor one it was not told to replace.
func TestConvertCommand(t *testing.T) {
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	write := func(name, data string) string {
		t.Helper()
		if err := os.WriteFile(path(name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
		return path(name)
	}
	holds := func(what, name, data string) {
		t.Helper()
		if b, err := os.ReadFile(path(name)); err != nil || string(b) != data {
			t.Errorf("%s: %s was changed or lost (%d bytes, %v)", what, name, len(b), err)
		}
	}
	isBook := func(what, name string) string {
		t.Helper()
		b, err := os.ReadFile(path(name))
		if err != nil || !strings.HasPrefix(string(b), "PK\x03\x04") {
			t.Fatalf("%s: %s is not a book (%d bytes, %v)", what, name, len(b), err)
		}
		return string(b)
	}
	book := string(testbooks.EPUB(testbooks.Spec{Title: "Harbour Lights", Author: "Mara Ellison", Language: "en",
		UniqueID: "urn:uuid:00000000-0000-4000-8000-000000000502", Chapters: testbooks.Prose(502, 3, nil)}))
	in := write("Harbour Lights.epub", book)

	out, code := ebsync(t, nil, "convert", in)
	want(t, "convert", out, code, 0, `"Harbour Lights" by Mara Ellison`, "Harbour Lights.kepub.epub")
	kepub := isBook("convert", "Harbour Lights.kepub.epub")
	holds("convert", "Harbour Lights.epub", book)

	// A Kobo book must not be written over itself.
	out, code = ebsync(t, nil, "convert", path("Harbour Lights.kepub.epub"))
	want(t, "converting a Kobo book", out, code, 0, "Harbour Lights.converted.kepub.epub")
	isBook("converting a Kobo book", "Harbour Lights.converted.kepub.epub")
	holds("converting a Kobo book", "Harbour Lights.kepub.epub", kepub)

	// A file that is already there stays, unless it is named.
	write("Harbour Lights.kepub.epub", "mine")
	out, code = ebsync(t, nil, "convert", in)
	want(t, "convert with a file in the way", out, code, 1, "already exists", "-o")
	holds("convert with a file in the way", "Harbour Lights.kepub.epub", "mine")
	out, code = ebsync(t, nil, "convert", "-o", path("Harbour Lights.kepub.epub"), in)
	want(t, "replacing a file by name", out, code, 0)
	isBook("replacing a file by name", "Harbour Lights.kepub.epub")

	// The file it reads is never the one it writes, whatever it is called.
	link := path("link.epub")
	if err := os.Link(in, link); err != nil {
		t.Logf("no hard links here: %v", err)
		link = in
	}
	for _, dest := range []string{in, link, dir + string(filepath.Separator) + "." + string(filepath.Separator) + "Harbour Lights.epub"} {
		out, code = ebsync(t, nil, "convert", "-o", dest, in)
		want(t, "convert onto "+dest, out, code, 1, "the book itself")
		holds("convert onto "+dest, "Harbour Lights.epub", book)
	}

	// Options may also follow the file.
	out, code = ebsync(t, nil, "convert", in, "--epub", "-o", path("plain.epub"))
	want(t, "options after the file", out, code, 0, "epub,")
	isBook("options after the file", "plain.epub")
	out, code = ebsync(t, nil, "convert", "--epub", in)
	want(t, "convert --epub", out, code, 0, "Harbour Lights.converted.epub")
	isBook("convert --epub", "Harbour Lights.converted.epub")

	// A book that cannot be converted, or written, leaves nothing behind.
	broken := write("broken.epub", "this is not a book")
	out, code = ebsync(t, nil, "convert", broken)
	want(t, "converting a broken book", out, code, 1, "FMT-005")
	out, code = ebsync(t, nil, "convert", "-o", filepath.Join(dir, "no such folder", "x.epub"), in)
	want(t, "convert into a folder that is not there", out, code, 1, "no such folder")
	for _, args := range [][]string{{}, {in, broken}, {"--epub"}} {
		out, code = ebsync(t, nil, append([]string{"convert"}, args...)...)
		want(t, fmt.Sprintf("convert %v", args), out, code, 1, "usage: ebsync convert")
	}

	var names []string
	left, _ := os.ReadDir(dir)
	for _, e := range left {
		if e.Name() != "link.epub" {
			names = append(names, e.Name())
		}
	}
	if got := strings.Join(names, ", "); got != "Harbour Lights.converted.epub, Harbour Lights.converted.kepub.epub, Harbour Lights.epub, Harbour Lights.kepub.epub, broken.epub, plain.epub" {
		t.Errorf("files left: %s", got)
	}
}

// TestConvertText: a text file whose encoding is not certain is converted
// once the user names the encoding.
func TestConvertText(t *testing.T) {
	in := filepath.Join(t.TempDir(), "Zima.txt")
	text := strings.Repeat("Za\xbf\xf3\xb3\xe6 g\xea\x9cl\xb9 ja\x9f\xf1. ", 40) // Polish, in windows-1250
	if err := os.WriteFile(in, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	out, code := ebsync(t, nil, "convert", in)
	want(t, "convert without an encoding", out, code, 1, "--encoding", "windows-1250")
	out, code = ebsync(t, nil, "convert", "--encoding", "windows-1250", in)
	want(t, "convert with an encoding", out, code, 0, "Zima.kepub.epub")
}

func TestPairCommands(t *testing.T) {
	data, cfg := dataDir(t)
	root := t.TempDir()
	if err := kobosim.MakeVolume(root, "N418000000042", "4.38.21908"); err != nil {
		t.Fatal(err)
	}
	vol, err := pairing.Open(root)
	if err != nil {
		t.Fatal(err)
	}

	out, code := ebsync(t, []string{"EBSYNC_ADDRESS=none"}, "--data", data, "pair", "--volume", root)
	want(t, "pair without a network address", out, code, 1, "give this computer's address with --ip")
	out, code = ebsync(t, nil, "--data", data, "pair", "--volume", filepath.Join(root, "nope"))
	want(t, "pair at a location without a Kobo", out, code, 1, "ebsync pair:")

	out, code = ebsync(t, nil, "--data", data, "pair", "--volume", root, "--ip", "192.168.1.20")
	want(t, "pair", out, code, 0, "Found Kobo", "N418000000042", fmt.Sprintf("Paired. The Kobo now syncs with http://192.168.1.20:%d/kobo/…", cfg.GatewayPort))
	conf, _ := os.ReadFile(vol.ConfPath())
	if ep, _ := pairing.GetKey(conf, pairing.Section, "api_endpoint"); !strings.HasPrefix(ep, fmt.Sprintf("http://192.168.1.20:%d/kobo/", cfg.GatewayPort)) {
		t.Errorf("api_endpoint after pairing: %q", ep)
	}
	out, code = ebsync(t, nil, "--data", data, "devices")
	want(t, "devices", out, code, 0, "N418000000042", "waiting for first Sync")
	out, code = ebsync(t, nil, "--data", data, "unpair", "--volume", root)
	want(t, "unpair", out, code, 0, "Restored the Kobo's sync settings from")
	if conf, _ := os.ReadFile(vol.ConfPath()); string(conf) != kobosim.StockConf {
		t.Errorf("unpair left:\n%q", conf)
	}

	newer := t.TempDir()
	if err := kobosim.MakeVolume(newer, "N418000000043", "5.2.10000"); err != nil {
		t.Fatal(err)
	}
	out, code = ebsync(t, nil, "--data", data, "pair", "--volume", newer)
	want(t, "pair on untested firmware", out, code, 1, "run again with --force")
	out, code = ebsync(t, nil, "--data", data, "pair", "--volume", newer, "--force")
	want(t, "forced pairing", out, code, 0, "Paired.")

	out, code = ebsync(t, nil, "--data", data, "doctor")
	// The unpaired Kobo no longer counts.
	want(t, "doctor", out, code, 0, "[ok  ] library at", "private network address(es): 192.168.1.20", "[ok  ] 1 paired Kobo\n")
}

// lines collects a running command's output and reports the first line
// that matches.
type lines struct {
	all  chan string
	text strings.Builder
}

func follow(r io.Reader) *lines {
	l := &lines{all: make(chan string, 10000)} // never blocks the program's output
	go func() {
		s := bufio.NewScanner(r)
		for s.Scan() {
			l.all <- s.Text()
		}
		close(l.all)
	}()
	return l
}

func (l *lines) waitFor(t *testing.T, re *regexp.Regexp) []string {
	t.Helper()
	deadline := time.After(20 * time.Second)
	for {
		select {
		case line, ok := <-l.all:
			if !ok {
				t.Fatalf("the program ended without printing %s:\n%s", re, l.text.String())
			}
			l.text.WriteString(line + "\n")
			if m := re.FindStringSubmatch(line); m != nil {
				return m
			}
		case <-deadline:
			t.Fatalf("no %s within 20s:\n%s", re, l.text.String())
		}
	}
}

func (l *lines) rest() string {
	for line := range l.all {
		l.text.WriteString(line + "\n")
	}
	return l.text.String()
}

// TestDoubleClick starts ebsync with no command, the way Windows starts a
// double-clicked program, then starts it again.
func TestDoubleClick(t *testing.T) {
	data, cfg := dataDir(t)
	first := command(nil, "--data", data)
	pr, pw := io.Pipe()
	first.Stdout, first.Stderr = pw, pw
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	// done closes when the program has exited; waitErr is how it ended.
	var waitErr error
	done := make(chan struct{})
	go func() {
		waitErr = first.Wait()
		pw.Close()
		close(done)
	}()
	t.Cleanup(func() {
		_ = first.Process.Kill()
		<-done
	})
	out := follow(pr)
	link := out.waitFor(t, regexp.MustCompile(`App:\s+(http://127\.0\.0\.1:\d+/\?k=\S+)`))[1]
	out.waitFor(t, regexp.MustCompile(`Kobo address:\s+http://192\.168\.1\.20:`+fmt.Sprint(cfg.GatewayPort)))
	// With no browser to open, it prints the link to open.
	out.waitFor(t, regexp.MustCompile(`Open this link in your browser: `+regexp.QuoteMeta(link)))

	// The link signs the browser in.
	noRedirect := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := noRedirect.Get(link)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || len(resp.Cookies()) == 0 {
		t.Fatalf("sign-in link: %s, cookies %v", resp.Status, resp.Cookies())
	}
	req, _ := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d/api/state", cfg.UIPort), nil)
	req.AddCookie(resp.Cookies()[0])
	resp, err = noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"version":"dev"`) {
		t.Errorf("state: %s %.200s", resp.Status, body)
	}
	// The Kobo's port answers too, so a browser on the Kobo can test the connection.
	if !hubAnswers(cfg.GatewayPort) || !hubAnswers(cfg.UIPort) {
		t.Error("the hub's pages do not answer")
	}

	// Started again, it opens the running app and exits.
	again, code := ebsync(t, nil, "--data", data)
	want(t, "a second start", again, code, 0, "ebook_sync is already running.", "Open this link in your browser: "+link)

	if runtime.GOOS == "windows" {
		return // no Ctrl+C to send; the cleanup stops it
	}
	if err := first.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("did not stop after Ctrl+C")
	}
	text := out.rest()
	if waitErr != nil {
		t.Errorf("after Ctrl+C: %v\n%s", waitErr, text)
	}
	if !strings.Contains(text, "ebook_sync stopped.") {
		t.Errorf("no goodbye:\n%s", text)
	}
	if b, err := os.ReadFile(filepath.Join(data, "ebsync.log")); err != nil || !strings.Contains(string(b), "listening") {
		t.Errorf("ebsync.log: %v %.300s", err, b)
	}
}

// damagedLibrary makes a library with a daily copy that has one book, adds a
// second book, and then damages the database.
func damagedLibrary(t *testing.T) (data string, later string) {
	t.Helper()
	data, _ = dataDir(t)
	add := func(title string, seed uint64) string {
		p := filepath.Join(t.TempDir(), title+".epub")
		if err := os.WriteFile(p, testbooks.EPUB(testbooks.Spec{Title: title, Author: "Mara Ellison", Language: "en",
			UniqueID: fmt.Sprintf("urn:uuid:00000000-0000-4000-8000-%012d", seed), Chapters: testbooks.Prose(seed, 3, nil)}), 0o644); err != nil {
			t.Fatal(err)
		}
		out, code := ebsync(t, nil, "--data", data, "add", p)
		want(t, "add", out, code, 0, "added as")
		return p
	}
	add("Before The Copy", 511)
	s, err := store.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Copy(time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC))
	s.Close()
	if err != nil {
		t.Fatal(err)
	}
	later = add("After The Copy", 512)
	db := filepath.Join(data, "library.db")
	b, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	clear(b[4096:20480])
	if err := os.WriteFile(db, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return data, later
}

// TestRecoverCommand: a damaged library says how to repair it, and works
// again after that.
func TestRecoverCommand(t *testing.T) {
	data, later := damagedLibrary(t)
	out, code := ebsync(t, nil, "--data", data, "list")
	want(t, "list", out, code, 1, "library.db, is damaged", "run ebsync recover")

	cfg, err := hub.LoadConfig(data)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", cfg.UIPort))
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		_ = http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "<title>ebook_sync</title>") }))
	}()
	out, code = ebsync(t, nil, "--data", data, "recover")
	want(t, "recover while the app runs", out, code, 1, "is running")
	l.Close()

	out, code = ebsync(t, nil, "--data", data, "recover")
	want(t, "recover", out, code, 0, "5 December 2026", "library-damaged-")
	out, code = ebsync(t, nil, "--data", data, "list")
	want(t, "list after it", out, code, 0, "Before The Copy")
	if strings.Contains(out, "After The Copy") {
		t.Errorf("a book from after the copy:\n%s", out)
	}
	out, code = ebsync(t, nil, "--data", data, "add", later)
	want(t, "adding the other book again", out, code, 0, "added as")
	out, code = ebsync(t, nil, "--data", data, "recover")
	want(t, "recover again", out, code, 1, "nothing was changed")

	cfg.GatewayPort = freePort(t)
	app := startServe(t, data, cfg, "--port", fmt.Sprint(cfg.GatewayPort), "--ui-port", fmt.Sprint(freePort(t)))
	out, code = ebsync(t, nil, "--data", data, "recover")
	want(t, "recover while the app runs on ports of its own", out, code, 1, "in use by another ebook_sync")
	app.kill()
	out, code = ebsync(t, nil, "--data", data, "recover")
	want(t, "recover after the app was killed", out, code, 1, "nothing was changed")
}

// TestRecoverWhenDoubleClicked: started without a command line, ebsync asks,
// and starts once the user agrees.
func TestRecoverWhenDoubleClicked(t *testing.T) {
	data, _ := damagedLibrary(t)
	ask := func(answer string) *exec.Cmd {
		cmd := command([]string{"EBSYNC_TEST_CONSOLE=1"}, "--data", data)
		cmd.Stdin = strings.NewReader(answer)
		return cmd
	}
	b, err := ask("\n\n").CombinedOutput()
	if err == nil || !strings.Contains(string(b), "is damaged") || !strings.Contains(string(b), "Type yes") {
		t.Fatalf("without a yes: %v\n%s", err, b)
	}
	if left, _ := filepath.Glob(filepath.Join(data, "library-damaged-*")); len(left) != 0 {
		t.Fatalf("changed without a yes: %q", left)
	}

	cmd := ask("yes\n")
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); pw.Close(); close(done) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
	out := follow(pr)
	out.waitFor(t, regexp.MustCompile(`as it was on 5 December 2026`))
	out.waitFor(t, regexp.MustCompile(`App:\s+http://127\.0\.0\.1:`))
}

// TestDoubleClickedTwice: whoever double-clicks the program once more, as
// nothing has happened yet, gets one app and no error.
func TestDoubleClickedTwice(t *testing.T) {
	for range 5 {
		data, cfg := dataDir(t)
		var programs [2]*exec.Cmd
		var said [2]output
		ended := make(chan int, 2)
		for i := range programs {
			programs[i] = command(nil, "--data", data)
			programs[i].Stdout, programs[i].Stderr = &said[i], &said[i]
			if err := programs[i].Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = programs[i].Process.Kill() })
			go func() { _ = programs[i].Wait(); ended <- i }()
		}
		select {
		case i := <-ended:
			out := said[i].String()
			want(t, "the one that ended", out, programs[i].ProcessState.ExitCode(), 0, "ebook_sync is already running.", "Open this link in your browser: http")
			_, link, _ := strings.Cut(strings.TrimSpace(out), "browser: ")
			c := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			if resp, err := c.Get(link); err != nil {
				t.Error(err)
			} else if resp.Body.Close(); resp.StatusCode != http.StatusSeeOther {
				t.Errorf("its link does not sign in: %s", resp.Status)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("both run:\n%s\n%s", said[0].String(), said[1].String())
		}
		if !hubAnswers(cfg.UIPort) {
			t.Error("the app does not answer")
		}
		for _, p := range programs {
			_ = p.Process.Kill()
		}
		<-ended
	}
}

// TestPortInUse starts ebsync while another program holds the app's port.
func TestPortInUse(t *testing.T) {
	data, cfg := dataDir(t)
	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", cfg.UIPort))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 5\r\nConnection: close\r\n\r\nhello")
			c.Close()
		}
	}()
	out, code := ebsync(t, nil, "--data", data)
	want(t, "a busy port", out, code, 1, "ebook_sync stopped:", fmt.Sprintf("port %d, which the app uses, is in use", cfg.UIPort), "ui_port")
}
