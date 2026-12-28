package web

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/hub"
	"github.com/JonathanJiWu/ebook_sync/internal/pairing"
	"github.com/JonathanJiWu/ebook_sync/internal/pipeline"
)

// Online configures the app of an online hub (ebsync host): it is served
// with the Kobo's endpoint on one public address, and asks for a password.
type Online struct {
	Origin   string // the public address, as hub.ParseOrigin returns it
	Password string

	fails failures
}

// MinPasswordLength is the shortest password an online hub accepts.
const MinPasswordLength = 12

// SessionDays is how long a sign-in lasts.
const SessionDays = 30

const sessionCookie = "ebsync_session"

// failures limits wrong passwords: after MaxFailures in FailureWindow, sign-in
// is refused until the oldest of them is that old. The limit is for the
// whole server, as behind a proxy every request seems to come from it.
type failures struct {
	mu    sync.Mutex
	times []time.Time
}

// MaxFailures and FailureWindow bound wrong passwords.
const (
	MaxFailures   = 10
	FailureWindow = 15 * time.Minute
)

func (f *failures) prune(now time.Time) {
	for len(f.times) > 0 && now.Sub(f.times[0]) >= FailureWindow {
		f.times = f.times[1:]
	}
}

// wait is how long until sign-in is allowed again; 0 if it is.
func (f *failures) wait(now time.Time) time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prune(now)
	if len(f.times) < MaxFailures {
		return 0
	}
	return FailureWindow - now.Sub(f.times[0])
}

func (f *failures) add(now time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prune(now)
	f.times = append(f.times, now)
}

func (f *failures) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.times = nil
}

func (o *Online) host() string {
	_, h, _ := strings.Cut(o.Origin, "://")
	return h
}

func (o *Online) secure() bool { return strings.HasPrefix(o.Origin, "https://") }

// sessionKey signs session cookies. It depends on the password, so changing
// the password ends every session.
func (s *Server) sessionKey() []byte {
	m := hmac.New(sha256.New, []byte(s.Secret))
	m.Write([]byte("ebook_sync session\x00" + s.Online.Password))
	return m.Sum(nil)
}

func (s *Server) sessionValue(expires time.Time) string {
	payload := "v1." + strconv.FormatInt(expires.Unix(), 10)
	m := hmac.New(sha256.New, s.sessionKey())
	m.Write([]byte(payload))
	return payload + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func (s *Server) signedIn(r *http.Request) bool {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return false
	}
	i := strings.LastIndexByte(c.Value, '.')
	if i < 0 {
		return false
	}
	payload, sig := c.Value[:i], c.Value[i+1:]
	exp, ok := strings.CutPrefix(payload, "v1.")
	if !ok {
		return false
	}
	t, err := strconv.ParseInt(exp, 10, 64)
	if err != nil || time.Now().Unix() >= t {
		return false
	}
	m := hmac.New(sha256.New, s.sessionKey())
	m.Write([]byte(payload))
	want := base64.RawURLEncoding.EncodeToString(m.Sum(nil))
	return subtle.ConstantTimeCompare([]byte(sig), []byte(want)) == 1
}

func (s *Server) setSession(w http.ResponseWriter, expires time.Time, value string) {
	maxAge := int(time.Until(expires).Seconds())
	if value == "" {
		maxAge = -1
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: value, Path: "/", HttpOnly: true, Secure: s.Online.secure(),
		SameSite: http.SameSiteLaxMode, MaxAge: maxAge})
}

func samePassword(a, b string) bool {
	ha, hb := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(ha[:], hb[:]) == 1
}

// serveOnline is ServeHTTP for an online hub. The Kobo's requests go to
// the gateway, which checks the device's token; the app needs a signed-in
// session, the public host (against DNS rebinding) and, for requests that
// change something, the X-EBS header and a same-origin Origin (against
// CSRF).
func (s *Server) serveOnline(w http.ResponseWriter, r *http.Request) {
	o := s.Online
	if strings.HasPrefix(r.URL.Path, "/kobo/") {
		s.H.G.ServeHTTP(w, r)
		return
	}
	if r.URL.Path == "/healthz" {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "ok\n")
		return
	}
	if r.Host != o.host() {
		http.Error(w, fmt.Sprintf("This ebook_sync server answers at %s, not at %s. A proxy in front of it must pass on the Host header it was asked for.", o.Origin, r.Host), http.StatusMisdirectedRequest)
		return
	}
	securityHeaders(w)
	if o.secure() {
		w.Header().Set("Strict-Transport-Security", "max-age=31536000")
	}
	get := r.Method == http.MethodGet || r.Method == http.MethodHead
	switch {
	case r.URL.Path == "/signin" && r.Method == http.MethodPost:
		s.signIn(w, r)
		return
	case strings.HasPrefix(r.URL.Path, "/static/") && get:
		// The app's own files: the sign-in page uses its style sheet.
		s.mux.ServeHTTP(w, r)
		return
	case appFiles[r.URL.Path] != "" && get:
		// The browser asks for the manifest without the session cookie.
		serveAppFile(w, r)
		return
	case r.URL.Path == "/share" && r.Method == http.MethodPost:
		s.shareFallback(w, r)
		return
	}
	if !s.signedIn(r) {
		if r.URL.Path == "/" && get {
			s.signInPage(w, http.StatusUnauthorized, "")
			return
		}
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Sign in again.", "signin": "/"})
		return
	}
	if !get {
		if r.Header.Get("X-EBS") != "1" {
			http.Error(w, "missing X-EBS header", http.StatusForbidden)
			return
		}
		if og := r.Header.Get("Origin"); og != "" && og != o.Origin {
			http.Error(w, "cross-origin request refused", http.StatusForbidden)
			return
		}
	}
	s.mux.ServeHTTP(w, r)
}

