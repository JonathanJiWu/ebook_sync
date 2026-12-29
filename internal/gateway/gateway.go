// Package gateway answers a Kobo's sync API (plan section 5.5). Hub books
// come from the library; every other request is passed through to the Kobo
// store, so store books keep working.
package gateway

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/library"
	"github.com/JonathanJiWu/ebook_sync/internal/model"
	"github.com/JonathanJiWu/ebook_sync/internal/store"
)

// Defaults (plan sections 5.5 and 5.6).
const (
	DefaultUpstream        = "https://storeapi.kobo.com"
	DefaultMaxEnvelopes    = 5
	DefaultNewBookCap      = 5
	DefaultMaxHubPages     = 100
	DefaultUpstreamTimeout = 15 * time.Second
	ConnectTimeout         = 5 * time.Second
	BindWindow             = 7 * 24 * time.Hour

	defaultImageTemplate        = "https://cdn.kobo.com/book-images/{ImageId}/{Width}/{Height}/false/image.jpg"
	defaultImageQualityTemplate = "https://cdn.kobo.com/book-images/{ImageId}/{Width}/{Height}/{Quality}/{IsGreyscale}/image.jpg"
)

// Config configures a Gateway.
type Config struct {
	Upstream        string        // Kobo store API base URL
	MaxEnvelopes    int           // hub envelopes per sync page
	NewBookCap      int           // new books per sync session [H6]
	MaxHubPages     int           // hub pages per sync session: a Sync never runs on past it
	SocialEnabled   bool          // BookMetadata.IsSocialEnabled [H8]
	UpstreamTimeout time.Duration // per upstream request
	Transport       http.RoundTripper
	Logger          *slog.Logger
}

// Gateway is the http.Handler for the Kobo-facing port.
type Gateway struct {
	L *library.Library
	S *store.Store

	cfg      Config
	upstream *url.URL
	client   *http.Client
	proxy    *httputil.ReverseProxy
	log      *slog.Logger

	devLocks sync.Map // device_id -> *sync.Mutex
	covers   coverCache

	resMu     sync.Mutex
	resources map[string]any // the store's Resources as last received

	newBookCap atomic.Int64 // cfg.NewBookCap, changeable while serving

	// origin, when set, is the scheme and host the Kobo reaches the hub at
	// (an online hub's public address); otherwise it is http:// and the Host
	// the Kobo sent. Set it before serving.
	origin string
}

// SetOrigin makes the URLs the hub gives the Kobo (downloads, covers) start
// with origin, like https://books.example.com, instead of the address the
// Kobo sent its request to. An online hub sets it: behind the host's proxy,
// the request's own address is not one the Kobo can use. Its replies then
// also ask proxies not to compress or otherwise change them.
func (g *Gateway) SetOrigin(origin string) { g.origin = strings.TrimSuffix(origin, "/") }

// SetNewBookCap changes how many new books one sync session delivers; it
// takes effect at the next sync. Values below 1 restore the default.
func (g *Gateway) SetNewBookCap(n int) {
	if n <= 0 {
		n = DefaultNewBookCap
	}
	g.newBookCap.Store(int64(n))
}

// NewBookCap is the current number of new books per sync session.
func (g *Gateway) NewBookCap() int { return int(g.newBookCap.Load()) }

