// Package web is the local app UI, served on loopback only. Requests need
// the secret cookie set by the login link "ebsync serve" prints; the Host
// header must be a loopback name (against DNS rebinding); state-changing
// requests need the X-EBS header and a same-origin Origin (against CSRF).
package web

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/cover"
	"github.com/JonathanJiWu/ebook_sync/internal/desktop"
	"github.com/JonathanJiWu/ebook_sync/internal/gateway"
	"github.com/JonathanJiWu/ebook_sync/internal/hub"
	"github.com/JonathanJiWu/ebook_sync/internal/library"
	"github.com/JonathanJiWu/ebook_sync/internal/model"
	"github.com/JonathanJiWu/ebook_sync/internal/pairing"
	"github.com/JonathanJiWu/ebook_sync/internal/pipeline"
	"github.com/JonathanJiWu/ebook_sync/internal/store"
	"github.com/JonathanJiWu/ebook_sync/internal/watch"
)

//go:embed static
var static embed.FS

const cookieName = "ebsync"

// Server is the UI's http.Handler.
type Server struct {
	H       *hub.Hub
	Secret  string
	Port    int
	Version string
	// OpenFolder shows a folder in the file manager (replaced in tests).
	OpenFolder func(dir string) error
	// Online, if set, serves the app of an online hub instead of the local
	// one: with the Kobo's endpoint, at a public address, behind a password.
	Online *Online
	mux    *http.ServeMux

	listMu sync.Mutex
	list   map[string]bookView // see bookViews
}

// New creates the UI server.
func New(h *hub.Hub, secret string, port int) *Server {
	s := &Server{H: h, Secret: secret, Port: port, Version: "dev", OpenFolder: desktop.OpenFolder, mux: http.NewServeMux()}
	m := s.mux
	m.HandleFunc("GET /{$}", s.packed(s.index))
	m.HandleFunc("GET /static/", s.packed(ownFile))
	m.HandleFunc("GET /api/state", s.packed(s.state))
	m.HandleFunc("GET /api/events", s.events)
	m.HandleFunc("GET /api/books/{id}", s.packed(s.book))
	m.HandleFunc("GET /api/books/{id}/file", s.bookFile)
	m.HandleFunc("GET /api/covers/{sha}", s.coverThumb)
	m.HandleFunc("POST /api/books", s.upload)
	m.HandleFunc("POST /api/books/{id}/{action}", s.bookAction)
	m.HandleFunc("POST /api/books/{id}/devices/{dev}/{action}", s.deviceBookAction)
	m.HandleFunc("POST /api/intake/{id}", s.intakeDecision)
	m.HandleFunc("POST /api/missing/forget", s.forgetMissing)
	m.HandleFunc("POST /api/refused/dismiss", s.dismissRefused)
	m.HandleFunc("POST /api/devices/{id}/forget", s.forgetDevice)
	m.HandleFunc("GET /api/volumes", s.localOnly(s.volumes))
	m.HandleFunc("POST /api/pair", s.localOnly(s.pair))
	m.HandleFunc("POST /api/unpair", s.localOnly(s.unpair))
	m.HandleFunc("POST /api/settings", s.settings)
	m.HandleFunc("POST /api/open", s.localOnly(s.open))
	m.HandleFunc("POST /api/kobo/inspect", s.koboInspect)
	m.HandleFunc("POST /api/kobo/pair", s.koboPair)
	m.HandleFunc("POST /api/kobo/pair/{id}/{step}", s.koboPairStep)
	m.HandleFunc("POST /api/kobo/unpair", s.koboUnpair)
	m.HandleFunc("POST /api/kobo/unpair/done", s.koboUnpairDone)
	m.HandleFunc("POST /api/kobo/manual", s.koboManual)
	m.HandleFunc("POST /api/online/check", s.onlineCheck)
	m.HandleFunc("POST /api/signout", s.signOut)
	return s
}

// localOnly is for what only the app on the user's own computer can do:
// find a Kobo on its USB ports, or open a folder on its screen.
func (s *Server) localOnly(f http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.Online != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "ebook_sync runs online: this is done in the browser"})
			return
		}
		f(w, r)
	}
}

func (s *Server) allowedHost(h string) bool {
	p := strconv.Itoa(s.Port)
	return h == "127.0.0.1:"+p || h == "localhost:"+p || h == "[::1]:"+p
}

func securityHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
}