// appFiles make the online app installable on a phone, with Share, then
// ebook_sync, in other apps: its manifest, and its service worker (sw.js),
// which takes what is shared. They are served at the root, as a service
// worker sees only the requests under the folder it is served from.
var appFiles = map[string]string{
	"/manifest.webmanifest": "application/manifest+json",
	"/sw.js":                "text/javascript; charset=utf-8",
}

func serveAppFile(w http.ResponseWriter, r *http.Request) {
	b, err := static.ReadFile("static" + r.URL.Path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", appFiles[r.URL.Path])
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(b)
}

// appHead goes in the app's page online: the manifest, an icon for iPhones'
// home screens, and the colour of a phone's status bar.
const appHead = `<link rel="manifest" href="/manifest.webmanifest">
<link rel="apple-touch-icon" href="/static/icon-maskable-192.png">
<meta name="theme-color" content="#f5f4f0" media="(prefers-color-scheme: light)">
<meta name="theme-color" content="#141413" media="(prefers-color-scheme: dark)">
`

// shareFallback answers a book shared with the installed app that the
// service worker did not take, as when the browser's data for the site was
// cleared: the app then asks to share it again. The book is not added here.
// Books are added only by the app's own requests, which show that they come
// from its page. What was sent is read, when signed in, only so that the
// browser gets this answer rather than a connection closed in mid-upload.
func (s *Server) shareFallback(w http.ResponseWriter, r *http.Request) {
	if s.signedIn(r) {
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, pipeline.MaxSourceBytes))
	}
	http.Redirect(w, r, "/?share=failed", http.StatusSeeOther)
}

