package hub_test

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/gateway"
	"github.com/JonathanJiWu/ebook_sync/internal/hub"
	"github.com/JonathanJiWu/ebook_sync/internal/kobosim"
	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
	"github.com/JonathanJiWu/ebook_sync/internal/web"
)

// text is a buffer for a log that is written while it is read.
type text struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *text) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *text) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// running is a hub that serves, on this computer or online, with its app.
type running struct {
	*hub.Hub
	store  *kobosim.Store
	app    string // the app's address
	kobo   string // and the one that a paired Kobo uses
	path   string // which starts with /kobo/ and its token
	cookie string // of a browser that is signed in
	log    text
	cancel func()
	ended  chan error
}

const (
	appSecret   = "a-secret-a-secret-a-secret-a-secret-a-secret"
	appPassword = "correct horse battery"
)

// start runs a hub, and signs in to its app.
func start(t *testing.T, online bool, level slog.Level) *running {
	t.Helper()
	r := &running{store: kobosim.NewStore(0), ended: make(chan error, 1)}
	t.Cleanup(r.store.Close)
	r.Hub = hub.TestHub(t, r.store.URL())
	r.Log = slog.New(slog.NewTextHandler(&r.log, &slog.HandlerOptions{Level: level}))
	r.Cfg.Watch = false
	r.Cfg.GatewayPort, r.Cfg.UIPort = hub.FreePort(t), hub.FreePort(t)
	r.app = fmt.Sprintf("127.0.0.1:%d", r.Cfg.UIPort)
	r.kobo = fmt.Sprintf("127.0.0.1:%d", r.Cfg.GatewayPort)
	app := web.New(r.Hub, appSecret, r.Cfg.UIPort)
	serve := func(ctx context.Context) error { return r.Serve(ctx, app) }
	if online {
		r.kobo = r.app
		r.Online = &hub.Online{Origin: "http://" + r.app}
		r.G.SetOrigin(r.Online.Origin)
		app.Online = &web.Online{Origin: r.Online.Origin, Password: appPassword}
		serve = func(ctx context.Context) error { return r.ServeOnline(ctx, r.app, app) }
	}
	_, token, err := gateway.NewDevice(r.S.DB, time.Now(), "Libra 2")
	if err != nil {
		t.Fatal(err)
	}
	r.path = "/kobo/" + token
	listening := make(chan struct{})
	r.OnListening = func() { close(listening) }
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	go func() { r.ended <- serve(ctx) }()
	select {
	case <-listening:
	case err := <-r.ended:
		t.Fatal(err)
	}
	t.Cleanup(func() { r.stop(t) })
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var resp *http.Response
	if online {
		resp, err = c.PostForm("http://"+r.app+"/signin", url.Values{"password": {appPassword}})
	} else {
		resp, err = c.Get("http://" + r.app + "/?k=" + appSecret)
	}
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	for _, k := range resp.Cookies() {
		r.cookie += k.Name + "=" + k.Value + "; "
	}
	if resp.StatusCode != http.StatusSeeOther || r.cookie == "" {
		t.Fatalf("sign in: %s", resp.Status)
	}
	return r
}

// stop stops the hub, and returns how long that took.
func (r *running) stop(t *testing.T) time.Duration {
	t.Helper()
	if r.cancel == nil {
		return 0
	}
	from := time.Now()
	r.cancel()
	r.cancel = nil
	select {
	case err := <-r.ended:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("it did not stop")
	}
	return time.Since(from)
}

// get asks for something in the app.
func (r *running) get(t *testing.T, path string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("GET", "http://"+r.app+path, nil)
	req.Header.Set("Cookie", r.cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// post sends a request whose body takes a while to arrive: each half after
// that long. It returns the answer's status, or 0 if the connection ended.
func post(t *testing.T, addr, path string, header []string, body []byte, half time.Duration) int {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "POST %s HTTP/1.1\r\nHost: %s\r\nContent-Length: %d\r\n%s\r\n\r\n", path, addr, len(body), strings.Join(header, "\r\n"))
	go func() {
		for _, b := range [][]byte{body[:len(body)/2], body[len(body)/2:]} {
			time.Sleep(half)
			_, _ = c.Write(b)
		}
	}()
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		return 0
	}
	return resp.StatusCode
}