// ServeHTTP applies the access checks, then routes.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.Online != nil {
		s.serveOnline(w, r)
		return
	}
	if !s.allowedHost(r.Host) {
		http.Error(w, "forbidden host", http.StatusForbidden)
		return
	}
	securityHeaders(w)
	if k := r.URL.Query().Get("k"); k != "" && r.Method == http.MethodGet && r.URL.Path == "/" {
		if subtle.ConstantTimeCompare([]byte(k), []byte(s.Secret)) == 1 {
			http.SetCookie(w, &http.Cookie{Name: cookieName, Value: s.Secret, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode,
				Expires: time.Now().AddDate(1, 0, 0)})
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
	}
	c, err := r.Cookie(cookieName)
	if err != nil || subtle.ConstantTimeCompare([]byte(c.Value), []byte(s.Secret)) != 1 {
		if r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, signInPage)
			return
		}
		http.Error(w, "sign in again: start ebook_sync, which opens the app for you", http.StatusUnauthorized)
		return
	}
	takeYourTime(w)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if r.Header.Get("X-EBS") != "1" {
			http.Error(w, "missing X-EBS header", http.StatusForbidden)
			return
		}
		if o := r.Header.Get("Origin"); o != "" {
			u, err := url.Parse(o)
			if err != nil || !s.allowedHost(u.Host) {
				http.Error(w, "cross-origin request refused", http.StatusForbidden)
				return
			}
		}
	}
	s.mux.ServeHTTP(w, r)
}

// takeYourTime lifts the limit on how long a request may take to arrive, for
// one of a signed-in browser's (see arrivalTime in package hub).
func takeYourTime(w http.ResponseWriter) {
	_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
}

// signInPage is shown without the login cookie. It has no script or style,
// which the Content-Security-Policy would block anyway.
const signInPage = `<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>ebook_sync</title></head>
<body><main>
<h1>ebook_sync</h1>
<p>This page opens from ebook_sync itself, which signs you in.</p>
<ul>
<li>On Windows, double-click <b>ebsync.exe</b> again. If ebook_sync is already running, it opens this app in your browser.</li>
<li>From a terminal, run <code>ebsync</code>, or open the link that <code>ebsync serve</code> printed.</li>
</ul>
</main></body></html>`

// ownAddresses are those of the app's script and style, with a mark made from
// what is in them. A browser that brings its tabs back asks for the page again,
// but takes what the page names from its cache: after an update, the new page
// would run the old script.
var ownAddresses = sync.OnceValue(func() map[string]string {
	addresses := map[string]string{}
	for _, name := range []string{"/static/app.js", "/static/app.css"} {
		b, _ := static.ReadFile(name[1:])
		sum := sha256.Sum256(b)
		addresses[name] = name + "?v=" + hex.EncodeToString(sum[:8])
	}
	return addresses
})

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	b, _ := static.ReadFile("static/index.html")
	for name, address := range ownAddresses() {
		b = bytes.Replace(b, []byte(`"`+name+`"`), []byte(`"`+address+`"`), 1)
	}
	if s.Online != nil {
		// Only the online app can be installed: the local one has no manifest.
		b = bytes.Replace(b, []byte("</head>"), []byte(appHead+"</head>"), 1)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b)
}

// fileTypes are the types of the app's own files. Go would ask Windows for them,
// and what other programs left there can be wrong: a browser takes no script or
// style that is called anything else.
var fileTypes = map[string]string{
	".css": "text/css; charset=utf-8",
	".js":  "text/javascript; charset=utf-8",
	".png": "image/png",
	".svg": "image/svg+xml",
}

var ownFiles = http.FileServerFS(static)

// ownFile serves one of the app's own files.
func ownFile(w http.ResponseWriter, r *http.Request) {
	if kind := fileTypes[path.Ext(r.URL.Path)]; kind != "" {
		w.Header().Set("Content-Type", kind)
	}
	w.Header().Set("Cache-Control", "no-cache")
	if r.URL.RequestURI() == ownAddresses()[r.URL.Path] {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	}
	ownFiles.ServeHTTP(w, r)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, err error) {
	status, text := http.StatusBadRequest, err.Error()
	switch {
	case errors.Is(err, library.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, library.ErrNeedsConfirm):
		status = http.StatusConflict
	case store.Full(err):
		status, text = http.StatusInsufficientStorage, "The disk with your library is full. Make some room on it, then try again."
	case store.Busy(err):
		status, text = http.StatusServiceUnavailable, "Another program is using the library. Try again when it is done."
	}
	writeJSON(w, status, map[string]string{"error": text})
}

// ---- views ----

type deviceView struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Serial      string            `json:"serial"`
	Model       string            `json:"model"`
	Firmware    string            `json:"firmware"`
	Endpoint    string            `json:"endpoint"`
	CreatedAt   string            `json:"created_at"`
	BoundAt     string            `json:"bound_at"`
	LastContact string            `json:"last_contact"`
	LastSync    string            `json:"last_sync"`
	LastIP      string            `json:"last_ip"`
	Baseline    *pairing.Baseline `json:"baseline,omitempty"`
	// Host is the address the Kobo was told to use. AddressOK is false
	// when this computer no longer has it (a new address from the router).
	Host      string `json:"host"`
	AddressOK bool   `json:"address_ok"`
	// StoreWait: the Kobo tried to sync, but has never finished a Sync
	// because the Kobo store could not be reached from this computer, and
	// the hub needs it once first.
	StoreWait bool `json:"store_wait,omitempty"`
}

