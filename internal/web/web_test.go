package web

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"mime"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/gateway"
	"github.com/JonathanJiWu/ebook_sync/internal/hub"
	"github.com/JonathanJiWu/ebook_sync/internal/kobosim"
	"github.com/JonathanJiWu/ebook_sync/internal/library"
	"github.com/JonathanJiWu/ebook_sync/internal/model"
	"github.com/JonathanJiWu/ebook_sync/internal/pairing"
	"github.com/JonathanJiWu/ebook_sync/internal/pipeline"
	"github.com/JonathanJiWu/ebook_sync/internal/store"
	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
	"github.com/JonathanJiWu/ebook_sync/internal/watch"
)

const (
	secret = "test-secret-test-secret-test-secret-0123"
	host   = "127.0.0.1:28766"
	origin = "http://" + host
)

func newServer(t *testing.T, mods ...func(*hub.Config)) *Server {
	t.Helper()
	dir := t.TempDir()
	cfg := hub.DefaultConfig()
	cfg.Upstream = "http://127.0.0.1:1"
	cfg.KoboFolder = filepath.Join(dir, "Kobo")
	for _, mod := range mods {
		mod(&cfg)
	}
	if err := hub.SaveConfig(dir, cfg); err != nil {
		t.Fatal(err)
	}
	h, err := hub.Open(dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	return New(h, secret, 28766)
}

// call sends a request; a "Host" entry in hdr replaces the loopback host.
func call(s http.Handler, method, target string, body []byte, hdr map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, bytes.NewReader(body))
	r.Host = host
	for k, v := range hdr {
		if k == "Host" {
			r.Host = v
		} else {
			r.Header.Set(k, v)
		}
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

var (
	signedIn = map[string]string{"Cookie": "ebsync=" + secret}
	posting  = map[string]string{"Cookie": "ebsync=" + secret, "X-EBS": "1", "Origin": origin}
)

func with(base map[string]string, kv ...string) map[string]string {
	out := map[string]string{}
	for k, v := range base {
		out[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		out[kv[i]] = kv[i+1]
	}
	return out
}

func TestAccessChecks(t *testing.T) {
	s := newServer(t)
	for _, c := range []struct {
		name, method, target string
		hdr                  map[string]string
		want                 int
	}{
		{"DNS rebinding", "GET", "/api/state", with(signedIn, "Host", "evil.example:28766"), 403},
		{"another port", "GET", "/api/state", with(signedIn, "Host", "127.0.0.1:9999"), 403},
		{"no cookie", "GET", "/api/state", nil, 401},
		{"wrong cookie", "GET", "/api/state", map[string]string{"Cookie": "ebsync=guess"}, 401},
		{"wrong login key", "GET", "/?k=guess", nil, 401},
		{"static without cookie", "GET", "/static/app.js", nil, 401},
		{"state", "GET", "/api/state", signedIn, 200},
		{"localhost name", "GET", "/api/state", with(signedIn, "Host", "localhost:28766"), 200},
		{"static", "GET", "/static/app.js", signedIn, 200},
		{"post without X-EBS", "POST", "/api/books", with(signedIn, "X-Filename", "a.epub"), 403},
		{"cross-site post", "POST", "/api/books", with(posting, "Origin", "http://evil.example"), 403},
		{"cross-port post", "POST", "/api/books", with(posting, "Origin", "http://127.0.0.1:9999"), 403},
		{"cross-site settings", "POST", "/api/settings", with(posting, "Origin", "http://evil.example"), 403},
		{"cross-site open", "POST", "/api/open", with(posting, "Origin", "http://evil.example"), 403},
		{"cross-site pair", "POST", "/api/pair", with(posting, "Origin", "http://evil.example"), 403},
		{"cross-site unpair", "POST", "/api/unpair", with(posting, "Origin", "http://evil.example"), 403},
		{"volumes without cookie", "GET", "/api/volumes", nil, 401},
		{"unknown action", "POST", "/api/books/x/explode", posting, 404},
	} {
		w := call(s, c.method, c.target, nil, c.hdr)
		if w.Code != c.want {
			t.Errorf("%s: %d, want %d (%s)", c.name, w.Code, c.want, strings.TrimSpace(w.Body.String()))
		}
		if w.Code != 403 || c.name == "post without X-EBS" {
			if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") {
				t.Errorf("%s: CSP %q", c.name, csp)
			}
		}
	}

	w := call(s, "GET", "/?k="+secret, nil, nil)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" {
		t.Fatalf("login: %d %q", w.Code, w.Header().Get("Location"))
	}
	var got *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == cookieName {
			got = c
		}
	}
	if got == nil || got.Value != secret || !got.HttpOnly || got.SameSite != http.SameSiteStrictMode {
		t.Errorf("login cookie = %+v", got)
	}
}

// TestPageHeaders: what the browser is told about the app's pages, on this
// computer and online.
func TestPageHeaders(t *testing.T) {
	online := newOnlineServer(t)
	get, _ := session(t, online)
	for name, s := range map[string]http.Handler{"local": newServer(t), "online": wrap(online, get)} {
		w := call(s, "GET", "/", nil, signedIn)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
		csp := w.Header().Get("Content-Security-Policy")
		for _, want := range []string{"default-src 'self'", "script-src 'self'", "style-src 'self'", "object-src 'none'", "base-uri 'none'", "form-action 'self'", "frame-ancestors 'none'"} {
			if !strings.Contains(csp, want) {
				t.Errorf("%s: the Content-Security-Policy lacks %s: %s", name, want, csp)
			}
		}
		for h, want := range map[string]string{"X-Content-Type-Options": "nosniff", "X-Frame-Options": "DENY", "Referrer-Policy": "no-referrer",
			"Cross-Origin-Resource-Policy": "same-origin", "Cross-Origin-Opener-Policy": "same-origin"} {
			if got := w.Header().Get(h); got != want {
				t.Errorf("%s: %s: %q, want %q", name, h, got, want)
			}
		}
	}
}

