package web

import (
	"compress/gzip"
	"net/http"
	"strconv"
	"strings"
)

// packed compresses the text that a handler sends, if ebook_sync is online and
// the browser can read that: the list of a large library then needs a fifth of
// the time over a home's internet connection. The proxies in docs/ONLINE.md
// leave that to the server.
func (s *Server) packed(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.Online == nil {
			next(w, r)
			return
		}
		w.Header().Set("Vary", "Accept-Encoding")
		if r.Method != http.MethodGet || !takesGzip(r) {
			next(w, r)
			return
		}
		p := &packedWriter{ResponseWriter: w}
		next(p, r)
		if p.gz != nil {
			_ = p.gz.Close()
		}
	}
}

// takesGzip reports whether the browser says that it can read gzip.
func takesGzip(r *http.Request) bool {
	for _, e := range strings.Split(strings.Join(r.Header.Values("Accept-Encoding"), ","), ",") {
		name, q, _ := strings.Cut(strings.ReplaceAll(e, " ", ""), ";q=")
		if strings.EqualFold(name, "gzip") {
			v, err := strconv.ParseFloat(q, 64)
			return err != nil || v > 0
		}
	}
	return false
}

// packedWriter compresses a whole reply of text. Anything else, like an error
// or a part of a file, goes through as it is.
type packedWriter struct {
	http.ResponseWriter
	gz    *gzip.Writer
	began bool
}

func (p *packedWriter) WriteHeader(status int) {
	h := p.Header()
	kind := h.Get("Content-Type")
	if !p.began && status == http.StatusOK && (strings.HasPrefix(kind, "text/") || strings.HasPrefix(kind, "application/json")) {
		h.Set("Content-Encoding", "gzip")
		h.Del("Content-Length")
		h.Del("Accept-Ranges")
		p.gz = gzip.NewWriter(p.ResponseWriter)
	}
	p.began = true
	p.ResponseWriter.WriteHeader(status)
}

func (p *packedWriter) Write(b []byte) (int, error) {
	if !p.began {
		p.WriteHeader(http.StatusOK)
	}
	if p.gz != nil {
		return p.gz.Write(b)
	}
	return p.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the writer underneath.
func (p *packedWriter) Unwrap() http.ResponseWriter { return p.ResponseWriter }