func (s *Server) signIn(w http.ResponseWriter, r *http.Request) {
	o := s.Online
	// A form sends "null" as its Origin when its page's referrer policy
	// hides the referrer: the password is what counts here.
	if og := r.Header.Get("Origin"); og != "" && og != "null" && og != o.Origin {
		http.Error(w, "cross-origin request refused", http.StatusForbidden)
		return
	}
	now := time.Now()
	if d := o.fails.wait(now); d > 0 {
		s.signInPage(w, http.StatusTooManyRequests, "Too many wrong passwords. "+tryAgainIn(d))
		return
	}
	if err := r.ParseForm(); err != nil || len(r.PostForm.Get("password")) > 1024 {
		s.signInPage(w, http.StatusBadRequest, "Type the password.")
		return
	}
	if !samePassword(r.PostForm.Get("password"), o.Password) {
		o.fails.add(now)
		s.H.Log.Warn("wrong password at sign-in")
		s.signInPage(w, http.StatusUnauthorized, "That is not the password.")
		return
	}
	o.fails.reset()
	exp := now.Add(SessionDays * 24 * time.Hour)
	s.setSession(w, exp, s.sessionValue(exp))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// tryAgainIn says how long to wait, in minutes rounded up.
func tryAgainIn(d time.Duration) string {
	if m := int(math.Ceil(d.Minutes())); m > 1 {
		return fmt.Sprintf("Try again in %d minutes.", m)
	}
	return "Try again in a minute."
}

func (s *Server) signOut(w http.ResponseWriter, r *http.Request) {
	if s.Online == nil {
		http.NotFound(w, r)
		return
	}
	s.setSession(w, time.Time{}, "")
	writeJSON(w, http.StatusOK, map[string]string{"signin": "/"})
}

// signInPage asks for the password. It has no script, and its style comes
// from the app's style sheet: the Content-Security-Policy allows nothing
// inline.
func (s *Server) signInPage(w http.ResponseWriter, status int, problem string) {
	msg, wrong := "", ""
	if problem != "" {
		msg = `<p id="signin-error" class="error-text" role="alert">` + html.EscapeString(problem) + `</p>`
		wrong = ` aria-invalid="true" aria-describedby="signin-error"`
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	// With no-referrer, the form would send "null" as its Origin.
	w.Header().Set("Referrer-Policy", "same-origin")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><meta name="color-scheme" content="light dark">
<title>ebook_sync</title><link rel="icon" href="/static/icon.svg" type="image/svg+xml"><link rel="stylesheet" href="/static/app.css"></head>
<body class="signin-page">
<main class="signin panel">
<h1><img src="/static/icon.svg" alt="" width="28" height="28"> ebook_sync</h1>
<form method="post" action="/signin">
<label class="field" for="password"><span>Password</span><small>The password set for this server.</small></label>
<input id="password" name="password" type="password" autocomplete="current-password" required autofocus%s>
%s
<div class="row-actions end"><button class="btn primary" type="submit">Sign in</button></div>
</form>
</main>
<footer class="signin-foot muted small">Not affiliated with Rakuten Kobo.</footer>
</body></html>`, wrong, msg)
}

// ---- pairing in the browser ----

// readJSON decodes a request body of at most limit bytes.
func readJSON(r *http.Request, limit int64, v any) error {
	err := json.NewDecoder(io.LimitReader(r.Body, limit)).Decode(v)
	if err != nil {
		return fmt.Errorf("bad request: %w", err)
	}
	return nil
}

// maxKoboRequest bounds what the browser sends about a Kobo: its settings
// file and pairing backups, each at most pairing.MaxConfBytes, base64.
const maxKoboRequest = 16 << 20

func (s *Server) onlineOnly(w http.ResponseWriter, r *http.Request) bool {
	if s.Online == nil {
		http.NotFound(w, r)
		return false
	}
	return true
}

func (s *Server) koboInspect(w http.ResponseWriter, r *http.Request) {
	if !s.onlineOnly(w, r) {
		return
	}
	var k hub.BrowserKobo
	if err := readJSON(r, maxKoboRequest, &k); err != nil {
		fail(w, err)
		return
	}
	v, err := pairing.ParseVersion([]byte(k.Version))
	if err != nil {
		fail(w, err)
		return
	}
	st, dev := s.H.ConfStatus(k.Conf)
	if len(k.Conf) == 0 {
		st = "unknown"
	}
	writeJSON(w, http.StatusOK, volumeView{Volume: v, Pairing: st, DeviceID: dev, Tested: v.LibraTwo(), Verified: v.FirmwareMajor() == 4})
}

func (s *Server) koboPair(w http.ResponseWriter, r *http.Request) {
	if !s.onlineOnly(w, r) {
		return
	}
	var in struct {
		hub.BrowserKobo
		Force bool `json:"force"`
	}
	if err := readJSON(r, maxKoboRequest, &in); err != nil {
		fail(w, err)
		return
	}
	plan, err := s.H.PlanBrowserPair(in.BrowserKobo, in.Force)
	if errors.Is(err, hub.ErrUnverifiedFirmware) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "needs_force": true})
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

func (s *Server) koboPairStep(w http.ResponseWriter, r *http.Request) {
	if !s.onlineOnly(w, r) {
		return
	}
	id := r.PathValue("id")
	switch r.PathValue("step") {
	case "done":
		var in struct {
			Backup string `json:"backup"`
		}
		if err := readJSON(r, 1<<16, &in); err != nil {
			fail(w, err)
			return
		}
		res, err := s.H.FinishBrowserPair(id, in.Backup)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
	case "cancel":
		if err := s.H.CancelBrowserPair(id); err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) koboUnpair(w http.ResponseWriter, r *http.Request) {
	if !s.onlineOnly(w, r) {
		return
	}
	var in struct {
		hub.BrowserKobo
		Backups []hub.BackupFile `json:"backups"`
	}
	if err := readJSON(r, maxKoboRequest, &in); err != nil {
		fail(w, err)
		return
	}
	plan, err := s.H.PlanBrowserUnpair(in.BrowserKobo, in.Backups)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

func (s *Server) koboUnpairDone(w http.ResponseWriter, r *http.Request) {
	if !s.onlineOnly(w, r) {
		return
	}
	var in struct {
		Serial       string `json:"serial"`
		RestoredFrom string `json:"restored_from"`
	}
	if err := readJSON(r, 1<<16, &in); err != nil {
		fail(w, err)
		return
	}
	if err := s.H.FinishBrowserUnpair(in.Serial, in.RestoredFrom); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

func (s *Server) koboManual(w http.ResponseWriter, r *http.Request) {
	if !s.onlineOnly(w, r) {
		return
	}
	id, ep, err := s.H.ManualPair()
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"device_id": id, "endpoint": ep, "store_endpoint": pairing.StoreEndpoint})
}

func (s *Server) onlineCheck(w http.ResponseWriter, r *http.Request) {
	if !s.onlineOnly(w, r) {
		return
	}
	writeJSON(w, http.StatusOK, s.H.CheckOrigin(r.Context()))
}
