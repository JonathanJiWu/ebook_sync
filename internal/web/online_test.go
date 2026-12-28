package web

import (
	"bytes"
	"compress/gzip"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/gateway"
	"github.com/JonathanJiWu/ebook_sync/internal/hub"
	"github.com/JonathanJiWu/ebook_sync/internal/kobosim"
	"github.com/JonathanJiWu/ebook_sync/internal/library"
	"github.com/JonathanJiWu/ebook_sync/internal/pairing"
	"github.com/JonathanJiWu/ebook_sync/internal/store"
	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
)

const (
	pubHost   = "books.example.com"
	pubOrigin = "https://" + pubHost
	password  = "correct horse battery"
)

// newOnlineServer is the app of a hub running online at pubOrigin.
func newOnlineServer(t *testing.T) *Server {
	t.Helper()
	s := newServer(t)
	s.H.Online = &hub.Online{Origin: pubOrigin}
	s.H.G.SetOrigin(pubOrigin)
	s.Online = &Online{Origin: pubOrigin, Password: password}
	return s
}

// at sends a request to the public host.
func at(s http.Handler, method, target string, body []byte, hdr map[string]string) *httptest.ResponseRecorder {
	return call(s, method, target, body, with(map[string]string{"Host": pubHost}, flatten(hdr)...))
}

func flatten(m map[string]string) []string {
	var out []string
	for k, v := range m {
		out = append(out, k, v)
	}
	return out
}

func signInForm(s http.Handler, pw string, hdr map[string]string) *httptest.ResponseRecorder {
	body := url.Values{"password": {pw}}.Encode()
	return at(s, "POST", "/signin", []byte(body), with(hdr, "Content-Type", "application/x-www-form-urlencoded"))
}

// session signs in and returns the headers of a signed-in browser.
func session(t *testing.T, s *Server) (get, post map[string]string) {
	t.Helper()
	w := signInForm(s, password, map[string]string{"Origin": pubOrigin})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" {
		t.Fatalf("sign in: %d %s", w.Code, w.Body)
	}
	var c *http.Cookie
	for _, k := range w.Result().Cookies() {
		if k.Name == sessionCookie {
			c = k
		}
	}
	if c == nil {
		t.Fatal("no session cookie")
	}
	get = map[string]string{"Cookie": sessionCookie + "=" + c.Value}
	return get, with(get, "X-EBS", "1", "Origin", pubOrigin)
}

// TestPacked: over the internet, the app's text is sent compressed to a browser
// that can read that. Pictures and books are already compressed, and on this
// computer it would only cost time.
func TestPacked(t *testing.T) {
	s := newOnlineServer(t)
	get, _ := session(t, s)
	res, err := s.H.L.Ingest(library.IngestRequest{Filename: "harbor.epub", Data: testbooks.EPUB(testbooks.Spec{Title: "The Quiet Harbor", Author: "Ada Writer",
		Language: "en", UniqueID: "urn:uuid:00000000-0000-4000-8000-000000000104", Chapters: testbooks.Prose(104, 3, nil), Cover: true})})
	if err != nil {
		t.Fatal(err)
	}
	if err := testbooks.Copies(s.H.S.DB, res.BookID, 100); err != nil {
		t.Fatal(err)
	}
	b, err := s.H.L.Book(nil, res.BookID)
	if err != nil {
		t.Fatal(err)
	}
	for path, packed := range map[string]bool{"/api/state": true, "/": true, "/static/app.js": true, "/static/app.css": true, "/static/icon-192.png": false,
		"/api/books/" + res.BookID: true, "/api/books/" + res.BookID + "/file": false, "/api/covers/" + b.Rec.Cover.SHA256: false} {
		plain := at(s, "GET", path, nil, get)
		if plain.Code != http.StatusOK || plain.Header().Get("Content-Encoding") != "" {
			t.Errorf("%s for a browser that asks for nothing: %d, %q", path, plain.Code, plain.Header().Get("Content-Encoding"))
		}
		w := at(s, "GET", path, nil, with(get, "Accept-Encoding", "gzip, deflate, br"))
		body := w.Body.Bytes()
		if packed {
			if w.Header().Get("Content-Encoding") != "gzip" || w.Header().Get("Vary") != "Accept-Encoding" || w.Header().Get("Content-Length") != "" || w.Header().Get("Accept-Ranges") != "" {
				t.Errorf("%s: %v", path, w.Header())
				continue
			}
			if len(body) > plain.Body.Len()*3/4 {
				t.Errorf("%s: %d bytes instead of %d", path, len(body), plain.Body.Len())
			}
			zr, err := gzip.NewReader(w.Body)
			if err != nil {
				t.Fatal(err)
			}
			if body, err = io.ReadAll(zr); err != nil {
				t.Errorf("%s: %v", path, err)
			}
		} else if w.Header().Get("Content-Encoding") != "" {
			t.Errorf("%s was packed", path)
		}
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != plain.Header().Get("Content-Type") || !bytes.Equal(body, plain.Body.Bytes()) {
			t.Errorf("%s: %d %s, %d bytes, want %d", path, w.Code, w.Header().Get("Content-Type"), len(body), plain.Body.Len())
		}
	}
	for name, c := range map[string]struct {
		method, path, accept string
		more                 map[string]string
		code                 int
	}{
		"refused by the browser": {"GET", "/static/app.js", "gzip;q=0, br", nil, http.StatusOK},
		"only its head":          {"HEAD", "/static/app.js", "gzip", nil, http.StatusOK},
		"a part":                 {"GET", "/static/app.js", "gzip", map[string]string{"Range": "bytes=0-99"}, http.StatusPartialContent},
		"not there":              {"GET", "/api/books/none", "gzip", nil, http.StatusNotFound},
	} {
		if w := at(s, c.method, c.path, nil, with(with(get, "Accept-Encoding", c.accept), flatten(c.more)...)); w.Code != c.code || w.Header().Get("Content-Encoding") != "" {
			t.Errorf("%s: %d %v", name, w.Code, w.Header())
		}
	}
	if w := call(newServer(t), "GET", "/static/app.js", nil, with(signedIn, "Accept-Encoding", "gzip")); w.Code != http.StatusOK || w.Header().Get("Content-Encoding") != "" {
		t.Errorf("on this computer: %d %v", w.Code, w.Header())
	}
}