type bookDeviceView struct {
	DeviceID   string `json:"device_id"`
	Device     string `json:"device"`
	State      string `json:"state"`
	Label      string `json:"label"`
	HoldReason string `json:"hold_reason,omitempty"`
	Reading    string `json:"reading,omitempty"`
	CanSend    bool   `json:"can_send_again,omitempty"`
	CanRemove  bool   `json:"can_remove,omitempty"`
	Held       bool   `json:"held,omitempty"`
	PlaceSafe  bool   `json:"place_safe,omitempty"`
	MetaWaits  bool   `json:"metadata_waits,omitempty"`
}

type bookView struct {
	ID         string           `json:"id"`
	Title      string           `json:"title"`
	Authors    string           `json:"authors"`
	Series     string           `json:"series,omitempty"`
	Rev        int              `json:"rev"`
	ContentRev int              `json:"content_rev"`
	Format     string           `json:"format"`
	Size       int64            `json:"size"`
	Cover      string           `json:"cover,omitempty"`
	Status     string           `json:"status"`
	UpdatedAt  string           `json:"updated_at"`
	Validation string           `json:"validation"`
	Warnings   int              `json:"warnings"`
	PushPolicy string           `json:"push_policy"`
	Renderer   string           `json:"renderer_pref"`
	UserHold   string           `json:"user_hold,omitempty"`
	Restorable string           `json:"restorable_until,omitempty"`
	Devices    []bookDeviceView `json:"devices"`
}