// TestFileTypes: Go asks Windows what kind of file a .js or a .css is, and other
// programs may have left something else there. The browser would then refuse the
// app's script and style.
func TestFileTypes(t *testing.T) {
	s := newServer(t)
	for name, want := range map[string]string{"app.js": "text/javascript; charset=utf-8", "app.css": "text/css; charset=utf-8", "icon.svg": "image/svg+xml", "icon-192.png": "image/png"} {
		ext := filepath.Ext(name)
		before := mime.TypeByExtension(ext)
		if err := mime.AddExtensionType(ext, "application/x-other"); err != nil {
			t.Fatal(err)
		}
		w := call(s, "GET", "/static/"+name, nil, signedIn)
		if err := mime.AddExtensionType(ext, before); err != nil {
			t.Fatal(err)
		}
		if got := w.Header().Get("Content-Type"); w.Code != http.StatusOK || got != want {
			t.Errorf("%s: %d %q, want %q", name, w.Code, got, want)
		}
	}
	if w := call(s, "GET", "/static/none.js", nil, signedIn); w.Code != http.StatusNotFound || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") {
		t.Errorf("a file that is not there: %d %v", w.Code, w.Header())
	}
}

// TestOwnFilesOfThisVersion: a browser that brings its tabs back after an update
// asks for the page again, but takes what the page names from its cache. So the
// script and the style of another version must have another address.
func TestOwnFilesOfThisVersion(t *testing.T) {
	names := regexp.MustCompile(`"(/static/app\.(?:js|css)[^"]*)"`)
	pages := map[string]*httptest.ResponseRecorder{
		"the app":          call(newServer(t), "GET", "/", nil, signedIn),
		"the sign-in page": at(newOnlineServer(t), "GET", "/", nil, nil),
	}
	for page, files := range map[string]int{"the app": 2, "the sign-in page": 1} {
		found := names.FindAllStringSubmatch(pages[page].Body.String(), -1)
		if len(found) != files {
			t.Fatalf("%s names %d of its files, want %d", page, len(found), files)
		}
		for _, f := range found {
			name, mark, _ := strings.Cut(f[1], "?v=")
			content, err := static.ReadFile(strings.TrimPrefix(name, "/"))
			if err != nil {
				t.Fatal(err)
			}
			if sum := fmt.Sprintf("%x", sha256.Sum256(content)); len(mark) < 12 || !strings.HasPrefix(sum, mark) {
				t.Errorf("%s names %q, whose mark is not from its content (%s)", page, f[1], sum)
			}
			for address, keep := range map[string]string{f[1]: "public, max-age=31536000, immutable", name: "no-cache", name + "?v=0123456789abcdef": "no-cache"} {
				w := call(newServer(t), "GET", address, nil, signedIn)
				if got := w.Header().Get("Cache-Control"); w.Code != http.StatusOK || got != keep || !bytes.Equal(w.Body.Bytes(), content) {
					t.Errorf("%s: %d with Cache-Control %q and %d bytes, want %q and %d", address, w.Code, got, w.Body.Len(), keep, len(content))
				}
			}
		}
	}
}

// TestEventStream: nothing on the way may hold the messages back. nginx,
// which many home servers have in front, does unless it is told not to.
func TestEventStream(t *testing.T) {
	s := newServer(t)
	srv := httptest.NewServer(s)
	defer srv.Close()
	port, _ := strconv.Atoi(srv.URL[strings.LastIndexByte(srv.URL, ':')+1:])
	s.Port = port
	req, _ := http.NewRequest("GET", srv.URL+"/api/events", nil)
	req.Header.Set("Cookie", signedIn["Cookie"])
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" || resp.Header.Get("X-Accel-Buffering") != "no" {
		t.Errorf("%s, %v", resp.Status, resp.Header)
	}
}