// New creates a Gateway.
func New(l *library.Library, cfg Config) (*Gateway, error) {
	if cfg.Upstream == "" {
		cfg.Upstream = DefaultUpstream
	}
	if cfg.MaxEnvelopes <= 0 {
		cfg.MaxEnvelopes = DefaultMaxEnvelopes
	}
	if cfg.MaxHubPages <= 0 {
		cfg.MaxHubPages = DefaultMaxHubPages
	}
	if cfg.NewBookCap <= 0 {
		cfg.NewBookCap = DefaultNewBookCap
	}
	if cfg.UpstreamTimeout <= 0 {
		cfg.UpstreamTimeout = DefaultUpstreamTimeout
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	u, err := url.Parse(cfg.Upstream)
	if err != nil || u.Host == "" {
		return nil, errors.New("gateway: bad upstream URL")
	}
	tr := cfg.Transport
	if tr == nil {
		// HTTP/1.1 only, without transparent decompression: a passed-through
		// store reply keeps the framing (Content-Length or chunked) and the
		// encoding the store chose, as if the Kobo had asked the store itself.
		// HTTP/2, or Go's own gzip handling, could turn the store's
		// Content-Length into chunked framing on the way to the Kobo.
		var http1 http.Protocols
		http1.SetHTTP1(true)
		tr = &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: ConnectTimeout, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout:   ConnectTimeout,
			ResponseHeaderTimeout: cfg.UpstreamTimeout,
			MaxIdleConns:          16,
			IdleConnTimeout:       90 * time.Second,
			Protocols:             &http1,
			DisableCompression:    true,
		}
	}
	g := &Gateway{L: l, S: l.S, cfg: cfg, upstream: u, log: cfg.Logger,
		client: &http.Client{Transport: tr, Timeout: cfg.UpstreamTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	g.covers.max = 64
	g.SetNewBookCap(cfg.NewBookCap)
	g.proxy = &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(g.upstream)
		},
		Transport: tr,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			g.log.Warn("upstream request failed", "path", r.URL.Path, "err", err)
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"Error": "The Kobo store could not be reached."})
		},
	}
	return g, nil
}

func (g *Gateway) now() time.Time { return g.L.Now().UTC().Truncate(time.Second) }

func (g *Gateway) nowString() string { return model.FormatTime(g.now()) }

// Device is a paired device making a request.
type Device struct {
	ID           string
	HMACKey      []byte
	KoboDeviceID string
	Base         string // <origin>/kobo/<token>
	Origin       string // http://<host> as the device reached us, or the hub's public origin
}

// TokenHash is how device tokens are stored: only their SHA-256.
func TokenHash(token string) string {
	s := sha256.Sum256([]byte(token))
	return hex.EncodeToString(s[:])
}

const staticPage = `<!DOCTYPE html>
<html><head><meta charset="utf-8"><title>ebook_sync</title></head>
<body><h1>ebook_sync can see this device</h1><p>Your Kobo can reach your computer on this network.</p></body></html>
`

// CheckPath answers a fixed reply that tests whether the way from the Kobo
// to the hub keeps replies as the hub sends them (see CheckReply).
const CheckPath = "/kobo/check"

// CheckPadHeader is a long header of CheckPath's reply, as long as a sync
// token can get: some proxies refuse replies with headers that long.
const CheckPadHeader = "X-Ebsync-Check-Pad"

// CheckPadLen is the length of CheckPadHeader's value.
const CheckPadLen = 6000

// CheckReply is the body of CheckPath's reply: text a proxy that
// compresses replies would compress, long enough that Go, or a proxy,
// would send it chunked without a Content-Length.
func CheckReply() []byte {
	return []byte(`{"ebook_sync":"check","pad":"` + strings.Repeat("ebook_sync checks this reply arrives unchanged. ", 400) + `"}`)
}

// ServeHTTP routes a request from a Kobo.
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if g.origin != "" {
		w = &noTransform{ResponseWriter: w}
	}
	get := r.Method == http.MethodGet || r.Method == http.MethodHead
	if r.URL.Path == "/" && get {
		w.Header().Set("Cache-Control", "no-store")
		writeBody(w, http.StatusOK, "text/html; charset=utf-8", []byte(staticPage))
		return
	}
	if r.URL.Path == CheckPath && get {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set(CheckPadHeader, strings.Repeat("k", CheckPadLen))
		writeBody(w, http.StatusOK, jsonType, CheckReply())
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/kobo/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	token, sub, _ := strings.Cut(rest, "/")
	dev, status := g.authenticate(r, token)
	if dev == nil {
		writeJSON(w, status, map[string]string{"Error": http.StatusText(status)})
		return
	}
	// The limit on how long a request may take to arrive is for strangers.
	_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
	g.route(w, r, dev, "/"+sub)
}

