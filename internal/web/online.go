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
	"github.com/JonathanJiWu/ebook_sync/internal/store"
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

const (
	sessionCookie = "ebsync_session"
	knownCookie   = "ebsync_known" // marks a browser that has signed in before
	knownDays     = 400            // browsers keep no cookie for longer
)

// failures limits wrong passwords: after MaxFailures in FailureWindow, sign-in
// is refused until the oldest of them is that old. Behind a proxy every
// request seems to come from it, so there is one limit for everyone, except
// that each browser that has signed in before has its own: strangers who try
// passwords do not keep the owner out.
type failures struct {
	mu    sync.Mutex
	times map[string][]time.Time // by the browser's ID, or "" for all others
}

// MaxFailures and FailureWindow bound wrong passwords.
const (
	MaxFailures   = 10
	FailureWindow = 15 * time.Minute
)

// try counts a password as wrong until reset is called. If it may not be
// looked at, try returns how long to wait.
func (f *failures) try(browser string, now time.Time) time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	times := f.times[browser]
	for len(times) > 0 && now.Sub(times[0]) >= FailureWindow {
		times = times[1:]
	}
	if len(times) >= MaxFailures {
		return FailureWindow - now.Sub(times[0])
	}
	if f.times == nil {
		f.times = map[string][]time.Time{}
	}
	f.times[browser] = append(times, now)
	return 0
}

func (f *failures) reset(browser string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.times, browser)
}

func (o *Online) host() string {
	_, h, _ := strings.Cut(o.Origin, "://")
	return h
}

func (o *Online) secure() bool { return strings.HasPrefix(o.Origin, "https://") }

// sessionKey signs session cookies. It depends on the password, so changing
// the password ends every session.
func (s *Server) sessionKey() []byte { return s.key("session\x00" + s.Online.Password) }

// knownKey signs the cookie of a browser that has signed in before.
func (s *Server) knownKey() []byte { return s.key("known browser") }

func (s *Server) key(use string) []byte {
	m := hmac.New(sha256.New, []byte(s.Secret))
	m.Write([]byte("ebook_sync " + use))
	return m.Sum(nil)
}

func sign(key []byte, text string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(text))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// seal makes the value of a cookie: when it ends and its ID, signed.
func seal(key []byte, expires time.Time, id string) string {
	text := fmt.Sprintf("v1.%d.%s", expires.Unix(), id)
	return text + "." + sign(key, text)
}

// unseal reads such a value. Those of versions before 1.2 have no ID.
func unseal(key []byte, value string) (id string, expires int64, ok bool) {
	i := strings.LastIndexByte(value, '.')
	if i < 0 || subtle.ConstantTimeCompare([]byte(value[i+1:]), []byte(sign(key, value[:i]))) != 1 {
		return "", 0, false
	}
	text, _ := strings.CutPrefix(value[:i], "v1.")
	end, id, _ := strings.Cut(text, ".")
	expires, err := strconv.ParseInt(end, 10, 64)
	return id, expires, err == nil && time.Now().Unix() < expires
}

func (s *Server) sessionValue(expires time.Time) string {
	return seal(s.sessionKey(), expires, store.NewUUID())
}

const signedOutKey = "signed_out:" // and a session's ID; the value is when it ends

func (s *Server) signedIn(r *http.Request) bool {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return false
	}
	id, _, ok := unseal(s.sessionKey(), c.Value)
	if !ok {
		return false
	}
	var n int
	err = s.H.S.DB.QueryRow(`SELECT COUNT(*) FROM kv WHERE key = ?`, signedOutKey+id).Scan(&n)
	return err == nil && n == 0
}

// knownBrowser returns the ID of a browser that has signed in before, or "".
func (s *Server) knownBrowser(r *http.Request) string {
	c, err := r.Cookie(knownCookie)
	if err != nil {
		return ""
	}
	id, _, ok := unseal(s.knownKey(), c.Value)
	if !ok {
		return ""
	}
	return id
}

func (s *Server) markKnown(w http.ResponseWriter, browser string) {
	s.setCookie(w, knownCookie, seal(s.knownKey(), time.Now().AddDate(0, 0, knownDays), browser), knownDays)
}

// setCookie sets a cookie for a number of days, or clears it.
func (s *Server) setCookie(w http.ResponseWriter, name, value string, days int) {
	c := &http.Cookie{Name: name, Value: value, Path: "/", HttpOnly: true, Secure: s.Online.secure(), SameSite: http.SameSiteLaxMode, MaxAge: days * 24 * 3600}
	if value == "" {
		c.MaxAge = -1
	}
	http.SetCookie(w, c)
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
	case r.URL.Path == "/signin" && get:
		// A wrong password leaves this address in the browser.
		http.Redirect(w, r, "/", http.StatusSeeOther)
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
	if r.URL.Path == "/" && get && s.knownBrowser(r) == "" {
		s.markKnown(w, store.NewUUID()) // signed in with a version before 1.2
	}
	takeYourTime(w)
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
// from its page.
func (s *Server) shareFallback(w http.ResponseWriter, r *http.Request) {
	if s.signedIn(r) {
		takeYourTime(w)
		readAway(r)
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
	r.Body = http.MaxBytesReader(w, r.Body, 1<<14)
	if err := r.ParseForm(); err != nil || len(r.PostForm.Get("password")) > 1024 {
		s.signInPage(w, http.StatusBadRequest, "Type the password.")
		return
	}
	// The form is read before the try is counted: one that is still arriving
	// must not get in before the count of those that arrive with it.
	now, browser := time.Now(), s.knownBrowser(r)
	if d := o.fails.try(browser, now); d > 0 {
		s.signInPage(w, http.StatusTooManyRequests, "Too many wrong passwords. "+tryAgainIn(d))
		return
	}
	if !samePassword(r.PostForm.Get("password"), o.Password) {
		s.H.Log.Warn("wrong password at sign-in")
		s.signInPage(w, http.StatusUnauthorized, "That is not the password.")
		return
	}
	o.fails.reset(browser)
	if browser == "" {
		browser = store.NewUUID()
	}
	s.setCookie(w, sessionCookie, s.sessionValue(now.AddDate(0, 0, SessionDays)), SessionDays)
	s.markKnown(w, browser)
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
	s.setCookie(w, sessionCookie, "", 0)
	// The session ends here too, not only in this browser: it is remembered
	// until it would have ended by itself.
	c, err := r.Cookie(sessionCookie)
	if err == nil {
		id, expires, _ := unseal(s.sessionKey(), c.Value)
		err = store.KVSet(s.H.S.DB, signedOutKey+id, strconv.FormatInt(expires, 10))
	}
	if err != nil {
		fail(w, err)
		return
	}
	_, _ = s.H.S.DB.Exec(`DELETE FROM kv WHERE key LIKE ? AND CAST(value AS INTEGER) < ?`, signedOutKey+"%", time.Now().Unix())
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
<title>ebook_sync</title><link rel="icon" href="/static/icon.svg" type="image/svg+xml"><link rel="stylesheet" href="%s"></head>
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
</body></html>`, ownAddresses()["/static/app.css"], wrong, msg)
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
		DeviceID     string `json:"device_id"`
	}
	if err := readJSON(r, 1<<16, &in); err != nil {
		fail(w, err)
		return
	}
	if err := s.H.FinishBrowserUnpair(in.Serial, in.RestoredFrom, in.DeviceID); err != nil {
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