func modes(t *testing.T, test func(t *testing.T, online bool)) {
	t.Run("on this computer", func(t *testing.T) { test(t, false) })
	t.Run("online", func(t *testing.T) { test(t, true) })
}

// TestSlowRequests: strangers cannot keep connections open by sending slowly.
// The user's own browser and Kobo can take their time.
func TestSlowRequests(t *testing.T) {
	old := *hub.ArrivalTime
	*hub.ArrivalTime = 300 * time.Millisecond
	defer func() { *hub.ArrivalTime = old }()
	modes(t, func(t *testing.T, online bool) {
		r := start(t, online, slog.LevelInfo)
		events := bufio.NewReader(r.get(t, "/api/events").Body)

		stranger := map[string]string{"a wrong token": r.kobo + "/kobo/" + strings.Repeat("x", 43) + "/v1/analytics/event", "no cookie": r.app + "/api/books"}
		if online {
			stranger["the sign-in form"] = r.app + "/signin"
		}
		for name, at := range stranger {
			addr, path, _ := strings.Cut(at, "/")
			from := time.Now()
			post(t, addr, "/"+path, []string{"Content-Type: application/x-www-form-urlencoded"}, []byte("password=correct+horse+battery"), 4*time.Second)
			if d := time.Since(from); d > 2*time.Second {
				t.Errorf("%s: the connection was held open for %v", name, d.Round(time.Millisecond))
			}
		}

		book := testbooks.EPUB(testbooks.Spec{Title: "Slow Boat", Author: "Ada Writer", Language: "en", UniqueID: "urn:slow", Chapters: testbooks.Prose(1, 3, nil)})
		if code := post(t, r.app, "/api/books", []string{"Cookie: " + r.cookie, "X-EBS: 1", "X-Filename: slow.epub"}, book, 500*time.Millisecond); code != http.StatusOK {
			t.Errorf("a book that takes a second to arrive: %d", code)
		}
		if code := post(t, r.kobo, r.path+"/v1/analytics/event", []string{"Content-Type: application/json"}, []byte(`{"slow":"Kobo"}`), 500*time.Millisecond); code != http.StatusOK {
			t.Errorf("a request of the Kobo's that takes a second to arrive: %d", code)
		}
		if got := strings.Join(r.store.Bodies(), " "); !strings.Contains(got, `"slow":"Kobo"`) {
			t.Errorf("the Kobo store got %q", got)
		}

		// The stream of messages, which is much older by now, brings the one
		// about the book.
		message := make(chan string, 1)
		go func() {
			for {
				line, err := events.ReadString('\n')
				if err != nil || strings.HasPrefix(line, "data:") {
					message <- strings.TrimSpace(line)
					return
				}
			}
		}()
		select {
		case m := <-message:
			if m != "data: changed" {
				t.Errorf("the stream of messages ended: %q", m)
			}
		case <-time.After(5 * time.Second):
			t.Error("no message about the new book")
		}
	})
}

// TestStopWithAppOpen: the app in a browser has a stream of messages open,
// which would hold the end up. Windows ends a program five seconds after its
// window was closed.
func TestStopWithAppOpen(t *testing.T) {
	modes(t, func(t *testing.T, online bool) {
		r := start(t, online, slog.LevelInfo)
		resp := r.get(t, "/api/events")
		if d := r.stop(t); d > 2*time.Second {
			t.Errorf("stopping took %v", d.Round(time.Millisecond))
		}
		over := time.AfterFunc(3*time.Second, func() { resp.Body.Close() })
		defer over.Stop()
		if b, err := io.ReadAll(resp.Body); err != nil {
			t.Errorf("the stream was cut off, or did not end: %q, %v", b, err)
		}
	})
}