var hostRE = regexp.MustCompile(`^[A-Za-z0-9.\-]+(:[0-9]{1,5})?$|^\[[0-9A-Fa-f:.]+\](:[0-9]{1,5})?$`)

var uaRE = regexp.MustCompile(`\(Kobo Touch ([0-9A-Za-z]+)/([0-9.]+)\)`)

// authenticate finds the device a token belongs to, binding it on first use
// (plan section 7.3).
func (g *Gateway) authenticate(r *http.Request, token string) (*Device, int) {
	if len(token) < 32 || len(token) > 128 {
		return nil, http.StatusForbidden
	}
	var d Device
	var deadline, bound string
	var revoked int
	err := g.S.DB.QueryRow(`SELECT device_id, hmac_key, COALESCE(kobo_device_id,''), COALESCE(bind_deadline,''), COALESCE(bound_at,''), revoked
		FROM devices WHERE token_hash = ?`, TokenHash(token)).Scan(&d.ID, &d.HMACKey, &d.KoboDeviceID, &deadline, &bound, &revoked)
	if err != nil || revoked != 0 {
		return nil, http.StatusForbidden
	}
	now := g.now()
	nowS := model.FormatTime(now)
	hdrID := strings.TrimSpace(r.Header.Get("X-Kobo-Deviceid"))
	switch {
	case bound == "":
		if t, err := model.ParseTime(deadline); err == nil && now.After(t) {
			g.trouble(d.ID, "bind_expired", "the pairing token expired before the Kobo used it")
			return nil, http.StatusForbidden
		}
		err := g.S.Tx(context.Background(), func(tx *sql.Tx) error {
			_, err := tx.Exec(`UPDATE devices SET bound_at = ?, kobo_device_id = NULLIF(?, '') WHERE device_id = ? AND bound_at IS NULL`, nowS, hdrID, d.ID)
			// A pairing made in the browser that the browser could not confirm
			// is confirmed now; an earlier pairing of the same Kobo is replaced.
			if err == nil {
				err = library.TakeOver(tx, d.ID, nowS)
			}
			if err == nil {
				_, err = tx.Exec(`DELETE FROM kv WHERE key = ?`, "pending_pair:"+d.ID)
			}
			return err
		})
		if err != nil {
			g.log.Error("a Kobo's first contact could not be saved", "device", d.ID, "err", err)
			return nil, http.StatusInternalServerError
		}
		d.KoboDeviceID = hdrID
		g.L.Event(d.ID, "", "paired", "first contact from the Kobo")
		g.L.Changed()
	case d.KoboDeviceID != "" && hdrID != "" && hdrID != d.KoboDeviceID:
		g.trouble(d.ID, "foreign_device", "a different device presented this Kobo's token")
		return nil, http.StatusForbidden
	case d.KoboDeviceID == "" && hdrID != "":
		err := g.S.Tx(context.Background(), func(tx *sql.Tx) error {
			_, err := tx.Exec(`UPDATE devices SET kobo_device_id = ? WHERE device_id = ?`, hdrID, d.ID)
			if err == nil {
				err = library.TakeOver(tx, d.ID, nowS)
			}
			return err
		})
		if err != nil {
			g.log.Error("which Kobo this is could not be saved", "device", d.ID, "err", err)
		}
		d.KoboDeviceID = hdrID
	}
	ua := r.UserAgent()
	devModel, firmware := r.Header.Get("X-Kobo-Devicemodel"), r.Header.Get("X-Kobo-Appversion")
	if m := uaRE.FindStringSubmatch(ua); m != nil {
		if devModel == "" {
			devModel = m[1]
		}
		if firmware == "" {
			firmware = m[2]
		}
	}
	var names []string
	for k := range r.Header {
		if strings.HasPrefix(strings.ToLower(k), "x-kobo-") {
			names = append(names, k)
		}
	}
	slices.Sort(names)
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	_, _ = g.S.Notes.Exec(`UPDATE devices SET last_contact_at = ?, last_ip = ?, last_user_agent = ?, last_headers = ?,
		model = CASE WHEN ? != '' THEN ? ELSE model END, firmware = CASE WHEN ? != '' THEN ? ELSE firmware END WHERE device_id = ?`,
		nowS, ip, truncate(ua, 300), strings.Join(names, ","), devModel, truncate(devModel, 64), firmware, truncate(firmware, 64), d.ID)
	d.Origin = g.origin
	if d.Origin == "" {
		host := r.Host
		if !hostRE.MatchString(host) {
			host = "127.0.0.1"
		}
		d.Origin = "http://" + host
	}
	d.Base = d.Origin + "/kobo/" + token
	return &d, 0
}