func (s *Server) devices() ([]deviceView, error) {
	// Left out until the Kobo syncs: a pairing in the browser that the
	// browser has not confirmed, and an address shown for typing in by hand
	// once a newer one was shown or a Kobo set up by hand has synced since.
	rows, err := s.H.S.DB.Query(`SELECT device_id, name, serial, model, firmware, endpoint_url, created_at, COALESCE(bound_at,''),
		COALESCE(last_contact_at,''), COALESCE(last_sync_at,''), COALESCE(last_ip,''), COALESCE(baseline_json,''),
		CASE WHEN last_sync_at IS NULL THEN EXISTS (SELECT 1 FROM events e WHERE e.device_id = devices.device_id AND e.kind = 'store_unreachable') ELSE 0 END
		FROM devices WHERE revoked = 0
		AND NOT (bound_at IS NULL AND EXISTS (SELECT 1 FROM kv WHERE kv.key = 'pending_pair:' || devices.device_id))
		AND NOT (bound_at IS NULL AND EXISTS (SELECT 1 FROM kv WHERE kv.key = 'manual_pair:' || devices.device_id)
			AND EXISTS (SELECT 1 FROM devices o JOIN kv ON kv.key = 'manual_pair:' || o.device_id
				WHERE o.device_id != devices.device_id AND (o.rowid > devices.rowid OR o.bound_at > devices.created_at)))
		ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []deviceView
	var addrs []string
	addrsLoaded := false
	for rows.Next() {
		var d deviceView
		var bl string
		if err := rows.Scan(&d.ID, &d.Name, &d.Serial, &d.Model, &d.Firmware, &d.Endpoint, &d.CreatedAt, &d.BoundAt,
			&d.LastContact, &d.LastSync, &d.LastIP, &bl, &d.StoreWait); err != nil {
			return nil, err
		}
		if bl != "" {
			var b pairing.Baseline
			if json.Unmarshal([]byte(bl), &b) == nil {
				d.Baseline = &b
			}
		}
		if u, err := url.Parse(d.Endpoint); err == nil && s.Online != nil {
			// Online, the Kobo must still use the server's public address.
			d.Host = u.Host
			d.AddressOK = u.Scheme+"://"+u.Host == s.Online.Origin
		} else if err == nil {
			d.Host = u.Hostname()
			if !addrsLoaded {
				addrs, addrsLoaded = pairing.LANAddresses(), true
			}
			d.AddressOK = slices.Contains(addrs, d.Host)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func authors(m model.Metadata) string { return strings.Join(m.AuthorNames(), ", ") }

// recordView is what a book's record says about it.
func recordView(r *model.RevisionRecord) bookView {
	v := bookView{ID: r.BookID, Title: r.Metadata.Title, Authors: authors(r.Metadata), Rev: r.Rev, ContentRev: r.ContentRev,
		Format: r.Artifact.Format, Size: r.Artifact.Size, Validation: r.Validation.Status}
	for _, f := range r.Validation.Findings {
		if f.Severity == model.SevWarn {
			v.Warnings++
		}
	}
	if r.Metadata.Series != nil {
		v.Series = r.Metadata.Series.Name
		if r.Metadata.Series.Index != nil {
			v.Series += fmt.Sprintf(" #%g", *r.Metadata.Series.Index)
		}
	}
	if r.Cover != nil {
		v.Cover = "/api/covers/" + r.Cover.SHA256
	}
	return v
}

// withRow adds what the library says about the book.
func (v bookView) withRow(l *library.Library, b *library.Row) bookView {
	v.Status, v.UpdatedAt, v.PushPolicy = b.Status, b.UpdatedAt, b.PushPolicy
	v.Renderer, v.UserHold, v.Restorable = b.RendererPref, b.UserHold, l.RestorableUntil(b)
	v.Devices = []bookDeviceView{}
	if v.PushPolicy == "" {
		v.PushPolicy = model.PushDeferIfReading
	}
	return v
}

// bookViews returns what the app shows of these books. It keeps what comes
// from the record of a book's current version, which never changes: with
// thousands of books, reading the records takes a second, and the app looks
// again after every change.
func (s *Server) bookViews(books []*library.Row) map[string]*bookView {
	s.listMu.Lock()
	defer s.listMu.Unlock()
	views, list := make(map[string]*bookView, len(books)), make(map[string]bookView, len(books))
	for _, b := range books {
		v, ok := s.list[b.BookID]
		if !ok || v.Rev != b.CurrentRev {
			read, err := s.H.L.Read(nil, b)
			if err != nil {
				s.H.Log.Error("a book cannot be shown", "book", b.BookID, "err", err)
				continue
			}
			v = recordView(read.Rec)
		}
		list[b.BookID] = v
		v = v.withRow(s.H.L, b)
		views[b.BookID] = &v
	}
	s.list = list
	return views
}

// maybeFull is how many downloads break off before the app says that the Kobo
// may be full (plan section 6.2, F20).
const maybeFull = 3

// deviceStatus fills each book's per-device delivery status (plan section
// 2.5), with the new-book cap's batching.
func (s *Server) deviceStatus(views map[string]*bookView, devs []deviceView, books *library.Catalog) error {
	newBookCap := s.H.G.NewBookCap()
	for _, d := range devs {
		st, err := s.H.L.DeviceStateOf(nil, books, d.ID)
		if err != nil {
			return err
		}
		brokenOff := 0
		for _, led := range st.Ledger {
			if led.State == "acked" && led.DownloadState == "interrupted" {
				brokenOff += led.Interrupted
			}
		}
		var waitingNew []*library.Entry
		for _, e := range st.Entries {
			if e.NeedsNew && e.Policy == library.PolicyDeliver {
				waitingNew = append(waitingNew, e)
			}
		}
		sort.Slice(waitingNew, func(i, j int) bool { return waitingNew[i].ChangeSeq < waitingNew[j].ChangeSeq })
		nextBatch := map[string]bool{}
		for i, e := range waitingNew {
			if i < newBookCap {
				nextBatch[e.Book.BookID] = true
			}
		}
		for _, e := range st.Entries {
			v := views[e.Book.BookID]
			if v == nil {
				continue
			}
			bd := bookDeviceView{DeviceID: d.ID, Device: d.Name, HoldReason: e.HoldReason, PlaceSafe: e.PlaceSafe, MetaWaits: e.MetadataWaits, CanRemove: true}
			if rs := e.Reading; rs != nil && rs.Status != "" {
				bd.Reading = rs.Status
				if rs.Progress > 0 {
					bd.Reading += fmt.Sprintf(" · %.0f%%", rs.Progress*100)
				}
			}
			switch {
			case e.NeedsNew && e.Policy != library.PolicyDeliver:
				bd.State, bd.Label, bd.Held = "held", "Held", true
			case e.NeedsNew && nextBatch[e.Book.BookID]:
				bd.State, bd.Label = "waiting", "Arrives at the next Sync"
			case e.NeedsNew:
				bd.State, bd.Label = "waiting_cap", fmt.Sprintf("Arrives at a later Sync (%d new books per Sync)", newBookCap)
			case e.NeedsContent && e.Policy != library.PolicyDeliver:
				bd.State, bd.Label, bd.Held = "update_held", fmt.Sprintf("Version %d held back", e.Book.CurrentRev), true
			case e.NeedsContent && e.Book.CurrentRev == 1: // it was paired again before it downloaded the book
				bd.State, bd.Label = "waiting", "Arrives at the next Sync"
			case e.NeedsContent:
				bd.State, bd.Label = "update_waiting", fmt.Sprintf("Version %d arrives at the next Sync", e.Book.CurrentRev)
				if e.PlaceSafe {
					bd.Label += "; your place is safe"
				}
			case e.NeedsMetadata:
				bd.State, bd.Label = "metadata_waiting", "New title or cover arrives at the next Sync"
			default:
				led := e.Ledger
				// The version is worth showing only once there is more than one.
				ver := ""
				if e.Book.CurrentRev > 1 {
					ver = fmt.Sprintf(" (version %d)", led.DeliveredRev)
				}
				switch {
				case led.DownloadState == "complete" && led.DownloadedContentRev == e.Book.ContentRev && led.OpenedAt != "":
					bd.State, bd.Label = "opened", "Opened on Kobo"+ver
				case led.DownloadState == "complete" && led.DownloadedContentRev == e.Book.ContentRev:
					bd.State, bd.Label = "downloaded", "On Kobo"+ver
				case led.DownloadState == "interrupted" && brokenOff >= maybeFull:
					bd.State, bd.Label = "interrupted", "On Kobo; the download was interrupted again and again. Your Kobo may be full"
				case led.DownloadState == "interrupted":
					bd.State, bd.Label = "interrupted", "On Kobo; the download was interrupted. Tap the book to try again"
				default:
					bd.State, bd.Label = "on_kobo", "On Kobo; tap the book to download it"
				}
			}
			v.Devices = append(v.Devices, bd)
		}
		for id, led := range st.Ledger {
			v := views[id]
			if v == nil || v.Status != "active" {
				continue
			}
			switch {
			case led.State == "removed_on_kobo":
				v.Devices = append(v.Devices, bookDeviceView{DeviceID: d.ID, Device: d.Name, State: "removed_on_kobo", Label: "Removed on the Kobo", CanSend: true})
			case led.Excluded:
				label := "Removed from the Kobo"
				if led.State == "acked" {
					label = "Leaves the Kobo at the next Sync"
				}
				v.Devices = append(v.Devices, bookDeviceView{DeviceID: d.ID, Device: d.Name, State: "excluded", Label: label, CanSend: true})
			}
		}
	}
	return nil
}

type stateView struct {
	Books   []bookView          `json:"books"`
	Trash   []bookView          `json:"trash"`
	Intake  []library.IntakeRow `json:"intake"`
	Missing []watch.Missing     `json:"missing"`
	Refused []watch.Refused     `json:"refused"` // the latest maxRefused
	Devices []deviceView        `json:"devices"`
	Events  []library.EventRow  `json:"events"`
	Folder  string              `json:"folder"`
	Ports   [2]int              `json:"ports"`

	Version      string        `json:"version"`
	Platform     string        `json:"platform"`
	DataDir      string        `json:"data_dir"`
	Addresses    []string      `json:"addresses"` // this computer's LAN addresses
	Settings     hub.Settings  `json:"settings"`
	Watching     bool          `json:"watching"`
	WatchError   string        `json:"watch_error,omitempty"`
	RefusedCount int           `json:"refused_count"`
	DiskLeftMB   *int64        `json:"disk_left_mb,omitempty"` // only when it is little
	TrashDays    int           `json:"trash_days"`
	Limits       settingLimits `json:"limits"`
	// Online is set when ebook_sync runs online.
	Online *onlineView `json:"online,omitempty"`
}

type onlineView struct {
	Origin string `json:"origin"`
	// Check is the last check that a Kobo can sync through the public
	// address, or nil before the first one.
	Check *gateway.OriginCheck `json:"check"`
}

type settingLimits struct {
	MaxNewBookCap int `json:"max_new_book_cap"`
	MaxUploadMB   int `json:"max_upload_mb"`
}

// littleRoom is the room on the disk with the library below which the app
// warns that it is almost full.
var littleRoom int64 = 100 << 20

// maxRefused is how many files that could not be added the app lists at once.
const maxRefused = 100

// quietEvents are bookkeeping that would crowd the Activity list.
var quietEvents = map[string]bool{"batch_acked": true, "filtered": true}

func (s *Server) activity(limit int) []library.EventRow {
	all, _ := s.H.L.Events("", limit*4)
	out := []library.EventRow{}
	for _, e := range all {
		if !quietEvents[e.Kind] && len(out) < limit {
			out = append(out, e)
		}
	}
	return out
}

func (s *Server) state(w http.ResponseWriter, r *http.Request) {
	books, err := s.H.L.Catalog(nil)
	if err != nil {
		fail(w, err)
		return
	}
	devs, err := s.devices()
	if err != nil {
		fail(w, err)
		return
	}
	cfg := s.H.Config()
	out := stateView{Books: []bookView{}, Trash: []bookView{}, Devices: devs, Folder: cfg.KoboFolder,
		Ports: [2]int{cfg.GatewayPort, cfg.UIPort}, Version: s.Version, Platform: runtime.GOOS, DataDir: s.H.Dir,
		Settings: hub.Settings{KoboFolder: cfg.KoboFolder, NewBookCap: s.H.G.NewBookCap()},
		Watching: cfg.Watch, WatchError: s.H.WatchError(), TrashDays: library.TrashDays,
		Limits: settingLimits{MaxNewBookCap: hub.MaxNewBookCap, MaxUploadMB: int(pipeline.MaxSource() >> 20)}}
	if s.Online != nil {
		// Online, there is no Kobo folder and no network of this computer's
		// to show: the Kobo reaches the public address.
		out.Folder, out.Settings.KoboFolder, out.Watching = "", "", false
		out.Online = &onlineView{Origin: s.Online.Origin, Check: s.H.LastCheck()}
	} else {
		out.Addresses = pairing.LANAddresses()
	}
	if out.Addresses == nil {
		out.Addresses = []string{}
	}
	views := s.bookViews(books.Books)
	if err := s.deviceStatus(views, devs, books); err != nil {
		fail(w, err)
		return
	}
	for _, b := range books.Books {
		v := views[b.BookID]
		if v == nil {
			continue
		}
		switch b.Status {
		case "active":
			out.Books = append(out.Books, *v)
		case "trashed":
			if !s.H.L.Expired(b) {
				out.Trash = append(out.Trash, *v)
			}
		}
	}
	sort.SliceStable(out.Books, func(i, j int) bool { return out.Books[i].UpdatedAt > out.Books[j].UpdatedAt })
	out.Intake, _ = s.H.L.Intake(30)
	out.Missing, _ = watch.MissingFiles(s.H.L)
	out.Refused, _ = watch.RefusedFiles(s.H.L)
	out.RefusedCount = len(out.Refused)
	out.Refused = out.Refused[:min(len(out.Refused), maxRefused)]
	out.Events = s.activity(40)
	if n, err := store.Room(s.H.Dir); err == nil && n < littleRoom {
		mb := n >> 20
		out.DiskLeftMB = &mb
	}
	// Lists are [] rather than null in JSON.
	if out.Intake == nil {
		out.Intake = []library.IntakeRow{}
	}
	if out.Missing == nil {
		out.Missing = []watch.Missing{}
	}
	if out.Refused == nil {
		out.Refused = []watch.Refused{}
	}
	if out.Devices == nil {
		out.Devices = []deviceView{}
	}
	writeJSON(w, http.StatusOK, out)
}

// events streams a message after every library change (Server-Sent Events).
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no") // nginx would hold the messages back
	ch := s.H.L.Subscribe()
	defer s.H.L.Unsubscribe(ch)
	tick := time.NewTicker(25 * time.Second)
	defer tick.Stop()
	fmt.Fprint(w, ": hello\n\n")
	fl.Flush()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.H.Stopping():
			return
		case <-ch:
			fmt.Fprint(w, "data: changed\n\n")
			fl.Flush()
		case <-tick.C:
			fmt.Fprint(w, ": ping\n\n")
			fl.Flush()
		}
	}
}

type revisionView struct {
	Rev         int             `json:"rev"`
	ContentRev  int             `json:"content_rev"`
	MetadataRev int             `json:"metadata_rev"`
	CreatedAt   string          `json:"created_at"`
	CreatedBy   string          `json:"created_by"`
	ChangeKinds []string        `json:"change_kinds"`
	RollbackOf  *int            `json:"rollback_of_rev"`
	State       string          `json:"state"`
	Title       string          `json:"title"`
	Format      string          `json:"format"`
	Size        int64           `json:"size"`
	Diff        *model.Diff     `json:"diff"`
	Findings    []model.Finding `json:"findings"`
	Source      string          `json:"source"`
}

func (s *Server) book(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	b, err := s.H.L.Book(nil, id)
	if err != nil {
		fail(w, err)
		return
	}
	revs, err := s.H.L.Revisions(id)
	if err != nil {
		fail(w, err)
		return
	}
	devs, _ := s.devices()
	v := recordView(b.Rec).withRow(s.H.L, &b.Row)
	views := map[string]*bookView{id: &v}
	if books, err := s.H.L.Catalog(nil); err == nil {
		_ = s.deviceStatus(views, devs, books)
	}
	rv := []revisionView{} // newest first, as Revisions returns them
	for _, x := range revs {
		rv = append(rv, revisionView{Rev: x.Rev, ContentRev: x.ContentRev, MetadataRev: x.MetadataRev, CreatedAt: x.CreatedAt, CreatedBy: x.CreatedBy,
			ChangeKinds: x.ChangeKinds, RollbackOf: x.RollbackOfRev, State: x.State, Title: x.Metadata.Title, Format: x.Artifact.Format,
			Size: x.Artifact.Size, Diff: x.DiffFromParent, Findings: x.Validation.Findings, Source: x.Source.OriginalFilename})
	}
	events, _ := s.H.L.Events(id, 30)
	if events == nil {
		events = []library.EventRow{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"book": v, "metadata": b.Rec.Metadata, "revisions": rv, "events": events,
		"older_converter": b.Rec.Pipeline.Version != pipeline.Version})
}

// bookFile lets the user download the current artifact.
func (s *Server) bookFile(w http.ResponseWriter, r *http.Request) {
	b, err := s.H.L.Book(nil, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	f, err := s.H.L.OpenFile(b.Rec, "")
	if errors.Is(err, library.ErrReplaced) { // it was repaired as a new version
		if b, err = s.H.L.Book(nil, b.BookID); err == nil {
			f, err = s.H.L.OpenFile(b.Rec, "")
		}
	}
	if err != nil {
		fail(w, err)
		return
	}
	defer f.Close()
	ext := ".kepub.epub"
	if b.Rec.Artifact.Format == model.FormatEPUB {
		ext = ".epub"
	}
	name := safeName(b.Rec.Metadata.Title) + ext
	w.Header().Set("Content-Type", "application/epub+zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename*=UTF-8''%s", url.PathEscape(name)))
	http.ServeContent(w, r, "", time.Time{}, f)
}

func safeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(`/\:*?"<>|`, r) || r < 32 {
			b.WriteRune('_')
		} else {
			b.WriteRune(r)
		}
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		out = "book"
	}
	return out
}