// TestRequestLog: ebsync serve -v and ebsync host -v log every request, but
// neither the Kobo's token nor the key to the app.
func TestRequestLog(t *testing.T) {
	modes(t, func(t *testing.T, online bool) {
		r := start(t, online, slog.LevelDebug)
		r.get(t, "/api/state")
		r.get(t, "/api/books/no-such-book")
		dev := kobosim.New("http://" + r.kobo + r.path)
		if err := dev.Init(); err != nil {
			t.Fatal(err)
		}
		if _, err := dev.Sync(); err != nil {
			t.Fatal(err)
		}
		r.stop(t)
		log := r.log.String()
		for _, want := range []string{"method=GET path=/api/state status=200", "method=GET path=/api/books/no-such-book status=404",
			"method=GET path=/kobo/…/v1/initialization status=200", "method=GET path=/kobo/…/v1/library/sync status=200"} {
			if !strings.Contains(log, want) {
				t.Errorf("the log lacks %q", want)
			}
		}
		token := strings.TrimPrefix(r.path, "/kobo/")
		for what, s := range map[string]string{"the token": token, "the key to the app": appSecret, "the password": "horse"} {
			if strings.Contains(log, s) {
				t.Errorf("%s is in the log", what)
			}
		}
		if t.Failed() {
			t.Log(log)
		}
	})
	r := start(t, false, slog.LevelInfo)
	r.get(t, "/api/state")
	r.stop(t)
	if log := r.log.String(); strings.Contains(log, "/api/state") {
		t.Errorf("requests are in the log without -v: %s", log)
	}
}

// TestOneAtATime: a second ebook_sync with the same library, on other ports,
// waits for the first to end, and gives up if that does not happen.
func TestOneAtATime(t *testing.T) {
	old := *hub.LockTime
	t.Cleanup(func() { *hub.LockTime = old })
	modes(t, func(t *testing.T, online bool) {
		first := start(t, online, slog.LevelInfo)
		second := func(patience time.Duration) (string, chan error, func()) {
			*hub.LockTime = patience
			h, err := hub.Open(first.Dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err != nil {
				t.Fatal(err)
			}
			h.Cfg.Watch = false
			h.Cfg.GatewayPort, h.Cfg.UIPort = hub.FreePort(t), hub.FreePort(t)
			addr := fmt.Sprintf("127.0.0.1:%d", h.Cfg.UIPort)
			ctx, cancel := context.WithCancel(context.Background())
			ended := make(chan error, 1)
			listening := make(chan error, 1)
			h.OnListening = func() { listening <- nil }
			app := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "the second") })
			go func() {
				if online {
					h.Online = first.Online
					ended <- h.ServeOnline(ctx, addr, app)
				} else {
					ended <- h.Serve(ctx, app)
				}
			}()
			go func() { listening <- <-ended }()
			return addr, listening, func() { cancel(); h.Close() }
		}
		_, started, stop := second(50 * time.Millisecond)
		if err := <-started; err == nil || !strings.Contains(err.Error(), first.Dir) || !strings.Contains(err.Error(), "in use by another ebook_sync") {
			t.Errorf("a second one with the library: %v", err)
		}
		stop()
		first.get(t, "/api/state") // the first goes on

		addr, started, stop := second(10 * time.Second)
		defer stop()
		select {
		case err := <-started:
			t.Fatalf("started next to the first: %v", err)
		case <-time.After(200 * time.Millisecond):
		}
		first.stop(t)
		if err := <-started; err != nil {
			t.Fatalf("after the first has ended: %v", err)
		}
		resp, err := http.Get("http://" + addr)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(b) != "the second" {
			t.Errorf("answered %q", b)
		}
	})
}