// trouble tells in the Activity list what is wrong with a device's requests,
// once an hour at most: a Kobo asks for many things in one Sync, and often
// tries again.
func (g *Gateway) trouble(deviceID, kind, detail string) {
	var told bool
	err := g.S.DB.QueryRow(`SELECT EXISTS (SELECT 1 FROM events WHERE device_id = ? AND kind = ? AND at > ?)`,
		deviceID, kind, model.FormatTime(time.Now().Add(-time.Hour))).Scan(&told)
	if err == nil && !told {
		g.L.Event(deviceID, "", kind, "%s", detail)
	}
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// route dispatches a request under /kobo/<token>.
func (g *Gateway) route(w http.ResponseWriter, r *http.Request, dev *Device, sub string) {
	seg := strings.Split(strings.Trim(sub, "/"), "/")
	switch {
	case sub == "/v1/initialization" && r.Method == http.MethodGet:
		g.initialization(w, r, dev)
	case sub == "/v1/library/sync" && r.Method == http.MethodGet:
		if !kobolike(r) {
			writeJSON(w, http.StatusForbidden, map[string]string{"Error": "Sync requests must come from a Kobo."})
			return
		}
		g.sync(w, r, dev)
	case sub == "/v1/library/sync":
		// Not for the store either: the request can carry the hub's own token.
		w.Header().Set("Allow", http.MethodGet)
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"Error": "method not allowed"})
	case seg[0] == "dl":
		g.download(w, r, dev, seg[1:])
	case seg[0] == "img":
		g.cover(w, r, seg[1:])
	case len(seg) >= 3 && seg[0] == "v1" && seg[1] == "library" && g.L.IsHubBook(seg[2]):
		g.hubLibrary(w, r, dev, seg[2], seg[3:])
	case len(seg) >= 2 && seg[0] == "v1" && seg[1] == "analytics" && r.Method == http.MethodPost,
		len(seg) >= 3 && seg[0] == "v1" && seg[1] == "library" && seg[2] == "tags":
		g.forwardFiltered(w, r, dev, sub)
	case g.mentionsHubBook(seg):
		// Catalog lookups for hub IDs are answered locally, never forwarded.
		writeJSON(w, http.StatusNotFound, map[string]string{"Error": "Not found"})
	case len(seg) == 3 && seg[0] == "v1" && seg[1] == "library" && r.Method == http.MethodDelete:
		// Unknown IDs get 200 too (plan sections 5.5 and 5.9, P9).
		g.forward(&notFoundOK{ResponseWriter: w}, r, sub)
	default:
		g.forward(w, r, sub)
	}
}

// noTransform adds no-transform to the Cache-Control of every reply of an
// online hub: proxies that honor it (Cloudflare's, for one) then do not
// compress the reply, which would also replace its Content-Length with
// chunked framing on the way to the Kobo.
type noTransform struct {
	http.ResponseWriter
	wrote bool
}