func TestOnlineSignIn(t *testing.T) {
	s := newOnlineServer(t)

	// Before signing in: the sign-in page, and nothing else of the app.
	w := at(s, "GET", "/", nil, nil)
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), `id="password"`) || strings.Contains(w.Body.String(), "<script") {
		t.Errorf("sign-in page: %d %s", w.Code, w.Body)
	}
	if rp := w.Header().Get("Referrer-Policy"); rp != "same-origin" {
		t.Errorf("sign-in page Referrer-Policy %q", rp)
	}
	if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") {
		t.Errorf("sign-in page CSP %q", csp)
	}
	if hsts := w.Header().Get("Strict-Transport-Security"); !strings.Contains(hsts, "max-age=") {
		t.Errorf("no HSTS on an https address: %q", hsts)
	}
	w = at(s, "GET", "/api/state", nil, nil)
	var out map[string]string
	if w.Code != http.StatusUnauthorized || json.Unmarshal(w.Body.Bytes(), &out) != nil || out["signin"] != "/" {
		t.Errorf("state before signing in: %d %s", w.Code, w.Body)
	}
	if w := at(s, "GET", "/static/app.css", nil, nil); w.Code != http.StatusOK {
		t.Errorf("the style sheet of the sign-in page: %d", w.Code)
	}
	for _, target := range []string{"/api/books", "/api/devices/x/forget", "/api/kobo/manual", "/api/settings"} {
		if w := at(s, "POST", target, nil, map[string]string{"X-EBS": "1", "Origin": pubOrigin}); w.Code != http.StatusUnauthorized {
			t.Errorf("POST %s before signing in: %d", target, w.Code)
		}
	}

	// Wrong passwords, and sign-ins from other sites.
	if w := signInForm(s, "wrong password!", nil); w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "That is not the password.") {
		t.Errorf("wrong password: %d %s", w.Code, w.Body)
	}
	if w := signInForm(s, password, map[string]string{"Origin": "https://evil.example"}); w.Code != http.StatusForbidden {
		t.Errorf("sign-in from another site: %d", w.Code)
	}
	if w := signInForm(s, password, map[string]string{"Origin": "http://" + pubHost}); w.Code != http.StatusForbidden {
		t.Errorf("sign-in from the http address: %d", w.Code)
	}
	if w := signInForm(s, strings.Repeat("x", 2000), nil); w.Code != http.StatusBadRequest {
		t.Errorf("a 2000-character password: %d", w.Code)
	}
	// A wrong password leaves the browser at /signin: opened from there, it is
	// the way to the app.
	if w := at(s, "GET", "/signin", nil, nil); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" {
		t.Errorf("GET /signin: %d to %q: %s", w.Code, w.Header().Get("Location"), w.Body)
	}
	// A form on a page that hides its referrer sends "null".
	w = signInForm(s, password, map[string]string{"Origin": "null"})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("sign-in with Origin null: %d %s", w.Code, w.Body)
	}
	var c *http.Cookie
	for _, k := range w.Result().Cookies() {
		if k.Name == sessionCookie {
			c = k
		}
	}
	if c == nil || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/" ||
		c.MaxAge < (SessionDays*24-1)*3600 || c.MaxAge > SessionDays*24*3600 {
		t.Fatalf("session cookie %+v", c)
	}

	// Signed in.
	get, post := session(t, s)
	st := stateOf(t, wrap(s, get))
	if st.Online == nil || st.Online.Origin != pubOrigin || st.Folder != "" || st.Settings.KoboFolder != "" || st.Watching || len(st.Addresses) != 0 {
		t.Errorf("state online: online %+v, folder %q, settings %+v, watching %v, addresses %v", st.Online, st.Folder, st.Settings, st.Watching, st.Addresses)
	}
	if w := at(s, "GET", "/", nil, get); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "/static/app.js") {
		t.Errorf("the app once signed in: %d", w.Code)
	}

	for _, c := range []struct {
		name, method, target string
		hdr                  map[string]string
		want                 int
	}{
		{"another host", "GET", "/api/state", with(get, "Host", "evil.example"), http.StatusMisdirectedRequest},
		{"the server's own address", "GET", "/api/state", with(get, "Host", "127.0.0.1:8080"), http.StatusMisdirectedRequest},
		{"post without X-EBS", "POST", "/api/settings", get, http.StatusForbidden},
		{"cross-site post", "POST", "/api/settings", with(post, "Origin", "https://evil.example"), http.StatusForbidden},
		{"http origin", "POST", "/api/settings", with(post, "Origin", "http://"+pubHost), http.StatusForbidden},
		{"tampered session", "GET", "/api/state", map[string]string{"Cookie": get["Cookie"] + "x"}, http.StatusUnauthorized},
		{"local cookie", "GET", "/api/state", signedIn, http.StatusUnauthorized},
		{"local login key", "GET", "/?k=" + secret, nil, http.StatusUnauthorized},
		{"volumes", "GET", "/api/volumes", get, http.StatusNotFound},
		{"pair over USB", "POST", "/api/pair", post, http.StatusNotFound},
		{"unpair over USB", "POST", "/api/unpair", post, http.StatusNotFound},
		{"open a folder", "POST", "/api/open", post, http.StatusNotFound},
	} {
		w := at(s, c.method, c.target, []byte("{}"), c.hdr)
		if w.Code != c.want {
			t.Errorf("%s: %d, want %d (%s)", c.name, w.Code, c.want, strings.TrimSpace(w.Body.String()))
		}
	}

	// Sessions end when they expire, and when the password changes.
	old := s.sessionValue(time.Now().Add(-time.Minute))
	if w := at(s, "GET", "/api/state", nil, map[string]string{"Cookie": sessionCookie + "=" + old}); w.Code != http.StatusUnauthorized {
		t.Errorf("an expired session: %d", w.Code)
	}
	s.Online.Password = "another long password"
	if w := at(s, "GET", "/api/state", nil, get); w.Code != http.StatusUnauthorized {
		t.Errorf("a session from before the password changed: %d", w.Code)
	}
	s.Online.Password = password

	// Signing out clears the cookie.
	w = at(s, "POST", "/api/signout", nil, post)
	if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("Set-Cookie"), "Max-Age=0") {
		t.Errorf("sign out: %d %q", w.Code, w.Header().Get("Set-Cookie"))
	}
}

