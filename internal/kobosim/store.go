package kobosim

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// Store is a fake Kobo store API with a few purchased books.
type Store struct {
	Server   *httptest.Server
	PageSize int

	mu       sync.Mutex
	books    []string
	down     bool
	expired  bool
	requests []string
	bodies   []string
}

// StoreBookID returns the ID of the n-th store book.
func StoreBookID(n int) string {
	return fmt.Sprintf("5707e000-0000-4000-8000-%012d", n)
}

// NewStore starts a fake store holding n books.
func NewStore(n int) *Store {
	s := &Store{PageSize: 2}
	for i := 1; i <= n; i++ {
		s.books = append(s.books, StoreBookID(i))
	}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	return s
}

// URL is the store's base URL.
func (s *Store) URL() string { return s.Server.URL }

// Close stops the store.
func (s *Store) Close() { s.Server.Close() }

// SetDown makes the store fail every request (unreachable).
func (s *Store) SetDown(v bool) { s.mu.Lock(); s.down = v; s.mu.Unlock() }

// SignInAgain is what the store says when the device's sign-in has run out.
const SignInAgain = `{"ResponseStatus":{"ErrorCode":"ExpiredToken","Message":"Token has expired"}}`

// ExpireAuth makes the store answer 401 until the device refreshes its sign-in.
func (s *Store) ExpireAuth() { s.mu.Lock(); s.expired = true; s.mu.Unlock() }

// AddBook adds a purchase.
func (s *Store) AddBook(id string) { s.mu.Lock(); s.books = append(s.books, id); s.mu.Unlock() }

// Requests lists "METHOD /path" for every request received.
func (s *Store) Requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.requests...)
}

// Bodies lists the bodies of every request received.
func (s *Store) Bodies() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.bodies...)
}

func (s *Store) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.requests = append(s.requests, r.Method+" "+r.URL.Path)
	s.bodies = append(s.bodies, string(body))
	down, expired := s.down, s.expired
	books := append([]string{}, s.books...)
	s.mu.Unlock()
	if down {
		if hj, ok := w.(http.Hijacker); ok {
			if c, _, err := hj.Hijack(); err == nil {
				c.Close()
				return
			}
		}
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	reply := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	if expired && !strings.HasPrefix(r.URL.Path, "/v1/auth/") || r.URL.Path == "/v1/library/sync" && r.Header.Get("Authorization") == "" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Www-Authenticate", "Bearer")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, SignInAgain)
		return
	}
	switch {
	case r.URL.Path == "/v1/initialization":
		reply(map[string]any{"Resources": map[string]any{
			"image_host":                 "https://cdn.kobo.com/book-images/",
			"image_url_template":         "https://cdn.kobo.com/book-images/{ImageId}/{Width}/{Height}/false/image.jpg",
			"image_url_quality_template": "https://cdn.kobo.com/book-images/{ImageId}/{Width}/{Height}/{Quality}/{IsGreyscale}/image.jpg",
			"library_sync":               "https://storeapi.kobo.com/v1/library/sync",
			"store_only_key":             "kept",
		}})
	case r.URL.Path == "/v1/auth/refresh" || r.URL.Path == "/v1/auth/device":
		s.mu.Lock()
		s.expired = false
		s.mu.Unlock()
		reply(map[string]any{"AccessToken": "store-access-token", "RefreshToken": "r", "TokenType": "Bearer", "TrackingId": "t", "UserKey": "u"})
	case r.URL.Path == "/v1/library/sync":
		off := 0
		if t := r.Header.Get("X-Kobo-Synctoken"); t != "" {
			n, err := strconv.Atoi(strings.TrimPrefix(t, "store:"))
			if err != nil || !strings.HasPrefix(t, "store:") {
				http.Error(w, "bad token", http.StatusBadRequest)
				return
			}
			off = n
		}
		off = min(off, len(books))
		end := min(off+s.PageSize, len(books))
		var envs []any
		for _, id := range books[off:end] {
			envs = append(envs, map[string]any{"NewEntitlement": map[string]any{
				"BookEntitlement": map[string]any{"Id": id, "IsRemoved": false, "OriginCategory": "Purchased"},
				"BookMetadata": map[string]any{"Title": "Store book " + id[len(id)-3:], "CoverImageId": id,
					"DownloadUrls": []any{map[string]any{"Format": "KEPUB", "Size": 1000, "Url": "https://store.example/dl/" + id, "Platform": "Generic"}}},
			}})
		}
		if envs == nil {
			envs = []any{}
		}
		w.Header().Set("X-Kobo-Synctoken", fmt.Sprintf("store:%d", end))
		w.Header().Set("X-Kobo-Recent-Reads", "1")
		if end < len(books) {
			w.Header().Set("X-Kobo-Sync", "continue")
		}
		reply(envs)
	case strings.HasPrefix(r.URL.Path, "/v1/analytics/"):
		reply(map[string]any{"Result": "Success"})
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/library/"):
		if !slices.Contains(books, strings.TrimPrefix(r.URL.Path, "/v1/library/")) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"Error":"NotFound"}`)
			return
		}
		w.WriteHeader(http.StatusOK)
	default:
		reply(map[string]any{"store": r.URL.Path})
	}
}