func (n *noTransform) WriteHeader(code int) {
	if code >= 200 && !n.wrote {
		n.wrote = true
		h := n.Header()
		switch cc := h.Get("Cache-Control"); {
		case cc == "":
			h.Set("Cache-Control", "no-transform")
		case !strings.Contains(strings.ToLower(cc), "no-transform"):
			h.Set("Cache-Control", cc+", no-transform")
		}
	}
	n.ResponseWriter.WriteHeader(code)
}

func (n *noTransform) Write(b []byte) (int, error) {
	if !n.wrote {
		n.WriteHeader(http.StatusOK)
	}
	return n.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the writer underneath.
func (n *noTransform) Unwrap() http.ResponseWriter { return n.ResponseWriter }

// notFoundOK turns an upstream 404 into an empty 200.
type notFoundOK struct {
	http.ResponseWriter
	drop bool
}

func (n *notFoundOK) WriteHeader(code int) {
	if code == http.StatusNotFound {
		n.drop = true
		h := n.ResponseWriter.Header()
		h.Del("Content-Length")
		h.Del("Content-Type")
		h.Del("Content-Encoding")
		code = http.StatusOK
	}
	n.ResponseWriter.WriteHeader(code)
}

func (n *notFoundOK) Write(b []byte) (int, error) {
	if n.drop {
		return len(b), nil
	}
	return n.ResponseWriter.Write(b)
}

// kobolike rejects browsers on the sync endpoint: visiting the URL in a
// desktop browser must not advance any device's sync state.
func kobolike(r *http.Request) bool {
	ua := strings.ToLower(r.UserAgent())
	return strings.Contains(ua, "kobo") || !strings.Contains(r.Header.Get("Accept"), "text/html")
}

func (g *Gateway) mentionsHubBook(seg []string) bool {
	for _, s := range seg {
		if g.L.IsHubBook(s) {
			return true
		}
	}
	return false
}

func (g *Gateway) deviceLock(id string) *sync.Mutex {
	m, _ := g.devLocks.LoadOrStore(id, &sync.Mutex{})
	return m.(*sync.Mutex)
}

const jsonType = "application/json; charset=utf-8"

// writeBody sends a whole reply with an explicit Content-Length. Without one,
// Go sends any reply over 2 KiB chunked, and chunked replies have been seen to
// break a Kobo's sync, so every reply the hub writes itself goes through here
// (downloads and covers set their own length). An empty contentType sends
// none.
func writeBody(w http.ResponseWriter, status int, contentType string, body []byte) {
	h := w.Header()
	if contentType != "" {
		h.Set("Content-Type", contentType)
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		status, b = http.StatusInternalServerError, []byte(`{"Error":"internal error"}`)
	}
	writeBody(w, status, jsonType, b)
}

// NewDevice registers a device and returns its token, a 256-bit random
// value (43 base64url characters). Only the token's SHA-256 is stored; the
// token itself is written into the device's endpoint and never kept.
func NewDevice(q store.Queryer, now time.Time, name string) (deviceID, token string, err error) {
	var t [32]byte
	key := make([]byte, 32)
	if _, err = rand.Read(t[:]); err != nil {
		return "", "", err
	}
	if _, err = rand.Read(key); err != nil {
		return "", "", err
	}
	token = base64.RawURLEncoding.EncodeToString(t[:])
	deviceID = store.NewUUID()
	_, err = q.Exec(`INSERT INTO devices(device_id, token_hash, hmac_key, name, created_at, bind_deadline) VALUES (?, ?, ?, ?, ?, ?)`,
		deviceID, TokenHash(token), key, name, model.FormatTime(now), model.FormatTime(now.Add(BindWindow)))
	return deviceID, token, err
}

// RevokeDevice forgets a device: its token stops working immediately.
func RevokeDevice(q store.Queryer, now time.Time, deviceID string) error {
	return library.EndPairings(q, `device_id = ?1`, deviceID, model.FormatTime(now))
}

// DeviceIDs lists paired, non-revoked devices.
func DeviceIDs(q store.Queryer) ([]string, error) {
	rows, err := q.Query(`SELECT device_id FROM devices WHERE revoked = 0 ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
