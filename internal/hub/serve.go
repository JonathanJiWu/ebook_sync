package hub

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/store"
)

// arrivalTime is how long a request may take to arrive from someone who has
// not shown who they are. Anyone can connect, and every connection that is
// kept open costs memory. The app and the gateway lift the limit for the
// user's own browsers and Kobos: a book can take minutes to arrive.
var arrivalTime = 30 * time.Second

// endTime is how long requests in progress may take to end when the hub stops.
var endTime = 5 * time.Second

// lockTime is how long a hub waits for another one with the same library to
// end. One that was just stopped still finishes the book it is adding.
var lockTime = 30 * time.Second

// claim marks the library as in use by this hub, until release is called. It
// waits for another one to end, for up to lockTime.
func (h *Hub) claim(ctx context.Context) (release func(), err error) {
	from := time.Now()
	for waits := false; ; waits = true {
		release, err = store.Lock(h.Dir)
		if err == nil || time.Since(from) >= lockTime {
			return release, err
		}
		if !waits {
			h.Log.Warn("another ebook_sync is using the library: waiting for it to end", "library", h.Dir)
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// server returns a web server for the app, the gateway or both.
func (h *Hub) server(handler http.Handler) *http.Server {
	return &http.Server{Handler: h.logRequests(handler), ReadHeaderTimeout: 15 * time.Second, ReadTimeout: arrivalTime, IdleTimeout: 2 * time.Minute,
		ErrorLog: slog.NewLogLogger(h.Log.Handler(), slog.LevelError)}
}

// Stopping is closed when the hub begins to stop: what has no end of its own,
// like the app's stream of messages, ends then.
func (h *Hub) Stopping() <-chan struct{} { return h.stopping }

// shutDown stops the servers. What has not ended after endTime is cut off.
func (h *Hub) shutDown(servers ...*http.Server) {
	h.stopOnce.Do(func() { close(h.stopping) })
	ctx, cancel := context.WithTimeout(context.Background(), endTime)
	defer cancel()
	for _, s := range servers {
		if s.Shutdown(ctx) != nil {
			s.Close()
		}
	}
}

// logRequests logs every request, if the log is that detailed (option -v).
// The address of a Kobo's request holds its token, and what follows a "?" can
// be the key to the app: these are left out.
func (h *Hub) logRequests(next http.Handler) http.Handler {
	if !h.Log.Enabled(context.Background(), slog.LevelDebug) {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if rest, ok := strings.CutPrefix(path, "/kobo/"); ok {
			_, rest, _ = strings.Cut(rest, "/")
			path = "/kobo/…/" + rest
		}
		start, lw := time.Now(), &loggedWriter{ResponseWriter: w}
		defer func() {
			h.Log.Debug("request", "method", r.Method, "path", path, "status", lw.status, "bytes", lw.bytes, "took", time.Since(start).Round(time.Millisecond), "from", r.RemoteAddr)
		}()
		next.ServeHTTP(lw, r)
	})
}

// loggedWriter notes what is answered.
type loggedWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *loggedWriter) WriteHeader(status int) {
	if w.status < 200 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *loggedWriter) Write(b []byte) (int, error) {
	if w.status < 200 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	return n, err
}

// Flush lets the app's stream of messages through.
func (w *loggedWriter) Flush() { _ = http.NewResponseController(w.ResponseWriter).Flush() }

// Unwrap lets http.ResponseController reach the writer underneath.
func (w *loggedWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
