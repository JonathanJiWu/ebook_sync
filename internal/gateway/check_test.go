package gateway_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/JonathanJiWu/ebook_sync/internal/gateway"
)

// passOn is a proxy in front of the gateway: it asks the gateway for each
// request and lets edit change the reply on the way back.
func passOn(t *testing.T, to string, edit func(w http.ResponseWriter, r *http.Request, resp *http.Response, body []byte)) string {
	t.Helper()
	tr := &http.Transport{DisableCompression: true}
	t.Cleanup(tr.CloseIdleConnections)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req, _ := http.NewRequestWithContext(r.Context(), r.Method, to+r.URL.RequestURI(), nil)
		req.Header = r.Header.Clone()
		resp, err := tr.RoundTrip(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		edit(w, r, resp, body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// copyHeader copies the reply's headers but those named in drop.
func copyHeader(w http.ResponseWriter, resp *http.Response, drop ...string) {
	for k, vs := range resp.Header {
		skip := false
		for _, d := range drop {
			skip = skip || strings.EqualFold(k, d)
		}
		if !skip {
			w.Header()[k] = vs
		}
	}
}

func TestCheckOrigin(t *testing.T) {
	e := setup(t, nil)
	e.gw.SetOrigin(e.srv.URL)
	ctx := context.Background()

	c := gateway.CheckOrigin(ctx, e.srv.URL, nil)
	if !c.OK || c.Problem != "" || c.URL != e.srv.URL+gateway.CheckPath || c.At == "" {
		t.Fatalf("straight to the gateway: %+v", c)
	}
	if c := gateway.CheckOrigin(ctx, passOn(t, e.srv.URL, func(w http.ResponseWriter, _ *http.Request, resp *http.Response, body []byte) {
		copyHeader(w, resp)
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(body)
	}), nil); !c.OK {
		t.Errorf("through a proxy that changes nothing: %+v", c)
	}

	for _, p := range []struct {
		name, want string
		edit       func(w http.ResponseWriter, r *http.Request, resp *http.Response, body []byte)
	}{
		{"chunks", "sends replies in chunks", func(w http.ResponseWriter, _ *http.Request, resp *http.Response, body []byte) {
			copyHeader(w, resp, "Content-Length")
			w.WriteHeader(resp.StatusCode)
			_, _ = w.Write(body[:10])
			w.(http.Flusher).Flush()
			_, _ = w.Write(body[10:])
		}},
		{"compresses", "compresses replies (gzip)", func(w http.ResponseWriter, _ *http.Request, resp *http.Response, body []byte) {
			var b bytes.Buffer
			z := gzip.NewWriter(&b)
			_, _ = z.Write(body)
			_ = z.Close()
			copyHeader(w, resp, "Content-Length")
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Content-Length", strconv.Itoa(b.Len()))
			w.WriteHeader(resp.StatusCode)
			_, _ = w.Write(b.Bytes())
		}},
		{"redirects", "redirects to https://books.example.com/kobo/check", func(w http.ResponseWriter, r *http.Request, _ *http.Response, _ []byte) {
			http.Redirect(w, r, "https://books.example.com/kobo/check", http.StatusMovedPermanently)
		}},
		{"refuses long headers", "refused a request with a long header", func(w http.ResponseWriter, r *http.Request, _ *http.Response, _ []byte) {
			if len(r.Header.Get(gateway.CheckPadHeader)) > 4096 {
				http.Error(w, "Request Header Or Cookie Too Large", http.StatusRequestHeaderFieldsTooLarge)
			}
		}},
		{"refuses long headers with a 400", "refused a request with a long header", func(w http.ResponseWriter, r *http.Request, _ *http.Response, _ []byte) {
			http.Error(w, "400 Bad Request: request header too large", http.StatusBadRequest)
		}},
		{"drops long headers", "drops or cuts long reply headers", func(w http.ResponseWriter, _ *http.Request, resp *http.Response, body []byte) {
			copyHeader(w, resp, gateway.CheckPadHeader)
			w.WriteHeader(resp.StatusCode)
			_, _ = w.Write(body)
		}},
		{"changes the length", "changed the length of a reply", func(w http.ResponseWriter, _ *http.Request, resp *http.Response, body []byte) {
			copyHeader(w, resp, "Content-Length")
			body = append(body, "\n<!-- injected -->"...)
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			w.WriteHeader(resp.StatusCode)
			_, _ = w.Write(body)
		}},
		{"changes the content", "changed the content of a reply", func(w http.ResponseWriter, _ *http.Request, resp *http.Response, body []byte) {
			copyHeader(w, resp)
			w.WriteHeader(resp.StatusCode)
			_, _ = w.Write(bytes.ToUpper(body))
		}},
		{"answers something else", "answered 502 Bad Gateway", func(w http.ResponseWriter, _ *http.Request, _ *http.Response, _ []byte) {
			http.Error(w, "no upstream", http.StatusBadGateway)
		}},
	} {
		c := gateway.CheckOrigin(ctx, passOn(t, e.srv.URL, p.edit), nil)
		if c.OK || !strings.Contains(c.Problem, p.want) {
			t.Errorf("a proxy that %s: %+v, want a problem with %q", p.name, c, p.want)
		}
	}

	// Nothing listening.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := "http://" + l.Addr().String()
	l.Close()
	if c := gateway.CheckOrigin(ctx, closed, nil); c.OK || !strings.Contains(c.Problem, "could not be reached") {
		t.Errorf("nothing listening: %+v", c)
	}

	// A certificate the system does not trust.
	tls := httptest.NewUnstartedServer(e.gw)
	tls.Config.ErrorLog = log.New(io.Discard, "", 0) // the refused handshake
	tls.StartTLS()
	defer tls.Close()
	if c := gateway.CheckOrigin(ctx, tls.URL, nil); c.OK || !strings.Contains(c.Problem, "certificate is not valid") {
		t.Errorf("a self-signed certificate: %+v", c)
	}
	// The same server, trusted.
	if c := gateway.CheckOrigin(ctx, tls.URL, tls.Client().Transport); !c.OK {
		t.Errorf("a trusted certificate: %+v", c)
	}
}

// TestOnlineReplies checks what an online gateway tells the Kobo: addresses
// under its public origin, and replies that proxies should not transform.
func TestOnlineReplies(t *testing.T) {
	e := setup(t, nil)
	if err := e.dev.Init(); err != nil {
		t.Fatal(err)
	}
	if h, _ := e.dev.Resources["image_host"].(string); h != e.srv.URL {
		t.Errorf("image_host on the local network = %q, want %q", h, e.srv.URL)
	}
	resp, _, err := e.dev.Do(http.MethodGet, "/v1/initialization", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cc := resp.Header.Get("Cache-Control"); strings.Contains(cc, "no-transform") {
		t.Errorf("a local reply says %q", cc)
	}

	const origin = "https://books.example.com"
	e.gw.SetOrigin(origin + "/")
	if err := e.dev.Init(); err != nil {
		t.Fatal(err)
	}
	if h, _ := e.dev.Resources["image_host"].(string); h != origin {
		t.Errorf("image_host online = %q, want %q", h, origin)
	}
	tmpl, _ := e.dev.Resources["image_url_template"].(string)
	if want := origin + "/kobo/" + e.token + "/img/"; !strings.HasPrefix(tmpl, want) {
		t.Errorf("image_url_template = %q, want it under %s", tmpl, want)
	}
	id := e.add("Online Book", 7, nil)
	if _, err := e.dev.Sync(); err != nil {
		t.Fatal(err)
	}
	b := e.dev.Books[id]
	if b == nil {
		t.Fatal("the book did not reach the Kobo")
	}
	if want := origin + "/kobo/" + e.token + "/"; !strings.HasPrefix(b.URL, want) {
		t.Errorf("download URL %q, want it under %s", b.URL, want)
	}
	for _, path := range []string{"/v1/initialization", "/v1/library/sync"} {
		resp, _, err := e.dev.Do(http.MethodGet, path, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "no-transform") {
			t.Errorf("%s says Cache-Control %q online", path, cc)
		}
	}
	// Unknown tokens and the check get it too.
	for _, path := range []string{"/kobo/nope/v1/initialization", gateway.CheckPath} {
		resp, err := http.Get(e.srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "no-transform") {
			t.Errorf("%s says Cache-Control %q online", path, cc)
		}
	}
}