func TestUploadAndActions(t *testing.T) {
	s := newServer(t)
	title := `<img src=x onerror=alert(1)> Tales`
	data := testbooks.EPUB(testbooks.Spec{Title: title, Author: "Ada Writer", Language: "en",
		UniqueID: "urn:uuid:00000000-0000-4000-8000-000000000101", Chapters: testbooks.Prose(101, 3, nil), Cover: true})
	w := call(s, "POST", "/api/books", data, with(posting, "X-Filename", url.PathEscape("Tales (draft).epub")))
	var res library.IngestResult
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || w.Code != 200 || res.Outcome != library.OutcomePublished {
		t.Fatalf("upload: %d %s", w.Code, w.Body)
	}
	id := res.BookID

	state := func() stateView {
		t.Helper()
		w := call(s, "GET", "/api/state", nil, signedIn)
		if bytes.Contains(w.Body.Bytes(), []byte("<img")) {
			t.Error("the state JSON carries raw markup")
		}
		var v stateView
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	st := state()
	if len(st.Books) != 1 || st.Books[0].ID != id || st.Books[0].Cover == "" || st.Books[0].Format != "kepub" {
		t.Fatalf("books = %+v", st.Books)
	}
	// The keys app.js reads. Decoding into the Go structs again would not
	// notice a struct without JSON tags, so look at the raw JSON.
	var raw map[string]any
	if err := json.Unmarshal(call(s, "GET", "/api/state", nil, signedIn).Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	for list, keys := range map[string][]string{
		"books":  {"id", "title", "authors", "rev", "format", "size", "cover", "status", "devices", "push_policy", "renderer_pref"},
		"events": {"at", "kind", "detail"},
		"intake": {"id", "filename", "outcome", "reason", "message"},
	} {
		items, _ := raw[list].([]any)
		if len(items) == 0 {
			t.Errorf("state.%s is empty", list)
			continue
		}
		obj, _ := items[0].(map[string]any)
		for _, k := range keys {
			if _, ok := obj[k]; !ok {
				t.Errorf("state.%s[0] has no %q: %v", list, k, obj)
			}
		}
	}
	for _, list := range []string{"trash", "missing", "devices"} {
		if _, ok := raw[list].([]any); !ok {
			t.Errorf("state.%s = %v, want a list", list, raw[list])
		}
	}
	if w := call(s, "GET", st.Books[0].Cover, nil, signedIn); w.Code != 200 || w.Header().Get("Content-Type") != "image/jpeg" {
		t.Errorf("cover: %d", w.Code)
	}
	w = call(s, "GET", "/api/books/"+id+"/file", nil, signedIn)
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment;") || !bytes.HasPrefix(w.Body.Bytes(), []byte("PK")) {
		t.Errorf("download: %d %q", w.Code, w.Header().Get("Content-Disposition"))
	}
	// A damaged file is repaired before the user gets it.
	b, err := s.H.L.Book(nil, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.H.S.Blobs.Path(b.Rec.Artifact.SHA256), []byte("PK, once"), 0o600); err != nil {
		t.Fatal(err)
	}
	if again := call(s, "GET", "/api/books/"+id+"/file", nil, signedIn); again.Code != 200 || !bytes.Equal(again.Body.Bytes(), w.Body.Bytes()) {
		t.Errorf("download of a damaged file: %d, %d bytes, want %d", again.Code, again.Body.Len(), w.Body.Len())
	}

	newTitle := "Tales, Revised"
	body, _ := json.Marshal(map[string]any{"title": newTitle})
	if w := call(s, "POST", "/api/books/"+id+"/metadata", body, posting); w.Code != 200 {
		t.Fatalf("metadata edit: %d %s", w.Code, w.Body)
	}
	w = call(s, "GET", "/api/books/"+id, nil, signedIn)
	var detail struct {
		Book      bookView       `json:"book"`
		Revisions []revisionView `json:"revisions"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Book.Title != newTitle || len(detail.Revisions) != 2 || detail.Revisions[0].Rev != 2 {
		t.Fatalf("after the edit: %+v, %d revisions", detail.Book, len(detail.Revisions))
	}

	body, _ = json.Marshal(map[string]any{"rev": 1})
	if w := call(s, "POST", "/api/books/"+id+"/rollback", body, posting); w.Code != 200 {
		t.Fatalf("rollback: %d %s", w.Code, w.Body)
	}
	if st := state(); st.Books[0].Rev != 3 || st.Books[0].Title == newTitle {
		t.Errorf("after rollback: rev %d %q", st.Books[0].Rev, st.Books[0].Title)
	}

	// The choices for updates, and how each shows.
	for _, c := range []struct{ action, body, want string }{
		{"decision", `{"decision":"hold"}`, "defer_if_reading manual auto kepub"},
		{"decision", `{"decision":"release"}`, "defer_if_reading  auto kepub"},
		{"policy", `{"policy":"immediate"}`, "immediate  auto kepub"},
		{"renderer", `{"renderer":"epub"}`, "immediate  epub epub"},
		{"renderer", `{"renderer":"auto"}`, "immediate  auto kepub"},
	} {
		w := call(s, "POST", "/api/books/"+id+"/"+c.action, []byte(c.body), posting)
		b := state().Books[0]
		if got := strings.Join([]string{b.PushPolicy, b.UserHold, b.Renderer, b.Format}, " "); w.Code != 200 || got != c.want {
			t.Errorf("%s %s: %d %s: %q, want %q", c.action, c.body, w.Code, w.Body, got, c.want)
		}
	}
	for _, c := range [][2]string{{"decision", `{"decision":"maybe"}`}, {"policy", `{"policy":"maybe"}`}, {"renderer", `{"renderer":"maybe"}`}, {"policy", `{`}} {
		if w := call(s, "POST", "/api/books/"+id+"/"+c[0], []byte(c[1]), posting); w.Code != 400 {
			t.Errorf("%s %s: %d %s", c[0], c[1], w.Code, w.Body)
		}
	}

	if w := call(s, "POST", "/api/books/"+id+"/trash", nil, posting); w.Code != 200 {
		t.Fatalf("trash: %d %s", w.Code, w.Body)
	}
	// Also when the library was changed once while the computer's clock was ahead.
	for _, stored := range []string{"restorable_until", "'2099-01-01T00:00:00Z'"} {
		if _, err := s.H.S.DB.Exec(`UPDATE books SET restorable_until = ` + stored); err != nil {
			t.Fatal(err)
		}
		st := state()
		if len(st.Books) != 0 || len(st.Trash) != 1 {
			t.Fatalf("after trash: %d books, trash %+v", len(st.Books), st.Trash)
		}
		until, err := time.Parse(time.RFC3339, st.Trash[0].Restorable)
		if left := time.Until(until); err != nil || left > library.TrashDays*24*time.Hour || left < library.TrashDays*24*time.Hour-time.Minute {
			t.Errorf("the Trash gives the book back until %q", st.Trash[0].Restorable)
		}
	}
	s.H.L.Now = func() time.Time { return time.Now().AddDate(0, 0, library.TrashDays+1) }
	if st := state(); len(st.Trash) != 0 {
		t.Errorf("the Trash offers a book that cannot be restored any more: %+v", st.Trash)
	}
	s.H.L.Now = time.Now
	if w := call(s, "POST", "/api/books/"+id+"/restore", nil, posting); w.Code != 200 {
		t.Fatalf("restore: %d %s", w.Code, w.Body)
	}
	if st := state(); len(st.Books) != 1 || len(st.Trash) != 0 {
		t.Errorf("after restore: %d books, %d in trash", len(st.Books), len(st.Trash))
	}
	if w := call(s, "POST", "/api/books/nope/trash", nil, posting); w.Code != 404 {
		t.Errorf("trash of an unknown book: %d", w.Code)
	}
}

// TestStateOfLargeLibrary: the app looks at everything again after each change.
// It read the records of all books each time, twice or more, and the list of
// the books once more for each Kobo, so that a large library kept the computer
// busy. What it keeps instead must be up to date, also when another program
// changed the book.
func TestStateOfLargeLibrary(t *testing.T) {
	s := newServer(t)
	res, err := s.H.L.Ingest(library.IngestRequest{Filename: "harbor.epub", Data: testbooks.EPUB(testbooks.Spec{Title: "The Quiet Harbor", Author: "Ada Writer",
		Language: "en", UniqueID: "urn:uuid:00000000-0000-4000-8000-000000000103", Chapters: testbooks.Prose(103, 8, nil), Cover: true})})
	if err != nil {
		t.Fatal(err)
	}
	const books = 500
	if err := testbooks.Copies(s.H.S.DB, res.BookID, books-1); err != nil {
		t.Fatal(err)
	}
	pair := func(name string) {
		t.Helper()
		dev, _, err := gateway.NewDevice(s.H.S.DB, time.Now(), name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.H.S.DB.Exec(`INSERT INTO device_books(device_id, book_id, state, delivered_rev, delivered_content_rev, delivered_metadata_rev, download_state, downloaded_content_rev)
			SELECT ?, book_id, 'acked', 1, 1, 1, 'complete', 1 FROM books`, dev); err != nil {
			t.Fatal(err)
		}
	}
	pair("Libra 2")
	book := func() bookView {
		t.Helper()
		var st stateView
		if err := json.Unmarshal(call(s, "GET", "/api/state", nil, signedIn).Body.Bytes(), &st); err != nil || len(st.Books) != books {
			t.Fatal(len(st.Books), err)
		}
		for _, b := range st.Books {
			if b.ID == res.BookID {
				return b
			}
		}
		t.Fatal("the book is gone")
		return bookView{}
	}
	before := book()
	if before.Title != "The Quiet Harbor" || before.Authors != "Ada Writer" || before.Cover == "" || len(before.Devices) != 1 || before.Devices[0].State != "downloaded" {
		t.Errorf("%+v", before)
	}
	look := func() float64 {
		return testing.AllocsPerRun(2, func() {
			if w := call(s, "GET", "/api/state", nil, signedIn); w.Code != http.StatusOK {
				t.Fatal(w.Code)
			}
		})
	}
	n := look()
	if n > 150*books {
		t.Errorf("looking again takes %.0f allocations for each book", n/books)
	}
	pair("Clara")
	pair("Sage")
	if more := (look() - n) / 2; more > 20*books {
		t.Errorf("looking again takes %.0f allocations more for each book with each further Kobo", more/books)
	}

	st, err := store.Open(s.H.Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	title := "The Loud Harbor"
	if _, err := library.New(st).EditMetadata(res.BookID, library.MetadataPatch{Title: &title}); err != nil {
		t.Fatal(err)
	}
	if after := book(); after.Title != title || after.Rev != 2 || after.Cover != before.Cover {
		t.Errorf("after another program changed the title: %+v", after)
	}
}

// TestOlderConverter: the app learns that a book was converted by an older
// ebook_sync, to offer to convert it again.
func TestOlderConverter(t *testing.T) {
	s := newServer(t)
	res, err := s.H.L.Ingest(library.IngestRequest{Filename: "a.epub", Data: testbooks.EPUB(testbooks.Spec{Title: "Harbor", Author: "Ada", Language: "en", UniqueID: "urn:harbor", Chapters: testbooks.Prose(1, 2, nil)})})
	if err != nil {
		t.Fatal(err)
	}
	for version, older := range map[string]string{pipeline.Version: "false", "0.1.0": "true"} {
		if _, err := s.H.S.DB.Exec(`UPDATE revisions SET record_json = json_set(record_json, '$.pipeline.version', ?)`, version); err != nil {
			t.Fatal(err)
		}
		if got := call(s, "GET", "/api/books/"+res.BookID, nil, signedIn).Body.String(); !strings.Contains(got, `"older_converter":`+older) {
			t.Errorf("converted by %s: %s", version, got)
		}
	}
}

// TestUploadMemory: a book being uploaded is held in memory once.
func TestUploadMemory(t *testing.T) {
	s := newServer(t)
	const size = 80 << 20
	r := httptest.NewRequest("POST", "/api/books", io.LimitReader(zeros{}, size))
	r.Host, r.ContentLength = host, size
	for k, v := range with(posting, "X-Filename", "zeros.epub") {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	mb := testbooks.PeakMB(func() { s.ServeHTTP(w, r) })
	if w.Code != 200 || !strings.Contains(w.Body.String(), "FMT-005") {
		t.Errorf("answer %d %s", w.Code, w.Body)
	}
	if mb > 100 {
		t.Errorf("uploading 80 MB took %d MB", mb)
	}
}

// TestUploadTooLarge: a file that is too large is not kept in memory, and the
// one who sends it learns why it is refused.
func TestUploadTooLarge(t *testing.T) {
	s := newServer(t)
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	before := debug.SetMemoryLimit(200 << 20) // takes 50 MB
	t.Cleanup(func() { debug.SetMemoryLimit(before) })
	for name, c := range map[string]struct {
		target       string
		size, status int
		want         string
		memory       int
	}{
		"a book":  {"/api/books", 90 << 20, http.StatusBadRequest, "larger than 50 MB", 10},
		"a cover": {"/api/books/" + store.NewUUID() + "/cover", 60 << 20, http.StatusRequestEntityTooLarge, "This picture is larger than 20 MB.", 80},
	} {
		t.Run(name, func(t *testing.T) {
			conn, err := net.Dial("tcp", srv.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: %s\r\nContent-Length: %d\r\nX-Filename: zeros.epub\r\n", c.target, host, c.size)
			for k, v := range posting {
				fmt.Fprintf(conn, "%s: %s\r\n", k, v)
			}
			fmt.Fprint(conn, "\r\n")
			mb := testbooks.PeakMB(func() { _, err = io.Copy(conn, io.LimitReader(zeros{}, int64(c.size))) })
			if err != nil {
				t.Fatalf("the connection was closed while the file was being sent: %v", err)
			}
			res, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			if b, _ := io.ReadAll(res.Body); res.StatusCode != c.status || !strings.Contains(string(b), c.want) {
				t.Errorf("answer %d %s", res.StatusCode, b)
			}
			if mb > c.memory {
				t.Errorf("refusing a file took %d MB", mb)
			}
		})
	}
}

// TestFullDisk: the app says in plain words that the disk is full, and before
// that how little room there is.
func TestFullDisk(t *testing.T) {
	s := newServer(t)
	db := s.H.S.DB
	db.SetMaxOpenConns(1)
	room := func(pages int) {
		t.Helper()
		if _, err := db.Exec(fmt.Sprintf(`PRAGMA max_page_count = %d`, pages)); err != nil {
			t.Fatal(err)
		}
	}
	add := func() *httptest.ResponseRecorder {
		data := testbooks.EPUB(testbooks.Spec{Title: "Plain", Author: "Ada", Language: "en", UniqueID: "urn:plain", Chapters: testbooks.Prose(1, 1, nil)})
		return call(s, "POST", "/api/books", data, with(posting, "X-Filename", "plain.epub"))
	}
	room(1) // no more than there is
	w := add()
	if w.Code != 200 || !strings.Contains(w.Body.String(), "The book could not be published: the disk is full.") {
		t.Errorf("when there is room to note it: %d %s", w.Code, w.Body)
	}
	for i := 0; w.Code == 200 && i < 100; i++ {
		w = add()
	}
	if got := errorOf(t, w); w.Code != http.StatusInsufficientStorage || got != "The disk with your library is full. Make some room on it, then try again." {
		t.Errorf("adding a book: %d %q", w.Code, got)
	}
	room(1 << 30)
	if w = add(); w.Code != 200 || !strings.Contains(w.Body.String(), `"outcome":"published"`) {
		t.Errorf("once there is room: %d %s", w.Code, w.Body)
	}

	if mb := stateOf(t, s).DiskLeftMB; mb != nil {
		t.Errorf("a warning with %d MB left", *mb)
	}
	before := littleRoom
	t.Cleanup(func() { littleRoom = before })
	littleRoom = math.MaxInt64
	if mb := stateOf(t, s).DiskLeftMB; mb == nil || *mb < 1 {
		t.Errorf("no warning when there is little room: %v", mb)
	}
}

// TestInUse: the app says in plain words that another program does not let go
// of the library.
func TestInUse(t *testing.T) {
	s := newServer(t)
	data := testbooks.EPUB(testbooks.Spec{Title: "Plain", Author: "Ada", Language: "en", UniqueID: "urn:plain", Chapters: testbooks.Prose(1, 1, nil)})
	var added library.IngestResult
	if w := call(s, "POST", "/api/books", data, with(posting, "X-Filename", "plain.epub")); json.Unmarshal(w.Body.Bytes(), &added) != nil || added.BookID == "" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	s.H.S.DB.SetMaxOpenConns(1)
	if _, err := s.H.S.DB.Exec(`PRAGMA busy_timeout = 1`); err != nil { // instead of a minute
		t.Fatal(err)
	}
	other, err := store.Open(s.H.Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	remove := func() *httptest.ResponseRecorder {
		return postJSON(s, "/api/books/"+added.BookID+"/trash", map[string]bool{"confirm": true})
	}
	err = other.Tx(context.Background(), func(*sql.Tx) error {
		if w := remove(); w.Code != http.StatusServiceUnavailable || errorOf(t, w) != "Another program is using the library. Try again when it is done." {
			t.Errorf("deleting a book: %d %s", w.Code, w.Body)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if w := remove(); w.Code != 200 {
		t.Errorf("once it is done: %d %s", w.Code, w.Body)
	}
}

// zeros is a file of zero bytes that never ends.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// TestLargeCover: a picture that is too large is not taken for a damaged one.
func TestLargeCover(t *testing.T) {
	s := newServer(t)
	data := testbooks.EPUB(testbooks.Spec{Title: "Plain", Author: "Ada", Language: "en", UniqueID: "urn:plain", Chapters: testbooks.Prose(1, 1, nil)})
	w := call(s, "POST", "/api/books", data, with(posting, "X-Filename", "plain.epub"))
	var added library.IngestResult
	if err := json.Unmarshal(w.Body.Bytes(), &added); err != nil || added.BookID == "" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	w = call(s, "POST", "/api/books/"+added.BookID+"/cover", make([]byte, 20<<20+1), posting)
	if got := errorOf(t, w); w.Code != http.StatusRequestEntityTooLarge || got != "This picture is larger than 20 MB. Choose a smaller one." {
		t.Errorf("%d %q", w.Code, got)
	}
	w = call(s, "POST", "/api/books/"+added.BookID+"/cover", make([]byte, 20<<20), posting)
	if got := errorOf(t, w); w.Code != http.StatusBadRequest || strings.Contains(got, "larger") {
		t.Errorf("a file of 20 MB that is no picture: %d %q", w.Code, got)
	}
}

func postJSON(s http.Handler, target string, body any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	return call(s, "POST", target, b, posting)
}

// errorOf returns the "error" of a JSON error answer.
func errorOf(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var e map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil {
		t.Fatalf("not JSON: %s", w.Body)
	}
	msg, _ := e["error"].(string)
	return msg
}

func TestSettingsEndpoint(t *testing.T) {
	s := newServer(t)
	folder := filepath.Join(t.TempDir(), "Kobo Books")
	w := postJSON(s, "/api/settings", hub.Settings{KoboFolder: folder, NewBookCap: 7})
	var got hub.Settings
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.KoboFolder != folder || got.NewBookCap != 7 {
		t.Fatalf("settings: %d %s", w.Code, w.Body)
	}
	if fi, err := os.Stat(folder); err != nil || !fi.IsDir() {
		t.Errorf("the new Kobo folder was not made: %v", err)
	}
	if cfg, err := hub.LoadConfig(s.H.Dir); err != nil || cfg.KoboFolder != folder || cfg.NewBookCap != 7 {
		t.Errorf("config.json after the change: %+v %v", cfg, err)
	}

	for name, body := range map[string][]byte{
		"cap of 0":        mustJSON(hub.Settings{KoboFolder: folder, NewBookCap: 0}),
		"cap too high":    mustJSON(hub.Settings{KoboFolder: folder, NewBookCap: hub.MaxNewBookCap + 1}),
		"relative folder": mustJSON(hub.Settings{KoboFolder: "Books", NewBookCap: 5}),
		"data folder":     mustJSON(hub.Settings{KoboFolder: filepath.Join(s.H.Dir, "books"), NewBookCap: 5}),
		"not JSON":        []byte("kobo_folder=/tmp"),
	} {
		w := call(s, "POST", "/api/settings", body, posting)
		if w.Code != 400 || errorOf(t, w) == "" {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}

	// The state shows what the app reads, and refused changes left nothing behind.
	var raw map[string]any
	if err := json.Unmarshal(call(s, "GET", "/api/state", nil, signedIn).Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"version", "platform", "data_dir", "addresses", "settings", "watching", "trash_days", "limits", "folder", "ports"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("state has no %q", k)
		}
	}
	var st stateView
	if err := json.Unmarshal(call(s, "GET", "/api/state", nil, signedIn).Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.Settings != got || st.Folder != folder || st.DataDir != s.H.Dir || st.Limits.MaxNewBookCap != hub.MaxNewBookCap {
		t.Errorf("state after the change: settings %+v, folder %q, data %q, limits %+v", st.Settings, st.Folder, st.DataDir, st.Limits)
	}
	before := debug.SetMemoryLimit(400 << 20) // a server with little memory
	small := call(s, "GET", "/api/state", nil, signedIn).Body.String()
	debug.SetMemoryLimit(before)
	if st.Limits.MaxUploadMB != pipeline.MaxSourceBytes>>20 || !strings.Contains(small, `"max_upload_mb":100`) {
		t.Errorf("largest upload: %d MB, and with little memory: %s", st.Limits.MaxUploadMB, small)
	}
	if st.Version != "dev" || st.TrashDays != library.TrashDays {
		t.Errorf("state: version %q, trash days %d", st.Version, st.TrashDays)
	}
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func TestOpenFolder(t *testing.T) {
	s := newServer(t)
	var opened []string
	s.OpenFolder = func(dir string) error {
		opened = append(opened, dir)
		return nil
	}
	for what, want := range map[string]string{"kobo_folder": s.H.Config().KoboFolder, "data": s.H.Dir} {
		w := postJSON(s, "/api/open", map[string]string{"what": what})
		var got map[string]string
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got["path"] != want {
			t.Errorf("open %s: %d %s", what, w.Code, w.Body)
		}
		if len(opened) == 0 || opened[len(opened)-1] != want {
			t.Errorf("open %s opened %v, want %s", what, opened, want)
		}
	}
	// It names folders; it never takes a path from the page.
	n := len(opened)
	for _, what := range []string{"", "..", "/", `C:\Windows`, "settings"} {
		if w := postJSON(s, "/api/open", map[string]string{"what": what}); w.Code != 400 {
			t.Errorf("open %q: %d", what, w.Code)
		}
	}
	if w := postJSON(s, "/api/open", map[string]string{"what": "data", "path": "/etc"}); w.Code != 200 || opened[len(opened)-1] != s.H.Dir {
		t.Errorf("a path in the request was used: %d %v", w.Code, opened)
	}
	if len(opened) != n+1 {
		t.Errorf("refused requests opened %v", opened[n:])
	}
	// When the computer cannot open it, the answer carries the path to show instead.
	s.OpenFolder = func(string) error { return errors.New("no file manager") }
	w := postJSON(s, "/api/open", map[string]string{"what": "data"})
	var got map[string]string
	if w.Code != 400 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got["path"] != s.H.Dir || got["error"] == "" {
		t.Errorf("a failed open: %d %s", w.Code, w.Body)
	}
}

type volumesAnswer struct {
	Volumes []struct {
		Pairing  string `json:"pairing"`
		DeviceID string `json:"device_id"`
		Tested   bool   `json:"tested"`
		Verified bool   `json:"verified"`
	} `json:"volumes"`
	Addresses []string `json:"addresses"`
}

func TestPairingEndpoints(t *testing.T) {
	t.Setenv("EBSYNC_ADDRESS", "192.168.1.20")
	s := newServer(t)
	root := t.TempDir()
	if err := kobosim.MakeVolume(root, "N418000000042", "4.38.21908"); err != nil {
		t.Fatal(err)
	}
	vol, err := pairing.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	look := func(path string) volumesAnswer {
		t.Helper()
		w := call(s, "GET", "/api/volumes?path="+url.QueryEscape(path), nil, signedIn)
		var v volumesAnswer
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &v) != nil || len(v.Volumes) != 1 {
			t.Fatalf("volumes at %s: %d %s", path, w.Code, w.Body)
		}
		return v
	}

	// A typed location may come with the quotes Windows adds to copied paths.
	v := look(` "` + root + `" `)
	if got := v.Volumes[0]; got.Pairing != "store" || !got.Tested || !got.Verified {
		t.Errorf("a stock Libra 2: %+v", got)
	}
	if len(v.Addresses) != 1 || v.Addresses[0] != "192.168.1.20" {
		t.Errorf("addresses %v", v.Addresses)
	}
	w := call(s, "GET", "/api/volumes?path="+url.QueryEscape(filepath.Join(root, "nope")), nil, signedIn)
	if w.Code != 400 || !strings.Contains(errorOf(t, w), "no Kobo found at") {
		t.Errorf("a location without a Kobo: %d %s", w.Code, w.Body)
	}
	if w := postJSON(s, "/api/pair", map[string]any{"volume": " "}); w.Code != 400 || !strings.Contains(errorOf(t, w), "choose a Kobo") {
		t.Errorf("pair without a Kobo: %d %s", w.Code, w.Body)
	}

	// Pairing with no address given uses this computer's address.
	w = postJSON(s, "/api/pair", map[string]any{"volume": root})
	var out hub.PairOutcome
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		t.Fatalf("pair: %d %s", w.Code, w.Body)
	}
	if !strings.HasPrefix(out.Endpoint, "http://192.168.1.20:") || !strings.HasSuffix(out.Endpoint, "/kobo/…") {
		t.Errorf("endpoint %q", out.Endpoint)
	}
	if got := look(root).Volumes[0]; got.Pairing != "this" || got.DeviceID != out.DeviceID {
		t.Errorf("after pairing: %+v, want this %s", got, out.DeviceID)
	}
	if st := stateOf(t, s); len(st.Devices) != 1 || st.Devices[0].ID != out.DeviceID {
		t.Fatalf("devices after pairing: %+v", st.Devices)
	}

	// The app warns when this computer no longer has the address the Kobo
	// was given, as after the router hands out a new one.
	if d := stateOf(t, s).Devices[0]; d.Host != "192.168.1.20" || !d.AddressOK {
		t.Errorf("after pairing: host %q, address_ok %v", d.Host, d.AddressOK)
	}
	t.Setenv("EBSYNC_ADDRESS", "192.168.1.30")
	if d := stateOf(t, s).Devices[0]; d.AddressOK {
		t.Errorf("address_ok after the address changed to 192.168.1.30: %+v", d)
	}
	t.Setenv("EBSYNC_ADDRESS", "192.168.1.20")

	// A Kobo whose first Sync stopped because this computer could not reach
	// the store is shown as waiting for the store, until a Sync gets through.
	if d := stateOf(t, s).Devices[0]; d.StoreWait {
		t.Errorf("store_wait before any Sync: %+v", d)
	}
	s.H.L.Event(out.DeviceID, "", "store_unreachable", "test")
	if d := stateOf(t, s).Devices[0]; !d.StoreWait {
		t.Errorf("no store_wait after the store was unreachable: %+v", d)
	}
	if _, err := s.H.S.DB.Exec(`UPDATE devices SET last_sync_at = '2026-12-01T12:00:00Z' WHERE device_id = ?`, out.DeviceID); err != nil {
		t.Fatal(err)
	}
	if d := stateOf(t, s).Devices[0]; d.StoreWait {
		t.Errorf("store_wait after a Sync got through: %+v", d)
	}

	w = postJSON(s, "/api/unpair", map[string]any{"volume": root})
	var un map[string]string
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &un) != nil || un["endpoint"] != pairing.StoreEndpoint ||
		un["restored_from"] == "" || strings.ContainsAny(un["restored_from"], `/\`) {
		t.Errorf("unpair: %d %s", w.Code, w.Body)
	}
	if conf, _ := os.ReadFile(vol.ConfPath()); string(conf) != kobosim.StockConf {
		t.Errorf("unpair left:\n%q", conf)
	}
	if got := look(root).Volumes[0]; got.Pairing != "store" {
		t.Errorf("after unpairing: %+v", got)
	}

	// Firmware no one has tested needs a second, explicit yes.
	newer := t.TempDir()
	if err := kobosim.MakeVolume(newer, "N418000000043", "5.2.10000"); err != nil {
		t.Fatal(err)
	}
	if got := look(newer).Volumes[0]; got.Verified {
		t.Errorf("firmware 5 reported as verified: %+v", got)
	}
	w = postJSON(s, "/api/pair", map[string]any{"volume": newer})
	var refused map[string]any
	if w.Code != 409 || json.Unmarshal(w.Body.Bytes(), &refused) != nil || refused["needs_force"] != true {
		t.Errorf("unverified firmware: %d %s", w.Code, w.Body)
	}
	if w := postJSON(s, "/api/pair", map[string]any{"volume": newer, "force": true}); w.Code != 200 {
		t.Errorf("forced pairing: %d %s", w.Code, w.Body)
	}
}

func stateOf(t *testing.T, s http.Handler) stateView {
	t.Helper()
	var st stateView
	if err := json.Unmarshal(call(s, "GET", "/api/state", nil, signedIn).Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	return st
}

// TestFolderNotices: the app lists files in the Kobo folder that could not be
// added, and books whose files are gone, until the user has seen them.
func TestFolderNotices(t *testing.T) {
	s := newServer(t)
	folder := s.H.Config().KoboFolder
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	w := watch.New(s.H.L, folder, nil)
	w.Stable, w.GoneFor = 10*time.Millisecond, 10*time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); w.Run(ctx) }()
	defer func() { cancel(); <-done }()

	put := func(name string, data []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(folder, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	until := func(what string, ok func(stateView) bool) stateView {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			v := stateOf(t, s)
			if ok(v) {
				return v
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: not within 20 seconds; refused %+v, missing %+v", what, v.Refused, v.Missing)
			}
		}
	}
	post := func(path, body string) {
		t.Helper()
		if w := call(s, "POST", path, []byte(body), posting); w.Code != 200 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
	}

	const refused = 120
	for i := range refused {
		put(fmt.Sprintf("paper %03d.pdf", i), []byte("%PDF-1.7"))
	}
	v := until("the refused files", func(v stateView) bool { return v.RefusedCount == refused })
	if len(v.Refused) != 100 || v.Refused[0].Filename != "paper 119.pdf" || !strings.Contains(v.Refused[0].Message, "PDF") {
		t.Errorf("%d refused files in the list, the first %+v", len(v.Refused), v.Refused[0])
	}
	put("later.pdf", []byte("%PDF-1.7"))
	until("a later file", func(v stateView) bool { return v.RefusedCount == refused+1 })
	post("/api/refused/dismiss", fmt.Sprintf(`{"id": %d}`, v.Refused[0].ID))
	if v := stateOf(t, s); len(v.Refused) != 1 || v.RefusedCount != 1 || v.Refused[0].Filename != "later.pdf" {
		t.Errorf("after dismissing the files in the list: %+v", v.Refused)
	}

	for i := range 3 {
		put(fmt.Sprintf("%d.epub", i), testbooks.EPUB(testbooks.Spec{Title: fmt.Sprintf("Harbor %d", i), Author: "Ada Writer", Language: "en",
			UniqueID: fmt.Sprintf("urn:uuid:00000000-0000-4000-8000-00000000000%d", i), Chapters: testbooks.Prose(uint64(i), 3, nil)}))
	}
	until("the books", func(v stateView) bool { return len(v.Books) == 3 })
	for i := range 3 {
		if err := os.Remove(filepath.Join(folder, fmt.Sprintf("%d.epub", i))); err != nil {
			t.Fatal(err)
		}
	}
	v = until("the files that are gone", func(v stateView) bool { return len(v.Missing) == 3 })
	paths, err := json.Marshal(map[string][]string{"paths": {v.Missing[0].Path, v.Missing[1].Path}})
	if err != nil {
		t.Fatal(err)
	}
	post("/api/missing/forget", string(paths))
	left := stateOf(t, s).Missing
	if len(left) != 1 || left[0].Path != v.Missing[2].Path {
		t.Errorf("after keeping two books: %+v", left)
	}
	if n := len(stateOf(t, s).Books); n != 3 {
		t.Errorf("%d books, want 3", n)
	}
}

// brokenOff is a connection that breaks off after n bytes.
type brokenOff struct {
	*httptest.ResponseRecorder
	n int
}

func (b *brokenOff) Write(p []byte) (int, error) {
	k, _ := b.ResponseRecorder.Write(p[:min(len(p), b.n)])
	b.n -= k
	if k < len(p) {
		return k, errors.New("connection reset")
	}
	return k, nil
}

// TestWhereABookIs: the library and the page of a book say on which Kobo it is,
// and how far it was read there.
func TestWhereABookIs(t *testing.T) {
	s := newServer(t)
	res, err := s.H.L.Ingest(library.IngestRequest{Filename: "harbor.epub", Data: testbooks.EPUB(testbooks.Spec{Title: "Harbor", Author: "Ada Writer",
		Language: "en", UniqueID: "urn:harbor", Chapters: testbooks.Prose(1, 2, nil), Cover: true})})
	if err != nil {
		t.Fatal(err)
	}
	dev, _, err := gateway.NewDevice(s.H.S.DB, time.Now(), "Libra 2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.H.S.DB.Exec(`INSERT INTO device_books(device_id, book_id, state, delivered_rev, delivered_content_rev, delivered_metadata_rev, download_state, downloaded_content_rev)
		VALUES (?, ?, 'acked', 1, 1, 1, 'complete', 1)`, dev, res.BookID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.H.L.RecordReadingState(s.H.S.DB, dev, res.BookID, library.ReadingState{Status: "Reading", Progress: 0.43}, "{}"); err != nil {
		t.Fatal(err)
	}
	want := []bookDeviceView{{DeviceID: dev, Device: "Libra 2", State: "downloaded", Label: "On Kobo", Reading: "Reading · 43%", CanRemove: true}}
	var list struct{ Books []bookView }
	var page struct{ Book bookView }
	for path, to := range map[string]any{"/api/state": &list, "/api/books/" + res.BookID: &page} {
		if err := json.Unmarshal(call(s, "GET", path, nil, signedIn).Body.Bytes(), to); err != nil {
			t.Fatal(path, err)
		}
	}
	if len(list.Books) != 1 || !slices.Equal(list.Books[0].Devices, want) {
		t.Errorf("in the library: %+v", list.Books)
	}
	if !slices.Equal(page.Book.Devices, want) {
		t.Errorf("on its page: %+v", page.Book.Devices)
	}
}

// TestFullKobo: three downloads in a row that broke off can mean that the
// Kobo is full, whichever books they were.
func TestFullKobo(t *testing.T) {
	kstore := kobosim.NewStore(0)
	defer kstore.Close()
	s := newServer(t, func(c *hub.Config) { c.Upstream = kstore.URL() })
	srv := httptest.NewServer(s.H.G)
	defer srv.Close()
	_, token, err := gateway.NewDevice(s.H.S.DB, time.Now(), "Libra 2")
	if err != nil {
		t.Fatal(err)
	}
	kobo := kobosim.New(srv.URL + "/kobo/" + token)
	var ids []string
	for i := range 2 {
		res, err := s.H.L.Ingest(library.IngestRequest{Filename: fmt.Sprintf("%d.epub", i), Data: testbooks.EPUB(testbooks.Spec{
			Title: fmt.Sprintf("Harbor %d", i), Author: "Ada Writer", Language: "en",
			UniqueID: fmt.Sprintf("urn:uuid:00000000-0000-4000-8000-00000000000%d", i), Chapters: testbooks.Prose(uint64(i), 3, nil)})})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, res.BookID)
	}
	if _, err := kobo.Sync(); err != nil {
		t.Fatal(err)
	}
	if _, err := kobo.Sync(); err != nil { // acknowledges the first
		t.Fatal(err)
	}
	breakOff := func(book int) {
		t.Helper()
		r := httptest.NewRequest("GET", kobo.Books[ids[book]].URL, nil)
		r.Header.Set("User-Agent", kobosim.UserAgent)
		s.H.G.ServeHTTP(&brokenOff{httptest.NewRecorder(), 1000}, r)
	}
	label := func(book int) string {
		t.Helper()
		for _, b := range stateOf(t, s).Books {
			if b.ID == ids[book] {
				return b.Devices[0].Label
			}
		}
		return ""
	}
	labels := func(want ...string) {
		t.Helper()
		for i, w := range want {
			if got := label(i); got != w {
				t.Errorf("book %d: %q, want %q", i, got, w)
			}
		}
	}
	const (
		ready = "On Kobo; tap the book to download it"
		again = "On Kobo; the download was interrupted. Tap the book to try again"
		full  = "On Kobo; the download was interrupted again and again. Your Kobo may be full"
		done  = "On Kobo"
	)
	labels(ready, ready)
	breakOff(0)
	labels(again, ready)
	breakOff(1)
	labels(again, again)
	breakOff(1)
	labels(full, full)
	// Space was made, and a download works: what went wrong before is over.
	if err := kobo.Download(ids[1]); err != nil {
		t.Fatal(err)
	}
	// It is written down after the last byte.
	for end := time.Now().Add(20 * time.Second); label(1) != done && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	labels(again, done)
	breakOff(0)
	labels(again, done)
	breakOff(0)
	labels(full, done)
	// The Kobo is paired again: the address that it has for the other book
	// does not work any more, and it gets a new one.
	if _, err := s.H.S.DB.Exec(`UPDATE devices SET serial = 'N418000000042'`); err != nil {
		t.Fatal(err)
	}
	next, _, err := gateway.NewDevice(s.H.S.DB, time.Now(), "Libra 2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.H.S.DB.Exec(`UPDATE devices SET serial = 'N418000000042' WHERE device_id = ?`, next); err != nil {
		t.Fatal(err)
	}
	if err := library.TakeOver(s.H.S.DB, next, model.FormatTime(time.Now())); err != nil {
		t.Fatal(err)
	}
	labels("Arrives at the next Sync", done)
}