// wrap sends every request to the public host with hdr.
func wrap(s http.Handler, hdr map[string]string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = pubHost
		r.Header.Del("Cookie")
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		s.ServeHTTP(w, r)
	})
}

func TestOnlineSignInLimit(t *testing.T) {
	s := newOnlineServer(t)
	for i := 0; i < MaxFailures; i++ {
		if w := signInForm(s, "wrong password!", nil); w.Code != http.StatusUnauthorized {
			t.Fatalf("wrong password %d: %d", i+1, w.Code)
		}
	}
	w := signInForm(s, password, nil)
	if w.Code != http.StatusTooManyRequests || !strings.Contains(w.Body.String(), "Too many wrong passwords. Try again in 15 minutes.") {
		t.Errorf("after %d wrong passwords: %d %s", MaxFailures, w.Code, w.Body)
	}
	// Once the oldest is old enough, one more try is allowed.
	s.Online.fails.mu.Lock()
	s.Online.fails.times[""][0] = time.Now().Add(-FailureWindow)
	s.Online.fails.mu.Unlock()
	if w := signInForm(s, password, nil); w.Code != http.StatusSeeOther {
		t.Errorf("after the window: %d %s", w.Code, w.Body)
	}
	if n := len(s.Online.fails.times); n != 0 {
		t.Errorf("%d wrong passwords remembered after signing in", n)
	}

	// The wait is rounded up, whatever the clock's resolution: on Windows,
	// two readings in a row can be equal.
	for d, want := range map[time.Duration]string{
		FailureWindow:                  "Try again in 15 minutes.",
		FailureWindow - time.Second:    "Try again in 15 minutes.",
		14*time.Minute + time.Second:   "Try again in 15 minutes.",
		14 * time.Minute:               "Try again in 14 minutes.",
		time.Minute + time.Millisecond: "Try again in 2 minutes.",
		time.Minute:                    "Try again in a minute.",
		time.Millisecond:               "Try again in a minute.",
	} {
		if got := tryAgainIn(d); got != want {
			t.Errorf("tryAgainIn(%v) = %q, want %q", d, got, want)
		}
	}
}

// heldBody is a request's body that arrives only when told to.
type heldBody struct {
	io.Reader
	begun   *sync.WaitGroup
	release chan struct{}
	once    sync.Once
}

