package hub

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/gateway"
)

// Online is set when the hub runs as an online server (ebsync host): the
// app and the Kobo reach it at one public address, the app behind a
// password; there is no folder watcher, and Kobos are paired from the
// browser.
type Online struct {
	// Origin is the public address: a scheme and a host, like
	// https://books.example.com.
	Origin string
}

// Host is the host (and port, if not the scheme's own) of the public
// address.
func (o *Online) Host() string {
	u, _ := url.Parse(o.Origin)
	return u.Host
}

// Secure reports whether the public address uses https.
func (o *Online) Secure() bool { return strings.HasPrefix(o.Origin, "https://") }

var originHostRE = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)*[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

// ParseOrigin checks the public address of an online hub, like
// https://books.example.com, and returns it as an origin: lower case, with
// no path and no default port.
func ParseOrigin(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", errors.New("set EBSYNC_PUBLIC_URL to the address this server is reached at, like https://books.example.com")
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", fmt.Errorf("%q is not a web address like https://books.example.com", s)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", fmt.Errorf("%q must be only the address, like https://books.example.com: ebook_sync cannot be served from a folder of a site", s)
	}
	scheme, host, port := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname()), u.Port()
	if ip := net.ParseIP(host); ip != nil {
		if ip.To4() == nil {
			return "", fmt.Errorf("%q: use a name or an IPv4 address", s)
		}
	} else if !originHostRE.MatchString(host) {
		return "", fmt.Errorf("%q does not have a valid host name", s)
	}
	if port != "" {
		var p int
		if _, err := fmt.Sscanf(port, "%d", &p); err != nil || p < 1 || p > 65535 || fmt.Sprint(p) != port {
			return "", fmt.Errorf("%q has an invalid port", s)
		}
	}
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if port != "" {
		host += ":" + port
	}
	return scheme + "://" + host, nil
}

// ServeOnline runs the hub as an online server until ctx ends: handler
// (the app, which passes the Kobo's requests on to the gateway) on one
// address, and a check of the public address now and then. It runs no
// folder watcher.
func (h *Hub) ServeOnline(ctx context.Context, addr string, handler http.Handler) error {
	if h.Online == nil {
		return errors.New("the hub has no public address")
	}
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("cannot listen on %s: %w", addr, err)
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 2 * time.Minute}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(l) }()
	h.Log.Info("listening", "address", l.Addr().String(), "public", h.Online.Origin)
	cctx, ccancel := context.WithCancel(ctx)
	checked := make(chan struct{})
	go func() { h.checkLoop(cctx); close(checked) }()
	defer func() { ccancel(); <-checked }()
	defer h.startCare(ctx)()
	if h.OnListening != nil {
		h.OnListening()
	}
	select {
	case <-ctx.Done():
	case err = <-errc:
	}
	sctx, scancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer scancel()
	_ = srv.Shutdown(sctx)
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return err
}

// CheckInterval is how often an online hub checks its public address while
// the checks pass, and firstCheck how soon after it starts listening. After
// a failed check it checks again sooner, after each of retryChecks in turn: a
// new address can take minutes to work, while its name spreads and its
// certificate is issued.
var (
	CheckInterval = 6 * time.Hour
	firstCheck    = 2 * time.Second
	retryChecks   = []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 30 * time.Minute, time.Hour}
)

func (h *Hub) checkLoop(ctx context.Context) {
	t := time.NewTimer(firstCheck)
	defer t.Stop()
	failed := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		next := CheckInterval
		if h.CheckOrigin(ctx).OK {
			failed = 0
		} else {
			if failed < len(retryChecks) && retryChecks[failed] < next {
				next = retryChecks[failed]
			}
			failed++
		}
		t.Reset(next)
	}
}

// CheckOrigin checks that a Kobo can sync through the public address (see
// gateway.CheckOrigin), and keeps the result for the app.
func (h *Hub) CheckOrigin(ctx context.Context) gateway.OriginCheck {
	res := gateway.CheckOrigin(ctx, h.Online.Origin, h.checkTransport)
	if ctx.Err() != nil {
		return res
	}
	h.mu.Lock()
	changed := h.check == nil || h.check.OK != res.OK || h.check.Problem != res.Problem
	h.check = &res
	h.mu.Unlock()
	if res.OK {
		h.Log.Info("public address check passed", "url", res.URL)
	} else {
		h.Log.Warn("public address check failed", "url", res.URL, "problem", res.Problem)
	}
	if changed {
		h.L.Changed()
	}
	return res
}

// LastCheck is the last result of CheckOrigin, or nil before the first.
func (h *Hub) LastCheck() *gateway.OriginCheck {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.check
}