func (s *Server) coverThumb(w http.ResponseWriter, r *http.Request) {
	sha := r.PathValue("sha")
	if len(sha) != 64 {
		http.NotFound(w, r)
		return
	}
	data, err := s.H.S.Blobs.Get(sha)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if thumb, err := cover.Resize(data, 240, 320); err == nil {
		data = thumb
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	_, _ = w.Write(data)
}

func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	name, _ := url.PathUnescape(r.Header.Get("X-Filename"))
	if name == "" {
		name = "book"
	}
	data, err := pipeline.Read(r.Body, r.ContentLength)
	if err != nil {
		readAway(r)
		fail(w, err)
		return
	}
	res, err := s.H.L.Ingest(library.IngestRequest{Data: data, Filename: name, CreatedBy: "drop"})
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// readAway takes the rest of a file that is not kept: the browser would
// otherwise find the connection closed in the middle, and never see the answer.
func readAway(r *http.Request) {
	_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, pipeline.MaxSourceBytes))
}

type actionBody struct {
	Rev      int      `json:"rev"`
	Confirm  bool     `json:"confirm"`
	Decision string   `json:"decision"`
	Policy   string   `json:"policy"`
	Renderer string   `json:"renderer"`
	Title    *string  `json:"title"`
	Authors  []string `json:"authors"`
	Series   *string  `json:"series"`
	Index    *float64 `json:"series_index"`
	Path     string   `json:"path"`
	Paths    []string `json:"paths"`
	ID       int64    `json:"id"`
	Volume   string   `json:"volume"`
	IP       string   `json:"ip"`
	Force    bool     `json:"force"`
	What     string   `json:"what"`
}

