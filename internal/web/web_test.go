package web

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JonathanJiWu/ebook_sync/internal/hub"
	"github.com/JonathanJiWu/ebook_sync/internal/library"
	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
)

const (
	secret = "test-secret-test-secret-test-secret-0123"
	host   = "127.0.0.1:28766"
	origin = "http://" + host
)

func newServer(t *testing.T) *Server {
	t.Helper()
	dir := t.TempDir()
	cfg := hub.DefaultConfig()
	cfg.Upstream = "http://127.0.0.1:1"
	cfg.KoboFolder = filepath.Join(dir, "Kobo")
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

	if w := call(s, "POST", "/api/books/"+id+"/trash", nil, posting); w.Code != 200 {
		t.Fatalf("trash: %d %s", w.Code, w.Body)
	}
	if st := state(); len(st.Books) != 0 || len(st.Trash) != 1 || st.Trash[0].Restorable == "" {
		t.Errorf("after trash: %d books, trash %+v", len(st.Books), st.Trash)
	}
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
