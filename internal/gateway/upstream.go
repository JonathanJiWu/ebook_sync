package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/JonathanJiWu/ebook_sync/internal/store"
)

// Request headers never forwarded to the store.
var dropHeaders = map[string]bool{
	"Connection": true, "Proxy-Connection": true, "Keep-Alive": true, "Proxy-Authenticate": true,
	"Proxy-Authorization": true, "Te": true, "Trailer": true, "Transfer-Encoding": true, "Upgrade": true,
	"Accept-Encoding": true, "Host": true, "Content-Length": true, "Forwarded": true,
	"X-Forwarded-For": true, "X-Forwarded-Host": true, "X-Forwarded-Proto": true,
}

// upstreamRequest builds a request to the store for a request the hub
// answers itself but needs the store's part of.
func (g *Gateway) upstreamRequest(ctx context.Context, r *http.Request, method, sub string, body io.Reader) *http.Request {
	u := *g.upstream
	u.Path = strings.TrimSuffix(u.Path, "/") + sub
	u.RawPath = ""
	u.RawQuery = r.URL.RawQuery
	req, _ := http.NewRequestWithContext(ctx, method, u.String(), body)
	for k, v := range r.Header {
		if !dropHeaders[http.CanonicalHeaderKey(k)] {
			req.Header[k] = slices.Clone(v)
		}
	}
	return req
}

// forward passes a request through to the store unchanged.
func (g *Gateway) forward(w http.ResponseWriter, r *http.Request, sub string) {
	ctx, cancel := context.WithTimeout(r.Context(), g.cfg.UpstreamTimeout)
	defer cancel()
	out := r.Clone(ctx)
	out.URL.Path = sub
	out.URL.RawPath = ""
	out.RequestURI = ""
	g.log.Debug("forward", "method", r.Method, "path", sub)
	g.proxy.ServeHTTP(w, out)
}

var uuidRE = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)

// forwardFiltered forwards analytics and collection requests with every
// item that names a hub book removed: the store never learns about them.
func (g *Gateway) forwardFiltered(w http.ResponseWriter, r *http.Request, dev *Device, sub string) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8<<20))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) { // a Kobo sends a few kilobytes
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"Error": "request too large"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"Error": "bad request"})
		return
	}
	if nb, changed := g.stripHubIDs(body); changed {
		g.L.Event(dev.ID, "", "filtered", "removed hub books from %s", sub)
		body = nb
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	r.Header.Set("Content-Length", strconv.Itoa(len(body)))
	g.forward(w, r, sub)
}

// stripHubIDs removes, from every JSON array in body, the elements that
// mention a hub book.
func (g *Gateway) stripHubIDs(body []byte) ([]byte, bool) {
	hub := map[string]bool{}
	for _, m := range uuidRE.FindAll(body, -1) {
		id := strings.ToLower(string(m))
		if g.L.IsHubBook(id) {
			hub[id] = true
		}
	}
	if len(hub) == 0 {
		return body, false
	}
	var v any
	if json.Unmarshal(body, &v) != nil {
		return []byte("{}"), true
	}
	mentions := func(x any) bool {
		b, _ := json.Marshal(x)
		for _, m := range uuidRE.FindAll(b, -1) {
			if hub[strings.ToLower(string(m))] {
				return true
			}
		}
		return false
	}
	var walk func(x any) any
	walk = func(x any) any {
		switch t := x.(type) {
		case []any:
			out := make([]any, 0, len(t))
			for _, e := range t {
				if !mentions(e) {
					out = append(out, walk(e))
				}
			}
			return out
		case map[string]any:
			for k, e := range t {
				t[k] = walk(e)
			}
			return t
		}
		return x
	}
	v = walk(v)
	nb, _ := json.Marshal(v)
	return nb, true
}