func readBody(r *http.Request) (actionBody, error) {
	var b actionBody
	if r.ContentLength == 0 {
		return b, nil
	}
	err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&b)
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return b, err
}

const maxCover = 20 << 20 // bytes of a cover picture

func (s *Server) bookAction(w http.ResponseWriter, r *http.Request) {
	id, action := r.PathValue("id"), r.PathValue("action")
	l := s.H.L
	var err error
	var out any = map[string]string{"ok": "true"}
	if action == "cover" {
		data, rerr := io.ReadAll(io.LimitReader(r.Body, maxCover+1))
		if rerr != nil {
			fail(w, rerr)
			return
		}
		if len(data) > maxCover {
			readAway(r)
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": fmt.Sprintf("This picture is larger than %d MB. Choose a smaller one.", maxCover>>20)})
			return
		}
		out, err = l.EditMetadata(id, library.MetadataPatch{CoverImage: data})
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	body, err := readBody(r)
	if err != nil {
		fail(w, err)
		return
	}
	switch action {
	case "trash":
		err = l.Trash(id, body.Confirm)
	case "restore":
		err = l.Restore(id)
	case "rollback":
		out, err = l.Rollback(id, body.Rev)
	case "decision":
		err = l.Decide(id, body.Decision)
	case "policy":
		err = l.SetPushPolicy(id, body.Policy)
	case "renderer":
		out, err = l.SetRenderer(id, body.Renderer)
	case "metadata":
		p := library.MetadataPatch{Title: body.Title}
		if body.Authors != nil {
			p.Authors = &body.Authors
		}
		if body.Series != nil {
			p.SeriesName = body.Series
			p.SeriesIndex = body.Index
		}
		out, err = l.EditMetadata(id, p)
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) deviceBookAction(w http.ResponseWriter, r *http.Request) {
	id, dev, action := r.PathValue("id"), r.PathValue("dev"), r.PathValue("action")
	var err error
	switch action {
	case "remove":
		err = s.H.L.RemoveFromDevice(id, dev)
	case "send-again":
		err = s.H.L.SendAgain(id, dev)
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

func (s *Server) intakeDecision(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		fail(w, err)
		return
	}
	body, err := readBody(r)
	if err != nil {
		fail(w, err)
		return
	}
	res, err := s.H.L.ResolveIntake(id, body.Decision)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) forgetMissing(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(r)
	if err != nil {
		fail(w, err)
		return
	}
	if body.Path != "" {
		body.Paths = append(body.Paths, body.Path)
	}
	if err := watch.Forget(s.H.L, body.Paths...); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

func (s *Server) dismissRefused(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(r)
	if err != nil {
		fail(w, err)
		return
	}
	if err := watch.Dismiss(s.H.L, body.ID); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

func (s *Server) forgetDevice(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := gateway.RevokeDevice(s.H.S.DB, s.H.L.Now(), id); err != nil {
		fail(w, err)
		return
	}
	s.H.L.Event(id, "", "forgotten", "the device's token was revoked")
	s.H.L.Changed()
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

// volumeView is a connected Kobo and whether it syncs with this library.
type volumeView struct {
	*pairing.Volume
	Pairing  string `json:"pairing"` // this, other, store or unknown
	DeviceID string `json:"device_id,omitempty"`
	Tested   bool   `json:"tested"`   // the Libra 2, so far a simulated one
	Verified bool   `json:"verified"` // firmware 4.x
}

func (s *Server) volumeView(v *pairing.Volume) volumeView {
	st, dev := s.H.VolumeStatus(v)
	return volumeView{Volume: v, Pairing: st, DeviceID: dev, Tested: v.LibraTwo(), Verified: v.FirmwareMajor() == 4}
}

// openVolume opens a Kobo at a location the app listed or the user typed.
func openVolume(loc string) (*pairing.Volume, error) {
	root := pairing.CleanRoot(loc)
	if root == "" {
		return nil, errors.New("choose a Kobo, or type where it is")
	}
	v, err := pairing.Open(root)
	if err != nil {
		return nil, fmt.Errorf("no Kobo found at %s. Check that it is connected by USB and that you tapped Connect on it", root)
	}
	return v, nil
}

// volumes lists connected Kobos; with ?path= it checks one location
// instead (a drive letter or a mount point the search does not cover).
func (s *Server) volumes(w http.ResponseWriter, r *http.Request) {
	var vols []*pairing.Volume
	if p := r.URL.Query().Get("path"); p != "" {
		v, err := openVolume(p)
		if err != nil {
			fail(w, err)
			return
		}
		vols = append(vols, v)
	} else {
		vols = pairing.FindVolumes()
	}
	out := []volumeView{}
	for _, v := range vols {
		out = append(out, s.volumeView(v))
	}
	addrs := pairing.LANAddresses()
	if addrs == nil {
		addrs = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"volumes": out, "addresses": addrs})
}

func (s *Server) pair(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(r)
	if err != nil {
		fail(w, err)
		return
	}
	vol, err := openVolume(body.Volume)
	if err != nil {
		fail(w, err)
		return
	}
	res, err := s.H.Pair(vol, body.IP, body.Force)
	if errors.Is(err, hub.ErrUnverifiedFirmware) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "needs_force": true})
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) unpair(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(r)
	if err != nil {
		fail(w, err)
		return
	}
	vol, err := openVolume(body.Volume)
	if err != nil {
		fail(w, err)
		return
	}
	from, err := s.H.Unpair(vol)
	if err != nil {
		fail(w, err)
		return
	}
	if from != "" {
		from = filepath.Base(from)
	}
	writeJSON(w, http.StatusOK, map[string]string{"restored_from": from, "endpoint": pairing.StoreEndpoint})
}

func (s *Server) settings(w http.ResponseWriter, r *http.Request) {
	var in hub.Settings
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil {
		fail(w, fmt.Errorf("bad settings: %w", err))
		return
	}
	cfg, err := s.H.UpdateSettings(in)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, hub.Settings{KoboFolder: cfg.KoboFolder, NewBookCap: cfg.NewBookCap})
}

// open shows one of the app's own folders in the file manager. It takes
// a name, not a path, so a page cannot make it open anything else.
func (s *Server) open(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(r)
	if err != nil {
		fail(w, err)
		return
	}
	var dir string
	switch body.What {
	case "kobo_folder":
		dir = s.H.Config().KoboFolder
	case "data":
		dir = s.H.Dir
	default:
		fail(w, errors.New("unknown folder"))
		return
	}
	if err := s.OpenFolder(dir); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error(), "path": dir})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"path": dir})
}