func (h *heldBody) Read(p []byte) (int, error) {
	h.once.Do(h.begun.Done)
	<-h.release
	return h.Reader.Read(p)
}

// TestSignInLimitAllAtOnce: passwords that are sent at the same moment count
// like those sent one after the other.
func TestSignInLimitAllAtOnce(t *testing.T) {
	s := newOnlineServer(t)
	const n = 4 * MaxFailures
	var begun, ended sync.WaitGroup
	release := make(chan struct{})
	var mu sync.Mutex
	got := map[int]int{}
	for range n {
		begun.Add(1)
		ended.Add(1)
		go func() {
			defer ended.Done()
			r := httptest.NewRequest("POST", "/signin", &heldBody{Reader: strings.NewReader("password=wrong+password"), begun: &begun, release: release})
			r.Host = pubHost
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			mu.Lock()
			got[w.Code]++
			mu.Unlock()
		}()
	}
	begun.Wait()
	close(release)
	ended.Wait()
	if got[http.StatusUnauthorized] != MaxFailures || got[http.StatusTooManyRequests] != n-MaxFailures {
		t.Errorf("%d wrong passwords at once: %v, want %d looked at", n, got, MaxFailures)
	}
}

// TestSignInLimitOfStrangers: whoever tries passwords at the address does not
// keep the owner out, whose browser has signed in before.
func TestSignInLimitOfStrangers(t *testing.T) {
	s := newOnlineServer(t)
	known := map[string]string{"Cookie": marks(t, signInForm(s, password, nil))}
	other := map[string]string{"Cookie": marks(t, signInForm(s, password, nil))}
	_, mark, _ := strings.Cut(known["Cookie"], "=")
	for _, c := range []string{known["Cookie"], sessionCookie + "=" + mark} {
		if w := at(s, "GET", "/api/state", nil, map[string]string{"Cookie": c}); w.Code != http.StatusUnauthorized {
			t.Errorf("the mark of a browser that has signed in before is enough to get in (%s): %d", c, w.Code)
		}
	}

	for range MaxFailures {
		signInForm(s, "wrong password!", nil)
	}
	if w := signInForm(s, password, nil); w.Code != http.StatusTooManyRequests {
		t.Errorf("a stranger after %d wrong passwords: %d", MaxFailures, w.Code)
	}
	if w := signInForm(s, password, map[string]string{"Cookie": known["Cookie"] + "x"}); w.Code != http.StatusTooManyRequests {
		t.Errorf("a stranger with a made-up cookie: %d", w.Code)
	}
	if w := signInForm(s, password, known); w.Code != http.StatusSeeOther {
		t.Errorf("the owner: %d %s", w.Code, w.Body)
	}

	// Such a browser has a limit of its own.
	for i := range MaxFailures {
		if w := signInForm(s, "wrong password!", known); w.Code != http.StatusUnauthorized {
			t.Errorf("wrong password %d from the owner's browser: %d", i+1, w.Code)
		}
	}
	if w := signInForm(s, password, known); w.Code != http.StatusTooManyRequests {
		t.Errorf("the owner's browser after %d wrong passwords: %d", MaxFailures, w.Code)
	}
	if w := signInForm(s, password, other); w.Code != http.StatusSeeOther {
		t.Errorf("the owner's other browser: %d %s", w.Code, w.Body)
	}
}

// marks returns the cookies that an answer sets, without the session's.
func marks(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var out []string
	for _, c := range w.Result().Cookies() {
		if c.MaxAge > 0 && (!c.HttpOnly || !c.Secure || c.Path != "/") {
			t.Errorf("cookie %+v", c)
		}
		if c.Name != sessionCookie {
			out = append(out, c.Name+"="+c.Value)
		}
	}
	return strings.Join(out, "; ")
}

// TestSessionOfVersion11: who signed in with version 1.1 stays signed in, and
// can sign out. A stranger cannot keep them from signing in again either.
func TestSessionOfVersion11(t *testing.T) {
	s := newOnlineServer(t)
	hash := func(key, text string) string {
		m := hmac.New(sha256.New, []byte(key))
		m.Write([]byte(text))
		return string(m.Sum(nil))
	}
	text := fmt.Sprintf("v1.%d", time.Now().Add(time.Hour).Unix())
	value := text + "." + base64.RawURLEncoding.EncodeToString([]byte(hash(hash(secret, "ebook_sync session\x00"+password), text)))
	get := map[string]string{"Cookie": sessionCookie + "=" + value}
	if w := at(s, "GET", "/api/state", nil, get); w.Code != http.StatusOK {
		t.Fatalf("signed in with version 1.1: %d", w.Code)
	}
	mark := marks(t, at(s, "GET", "/", nil, get))
	if again := marks(t, at(s, "GET", "/", nil, map[string]string{"Cookie": get["Cookie"] + "; " + mark})); mark == "" || again != "" {
		t.Errorf("the page marks the browser with %q, and then again with %q", mark, again)
	}
	if w := at(s, "POST", "/api/signout", nil, with(get, "X-EBS", "1", "Origin", pubOrigin)); w.Code != http.StatusOK {
		t.Fatalf("sign out: %d %s", w.Code, w.Body)
	}
	if w := at(s, "GET", "/api/state", nil, get); w.Code != http.StatusUnauthorized {
		t.Errorf("after signing out: %d", w.Code)
	}
	for range MaxFailures {
		signInForm(s, "wrong password!", nil)
	}
	if w := signInForm(s, password, map[string]string{"Cookie": mark}); w.Code != http.StatusSeeOther {
		t.Errorf("signing in again after a stranger's tries: %d %s", w.Code, w.Body)
	}
}