// initialization answers GET /v1/initialization: the store's Resources (or
// the last copy, if the store is unreachable) with only the cover image
// templates pointing at the hub (P10) [H14].
//
// Before the store has been reached once there is no copy, and the hub
// answers 503, as if the Kobo were offline. It never makes up a partial
// list: the Kobo saves some of these keys in its settings, and one left out
// has been seen to be wiped there (P10).
func (g *Gateway) initialization(w http.ResponseWriter, r *http.Request, dev *Device) {
	res, old := g.fetchResources(r)
	if res == nil && old != nil {
		old.passOn(w)
		return
	}
	if res == nil {
		g.trouble(dev.ID, "store_unreachable", "the Kobo store could not be reached; it is needed once before the first Sync")
		g.L.Changed()
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"Error": "The Kobo store could not be reached."})
		return
	}
	out := maps.Clone(res)
	out["image_host"] = dev.Origin
	out["image_url_template"] = dev.Base + "/img/{ImageId}/{Width}/{Height}/false/image.jpg"
	out["image_url_quality_template"] = dev.Base + "/img/{ImageId}/{Width}/{Height}/{Quality}/{IsGreyscale}/image.jpg"
	w.Header().Set("X-Kobo-Apitoken", "e30=")
	writeJSON(w, http.StatusOK, map[string]any{"Resources": out})
}

const resourcesKey = "kobo_resources"

// oldSignIn is what the store answers (401) when the Kobo's sign-in has run
// out. The Kobo gets it as it is, renews its sign-in and asks again.
type oldSignIn struct {
	header http.Header
	body   []byte
}

func readOldSignIn(resp *http.Response) *oldSignIn {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	return &oldSignIn{resp.Header, body}
}

func (o *oldSignIn) passOn(w http.ResponseWriter) {
	if v := o.header.Values("Www-Authenticate"); len(v) > 0 {
		w.Header()["Www-Authenticate"] = v
	}
	writeBody(w, http.StatusUnauthorized, o.header.Get("Content-Type"), o.body)
}

// fetchResources returns the store's Resources, or the last copy if the store
// does not give them now. If there never was one, it returns nil, and the
// store's answer if the Kobo's sign-in was the reason.
func (g *Gateway) fetchResources(r *http.Request) (map[string]any, *oldSignIn) {
	var old *oldSignIn
	ctx, cancel := context.WithTimeout(r.Context(), g.cfg.UpstreamTimeout)
	defer cancel()
	resp, err := g.client.Do(g.upstreamRequest(ctx, r, http.MethodGet, "/v1/initialization", nil))
	if err == nil {
		defer resp.Body.Close()
		var body struct {
			Resources map[string]any `json:"Resources"`
		}
		if resp.StatusCode == http.StatusOK && json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&body) == nil && len(body.Resources) > 0 {
			raw, _ := json.Marshal(body.Resources)
			if store.KVGet(g.S.DB, resourcesKey) != string(raw) {
				_ = store.KVSet(g.S.DB, resourcesKey, string(raw))
			}
			g.resMu.Lock()
			g.resources = body.Resources
			g.resMu.Unlock()
			return body.Resources, nil
		}
		if resp.StatusCode == http.StatusUnauthorized {
			old = readOldSignIn(resp)
		}
		g.log.Warn("store initialization failed", "status", resp.StatusCode)
	} else {
		g.log.Warn("store initialization failed", "err", err)
	}
	return g.cachedResources(), old
}

func (g *Gateway) cachedResources() map[string]any {
	g.resMu.Lock()
	defer g.resMu.Unlock()
	if g.resources != nil {
		return g.resources
	}
	var res map[string]any
	if raw := store.KVGet(g.S.DB, resourcesKey); raw != "" && json.Unmarshal([]byte(raw), &res) == nil && len(res) > 0 {
		g.resources = res
		return res
	}
	return nil
}

// imageTemplate is the store's cover URL template, for covers that are not
// the hub's.
func (g *Gateway) imageTemplate(quality bool) string {
	key, def := "image_url_template", defaultImageTemplate
	if quality {
		key, def = "image_url_quality_template", defaultImageQualityTemplate
	}
	if res := g.cachedResources(); res != nil {
		if s, ok := res[key].(string); ok && strings.HasPrefix(s, "https://") {
			return s
		}
	}
	return def
}