// TestSignOutEndsSession: a copy of the cookie is worth nothing after signing
// out, also after a restart.
func TestSignOutEndsSession(t *testing.T) {
	s := newOnlineServer(t)
	get, post := session(t, s)
	phone, _ := session(t, s)
	if err := store.KVSet(s.H.S.DB, "signed_out:long ago", "1600000000"); err != nil {
		t.Fatal(err)
	}
	if w := at(s, "POST", "/api/signout", nil, post); w.Code != http.StatusOK {
		t.Fatalf("sign out: %d %s", w.Code, w.Body)
	}
	restarted := New(s.H, secret, 0)
	restarted.Online = &Online{Origin: pubOrigin, Password: password}
	for name, s := range map[string]*Server{"": s, " after a restart": restarted} {
		if w := at(s, "GET", "/api/state", nil, get); w.Code != http.StatusUnauthorized {
			t.Errorf("the session that was signed out%s: %d", name, w.Code)
		}
		if w := at(s, "GET", "/api/state", nil, phone); w.Code != http.StatusOK {
			t.Errorf("the session of another browser%s: %d", name, w.Code)
		}
	}
	var n int
	if err := s.H.S.DB.QueryRow(`SELECT COUNT(*) FROM kv WHERE key LIKE 'signed_out:%'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("%d signed-out sessions remembered (%v), want 1: those that are over need not be", n, err)
	}
}

func TestOnlineKoboRoutes(t *testing.T) {
	s := newOnlineServer(t)
	// The Kobo, the host's health check and the address check need no
	// session and come by any host name.
	for _, host := range []string{pubHost, "10.0.0.5:8080", "ebsync.internal"} {
		w := call(s, "GET", "/healthz", nil, map[string]string{"Host": host})
		if w.Code != http.StatusOK || w.Body.String() != "ok\n" {
			t.Errorf("health check at %s: %d %q", host, w.Code, w.Body)
		}
		w = call(s, "GET", gateway.CheckPath, nil, map[string]string{"Host": host})
		if w.Code != http.StatusOK || w.Body.String() != string(gateway.CheckReply()) || len(w.Header().Get(gateway.CheckPadHeader)) != gateway.CheckPadLen {
			t.Errorf("address check at %s: %d", host, w.Code)
		}
	}
	w := at(s, "GET", "/kobo/not-a-token/v1/initialization", nil, nil)
	if w.Code != http.StatusForbidden && w.Code != http.StatusUnauthorized {
		t.Errorf("an unknown token: %d %s", w.Code, w.Body)
	}
	if cc := w.Header().Get("Cache-Control"); !strings.Contains(cc, "no-transform") {
		t.Errorf("a Kobo reply online says Cache-Control %q", cc)
	}

	// The app's online routes are not there on this computer.
	local := newServer(t)
	for _, target := range []string{"/api/kobo/inspect", "/api/kobo/pair", "/api/kobo/pair/x/done", "/api/kobo/unpair", "/api/kobo/unpair/done", "/api/kobo/manual", "/api/online/check", "/api/signout"} {
		if w := call(local, "POST", target, []byte("{}"), posting); w.Code != http.StatusNotFound {
			t.Errorf("%s on this computer: %d", target, w.Code)
		}
	}
	if w := call(local, "GET", "/healthz", nil, signedIn); w.Code != http.StatusNotFound {
		t.Errorf("/healthz on this computer: %d", w.Code)
	}
}

// browserKobo is a Kobo as the page reads it.
func browserKobo(t *testing.T, serial, firmware string) (hub.BrowserKobo, string) {
	t.Helper()
	root := t.TempDir()
	if err := kobosim.MakeVolume(root, serial, firmware); err != nil {
		t.Fatal(err)
	}
	version, err := os.ReadFile(filepath.Join(root, ".kobo", "version"))
	if err != nil {
		t.Fatal(err)
	}
	return hub.BrowserKobo{Version: string(version), Conf: []byte(kobosim.StockConf), DBSize: 4096}, root
}

func TestOnlinePairing(t *testing.T) {
	s := newOnlineServer(t)
	get, post := session(t, s)
	send := func(target string, body any) *httptest.ResponseRecorder {
		return at(s, "POST", target, mustJSON(body), post)
	}
	devices := func() []deviceView { return stateOf(t, wrap(s, get)).Devices }
	k, _ := browserKobo(t, "N418000000042", "4.38.21908")

	var vol volumeView
	if w := send("/api/kobo/inspect", k); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &vol) != nil ||
		vol.Pairing != "store" || !vol.Tested || !vol.Verified || vol.Volume.Serial != "N418000000042" {
		t.Errorf("inspect a stock Libra 2: %d %s", w.Code, w.Body)
	}
	if w := send("/api/kobo/inspect", hub.BrowserKobo{Version: k.Version}); w.Code != 200 || !strings.Contains(w.Body.String(), `"pairing":"unknown"`) {
		t.Errorf("inspect without the settings file: %d %s", w.Code, w.Body)
	}
	if w := send("/api/kobo/inspect", hub.BrowserKobo{Version: "../x"}); w.Code != 400 {
		t.Errorf("inspect a bad version file: %d %s", w.Code, w.Body)
	}
	if w := at(s, "POST", "/api/kobo/inspect", []byte(`{"version":`), post); w.Code != 400 {
		t.Errorf("inspect with broken JSON: %d", w.Code)
	}

	var plan hub.BrowserPairPlan
	if w := send("/api/kobo/pair", k); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &plan) != nil || plan.DeviceID == "" {
		t.Fatalf("pair: %d %s", w.Code, w.Body)
	}
	if d := devices(); len(d) != 0 {
		t.Errorf("an unconfirmed pairing is listed: %+v", d)
	}
	if w := send("/api/kobo/pair/"+plan.DeviceID+"/explode", nil); w.Code != 404 {
		t.Errorf("an unknown pairing step: %d", w.Code)
	}
	if w := send("/api/kobo/pair/"+plan.DeviceID+"/done", map[string]string{"backup": "../../config.json"}); w.Code != 400 {
		t.Errorf("done with a bad backup name: %d %s", w.Code, w.Body)
	}
	if w := send("/api/kobo/pair/"+plan.DeviceID+"/done", map[string]string{"backup": plan.BackupName}); w.Code != 200 {
		t.Fatalf("done: %d %s", w.Code, w.Body)
	}
	if d := devices(); len(d) != 1 || d[0].ID != plan.DeviceID || !d[0].AddressOK || d[0].Host != pubHost {
		t.Errorf("devices after pairing: %+v", d)
	}
	paired := k
	paired.Conf = plan.Conf
	if w := send("/api/kobo/inspect", paired); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &vol) != nil || vol.Pairing != "this" || vol.DeviceID != plan.DeviceID {
		t.Errorf("inspect the paired Kobo: %d %s", w.Code, w.Body)
	}
	// A cancel that comes late does not forget a confirmed pairing.
	if w := send("/api/kobo/pair/"+plan.DeviceID+"/cancel", nil); w.Code != 200 || len(devices()) != 1 {
		t.Errorf("cancel after done: %d, devices %+v", w.Code, devices())
	}

	// The server's public address changed: the Kobo still syncs with the
	// old one, and the app says so.
	s.Online.Origin = "https://ebooks.example.org"
	if d := stateOf(t, wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = "ebooks.example.org"
		s.ServeHTTP(w, r)
	}), get)).Devices; len(d) != 1 || d[0].AddressOK {
		t.Errorf("after the address changed: %+v", d)
	}
	s.Online.Origin = pubOrigin

	var up hub.BrowserUnpairPlan
	w := send("/api/kobo/unpair", map[string]any{"version": k.Version, "conf": plan.Conf, "db_size": k.DBSize,
		"backups": []hub.BackupFile{{Name: plan.BackupName, Data: []byte(kobosim.StockConf)}}})
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &up) != nil || string(up.Conf) != kobosim.StockConf || up.RestoredFrom == "" {
		t.Fatalf("unpair: %d %s", w.Code, w.Body)
	}
	if w := send("/api/kobo/unpair/done", map[string]string{"serial": "N418000000042", "restored_from": up.RestoredFrom}); w.Code != 200 {
		t.Errorf("unpair done: %d %s", w.Code, w.Body)
	}
	if d := devices(); len(d) != 0 {
		t.Errorf("devices after unpairing: %+v", d)
	}

	// Firmware no one has tested needs a second, explicit yes.
	newer, _ := browserKobo(t, "N418000000043", "5.2.10000")
	var refused map[string]any
	if w := send("/api/kobo/pair", newer); w.Code != 409 || json.Unmarshal(w.Body.Bytes(), &refused) != nil || refused["needs_force"] != true {
		t.Errorf("unverified firmware: %d %s", w.Code, w.Body)
	}
	if w := send("/api/kobo/pair", map[string]any{"version": newer.Version, "conf": newer.Conf, "db_size": newer.DBSize, "force": true}); w.Code != 200 {
		t.Errorf("forced pairing: %d %s", w.Code, w.Body)
	}
}

// TestOnlineManualPairing: each address shown for typing in by hand works,
// but the app lists only the newest one no Kobo has synced with.
func TestOnlineManualPairing(t *testing.T) {
	s := newOnlineServer(t)
	get, post := session(t, s)
	devices := func() []deviceView { return stateOf(t, wrap(s, get)).Devices }
	manual := func() map[string]string {
		t.Helper()
		var out map[string]string
		w := at(s, "POST", "/api/kobo/manual", nil, post)
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || !strings.HasPrefix(out["endpoint"], pubOrigin+"/kobo/") ||
			out["store_endpoint"] != pairing.StoreEndpoint {
			t.Fatalf("manual: %d %s", w.Code, w.Body)
		}
		return out
	}
	// set dates something that happened to a device, minutes into the test.
	set := func(col, id string, minute int) {
		t.Helper()
		when := time.Date(2026, 12, 1, 12, minute, 0, 0, time.UTC).Format(time.RFC3339)
		if _, err := s.H.S.DB.Exec(`UPDATE devices SET `+col+` = ? WHERE device_id = ?`, when, id); err != nil {
			t.Fatal(err)
		}
	}
	first := manual()
	set("created_at", first["device_id"], 0)
	if d := devices(); len(d) != 1 || d[0].ID != first["device_id"] {
		t.Fatalf("after one address: %+v", d)
	}
	second := manual()
	set("created_at", second["device_id"], 1)
	if d := devices(); len(d) != 1 || d[0].ID != second["device_id"] {
		t.Errorf("after two addresses: %+v, want only the second", d)
	}
	// The Kobo had been given the first one, and syncs.
	set("bound_at", first["device_id"], 2)
	if d := devices(); len(d) != 1 || d[0].ID != first["device_id"] {
		t.Errorf("after the first synced: %+v, want only the first", d)
	}
	// A newer address is for another Kobo, and is listed with it.
	third := manual()
	set("created_at", third["device_id"], 3)
	if d := devices(); len(d) != 2 || d[0].ID != first["device_id"] || d[1].ID != third["device_id"] {
		t.Errorf("after a third address: %+v", d)
	}
	// Each address still works, in case it is the one typed in.
	for _, ep := range []string{first["endpoint"], second["endpoint"], third["endpoint"]} {
		path := strings.TrimPrefix(ep, pubOrigin) + "/v1/initialization"
		if w := at(s, "GET", path, nil, nil); w.Code == http.StatusForbidden || w.Code == http.StatusUnauthorized {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
}

func TestOnlineSettings(t *testing.T) {
	s := newOnlineServer(t)
	_, post := session(t, s)
	folder := filepath.Join(t.TempDir(), "Kobo Books")
	w := at(s, "POST", "/api/settings", mustJSON(hub.Settings{KoboFolder: folder, NewBookCap: 9}), post)
	var got hub.Settings
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.NewBookCap != 9 {
		t.Fatalf("settings: %d %s", w.Code, w.Body)
	}
	if _, err := os.Stat(folder); err == nil {
		t.Error("an online server made a Kobo folder")
	}
	if cfg, err := hub.LoadConfig(s.H.Dir); err != nil || cfg.NewBookCap != 9 || cfg.KoboFolder == folder {
		t.Errorf("config after the change: %+v %v", cfg, err)
	}
	if w := at(s, "POST", "/api/settings", mustJSON(hub.Settings{NewBookCap: 0}), post); w.Code != 400 {
		t.Errorf("cap of 0: %d", w.Code)
	}
}

// TestOnlineInstallableApp checks what makes the online app installable on
// a phone, with Share, then ebook_sync, in other apps.
func TestOnlineInstallableApp(t *testing.T) {
	s := newOnlineServer(t)

	// The manifest, the service worker and the icons need no sign-in: the
	// browser asks for the manifest without cookies.
	w := at(s, "GET", "/manifest.webmanifest", nil, nil)
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/manifest+json" || w.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("manifest: %d %q %q", w.Code, w.Header().Get("Content-Type"), w.Header().Get("Cache-Control"))
	}
	var m struct {
		ID, Name, Scope, Display string
		ShortName                string `json:"short_name"`
		StartURL                 string `json:"start_url"`
		Icons                    []struct{ Src, Sizes, Type, Purpose string }
		ShareTarget              struct {
			Action, Method, Enctype string
			Params                  struct {
				Title, Text, URL string
				Files            []struct {
					Name   string
					Accept []string
				}
			}
		} `json:"share_target"`
	}
	dec := json.NewDecoder(w.Body)
	if err := dec.Decode(&m); err != nil {
		t.Fatal(err)
	}
	if m.ID != "/" || m.Name != "ebook_sync" || m.StartURL != "/" || m.Scope != "/" || m.Display != "standalone" {
		t.Errorf("manifest: %+v", m)
	}
	sizes := map[string]bool{}
	for _, ic := range m.Icons {
		w := at(s, "GET", ic.Src, nil, nil)
		cfg, err := png.DecodeConfig(w.Body)
		if w.Code != http.StatusOK || err != nil || ic.Type != "image/png" || fmt.Sprintf("%dx%d", cfg.Width, cfg.Height) != ic.Sizes {
			t.Errorf("icon %+v: %d, %dx%d, %v", ic, w.Code, cfg.Width, cfg.Height, err)
		}
		sizes[ic.Sizes+" "+ic.Purpose] = true
	}
	for _, want := range []string{"192x192 ", "512x512 ", "192x192 maskable", "512x512 maskable"} {
		if !sizes[want] {
			t.Errorf("no %q icon: %v", want, sizes)
		}
	}
	st := m.ShareTarget
	if st.Action != "/share" || st.Method != "POST" || st.Enctype != "multipart/form-data" || len(st.Params.Files) != 1 ||
		st.Params.Title != "" || st.Params.Text != "" || st.Params.URL != "" {
		t.Fatalf("share target: %+v", st)
	}
	accept := strings.Join(st.Params.Files[0].Accept, " ")
	for _, want := range []string{"application/epub+zip", "application/x-mobipocket-ebook", "application/octet-stream", ".epub", ".kepub", ".mobi"} {
		if !strings.Contains(" "+accept+" ", " "+want+" ") {
			t.Errorf("the share target does not take %s: %s", want, accept)
		}
	}
	// Android cannot tell a text file from shared text: with text/plain,
	// ebook_sync would be offered for every link, and add it as a book.
	for _, never := range []string{"text/", "*/*", ".txt"} {
		if strings.Contains(accept, never) {
			t.Errorf("the share target takes %s: %s", never, accept)
		}
	}

	w = at(s, "GET", "/sw.js", nil, nil)
	sw := w.Body.String()
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "text/javascript; charset=utf-8" || w.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("service worker: %d %q", w.Code, w.Header().Get("Content-Type"))
	}
	// The worker and the page agree with the manifest, and with each other.
	app, err := static.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	cacheName := regexp.MustCompile(`const SHARE_CACHE = "([^"]+)";`)
	if a, b := cacheName.FindStringSubmatch(sw), cacheName.FindStringSubmatch(string(app)); a == nil || b == nil || a[1] != b[1] {
		t.Errorf("the worker keeps shared files in %v, the page takes them from %v", a, b)
	}
	if !strings.Contains(sw, fmt.Sprintf("getAll(%q)", st.Params.Files[0].Name)) || !strings.Contains(sw, fmt.Sprintf("url.pathname === %q", st.Action)) {
		t.Error("the service worker does not take what the manifest's share target sends")
	}
	if w := at(s, "GET", "/manifest.webmanifest", nil, map[string]string{"Host": "evil.example"}); w.Code != http.StatusMisdirectedRequest {
		t.Errorf("manifest at another host: %d", w.Code)
	}

	// The app's page names the manifest; the sign-in page does not need to.
	get, _ := session(t, s)
	page := at(s, "GET", "/", nil, get).Body.String()
	if strings.Count(page, `<link rel="manifest" href="/manifest.webmanifest">`) != 1 || strings.Index(page, "manifest") > strings.Index(page, "</head>") {
		t.Errorf("the app's page does not name its manifest:\n%s", page[:min(len(page), 800)])
	}

	// What reaches /share went past the service worker. It is never added,
	// signed in or not: the app asks to share it again.
	before := len(stateOf(t, wrap(s, get)).Books)
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, _ := mw.CreateFormFile("books", "Shared.epub")
	_, _ = part.Write(testbooks.EPUB(testbooks.Spec{Title: "Shared", Author: "Ada Writer", Language: "en",
		UniqueID: "urn:uuid:00000000-0000-4000-8000-000000000201", Chapters: testbooks.Prose(201, 2, nil)}))
	_ = mw.Close()
	for _, hdr := range []map[string]string{nil, get} {
		w := at(s, "POST", "/share", body.Bytes(), with(hdr, "Content-Type", mw.FormDataContentType()))
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/?share=failed" {
			t.Errorf("POST /share (signed in: %v): %d %q", hdr != nil, w.Code, w.Header().Get("Location"))
		}
	}
	if after := len(stateOf(t, wrap(s, get)).Books); after != before {
		t.Errorf("a book posted to /share was added: %d books, then %d", before, after)
	}

	// The app on the user's own computer cannot be installed.
	local := newServer(t)
	for _, target := range []string{"/manifest.webmanifest", "/sw.js"} {
		if w := call(local, "GET", target, nil, signedIn); w.Code != http.StatusNotFound {
			t.Errorf("GET %s on the local app: %d", target, w.Code)
		}
	}
	if w := call(local, "POST", "/share", body.Bytes(), with(posting, "Content-Type", mw.FormDataContentType())); w.Code != http.StatusNotFound {
		t.Errorf("POST /share on the local app: %d", w.Code)
	}
	if page := call(local, "GET", "/", nil, signedIn).Body.String(); strings.Contains(page, "manifest") || !strings.Contains(page, "/static/app.js") {
		t.Error("the local app's page names a manifest")
	}
}
