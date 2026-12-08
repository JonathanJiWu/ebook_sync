// Package hub runs the laptop side: the library, the Kobo gateway on the
// LAN, the local web UI on loopback, and the folder watcher.
package hub

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/epub"
	"github.com/JonathanJiWu/ebook_sync/internal/gateway"
	"github.com/JonathanJiWu/ebook_sync/internal/library"
	"github.com/JonathanJiWu/ebook_sync/internal/model"
	"github.com/JonathanJiWu/ebook_sync/internal/pairing"
	"github.com/JonathanJiWu/ebook_sync/internal/pipeline"
	"github.com/JonathanJiWu/ebook_sync/internal/store"
	"github.com/JonathanJiWu/ebook_sync/internal/watch"
)

// Config is stored as config.json in the data directory.
type Config struct {
	KoboFolder    string `json:"kobo_folder"`
	GatewayPort   int    `json:"gateway_port"`
	UIPort        int    `json:"ui_port"`
	Upstream      string `json:"upstream"`
	SocialEnabled bool   `json:"social_enabled"`
	NewBookCap    int    `json:"new_book_cap"`
	MobiTool      string `json:"mobitool"`
	Watch         bool   `json:"watch_folder"`
	WelcomeBook   bool   `json:"welcome_book"`
}

// DefaultConfig is used for keys missing from config.json.
func DefaultConfig() Config {
	home, _ := os.UserHomeDir()
	return Config{KoboFolder: filepath.Join(home, "Books", "Kobo"), GatewayPort: 28765, UIPort: 28766,
		Upstream: gateway.DefaultUpstream, SocialEnabled: true, NewBookCap: gateway.DefaultNewBookCap, Watch: true, WelcomeBook: true}
}

// DefaultDataDir is where the library lives.
func DefaultDataDir() string {
	if d := os.Getenv("EBSYNC_DATA"); d != "" {
		return d
	}
	switch runtime.GOOS {
	case "darwin":
		d, _ := os.UserConfigDir() // ~/Library/Application Support
		return filepath.Join(d, "ebook_sync")
	case "windows":
		if d := os.Getenv("LOCALAPPDATA"); d != "" {
			return filepath.Join(d, "ebook_sync")
		}
		d, _ := os.UserConfigDir()
		return filepath.Join(d, "ebook_sync")
	default:
		if d := os.Getenv("XDG_DATA_HOME"); d != "" {
			return filepath.Join(d, "ebook_sync")
		}
		home, _ := os.UserHomeDir()
		return filepath.Join(home, ".local", "share", "ebook_sync")
	}
}

// LoadConfig reads config.json, filling in defaults.
func LoadConfig(dir string) (Config, error) {
	c := DefaultConfig()
	b, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("config.json: %w", err)
	}
	return c, nil
}

// SaveConfig writes config.json.
func SaveConfig(dir string, c Config) error {
	b, _ := json.MarshalIndent(c, "", "  ")
	return os.WriteFile(filepath.Join(dir, "config.json"), append(b, '\n'), 0o600)
}

// Hub is an open library with its services.
type Hub struct {
	Dir string
	Cfg Config
	S   *store.Store
	L   *library.Library
	G   *gateway.Gateway
	Log *slog.Logger
}

// Open opens the library in dir.
func Open(dir string, log *slog.Logger) (*Hub, error) {
	if log == nil {
		log = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	cfg, err := LoadConfig(dir)
	if err != nil {
		return nil, err
	}
	// Write the defaults on first run, so there is a file to edit.
	if _, err := os.Stat(filepath.Join(dir, "config.json")); errors.Is(err, os.ErrNotExist) {
		if err := SaveConfig(dir, cfg); err != nil {
			return nil, err
		}
	}
	s, err := store.Open(dir)
	if err != nil {
		return nil, err
	}
	l := library.New(s)
	l.Opt.MobiTool = cfg.MobiTool
	g, err := gateway.New(l, gateway.Config{Upstream: cfg.Upstream, NewBookCap: cfg.NewBookCap, SocialEnabled: cfg.SocialEnabled, Logger: log})
	if err != nil {
		s.Close()
		return nil, err
	}
	return &Hub{Dir: dir, Cfg: cfg, S: s, L: l, G: g, Log: log}, nil
}

// Close closes the library.
func (h *Hub) Close() error { return h.S.Close() }

// UISecret returns the web UI's login secret, creating it on first use.
func (h *Hub) UISecret() (string, error) {
	p := filepath.Join(h.Dir, "ui-secret")
	if b, err := os.ReadFile(p); err == nil && len(strings.TrimSpace(string(b))) >= 32 {
		return strings.TrimSpace(string(b)), nil
	}
	var r [32]byte
	if _, err := rand.Read(r[:]); err != nil {
		return "", err
	}
	s := base64.RawURLEncoding.EncodeToString(r[:])
	return s, os.WriteFile(p, []byte(s+"\n"), 0o600)
}

// Serve runs the gateway, the UI (handler ui) and the watcher until ctx ends.
func (h *Hub) Serve(ctx context.Context, ui http.Handler) error {
	gl, err := net.Listen("tcp", fmt.Sprintf(":%d", h.Cfg.GatewayPort))
	if err != nil {
		return fmt.Errorf("the Kobo port %d is not available: %w", h.Cfg.GatewayPort, err)
	}
	ul, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", h.Cfg.UIPort))
	if err != nil {
		gl.Close()
		return fmt.Errorf("the app port %d is not available: %w", h.Cfg.UIPort, err)
	}
	gs := &http.Server{Handler: h.G, ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 2 * time.Minute}
	us := &http.Server{Handler: ui, ReadHeaderTimeout: 15 * time.Second}
	errc := make(chan error, 3)
	go func() { errc <- gs.Serve(gl) }()
	go func() { errc <- us.Serve(ul) }()
	wctx, cancel := context.WithCancel(ctx)
	watched := make(chan struct{})
	// The watcher must finish its current import before the caller closes
	// the database.
	defer func() { cancel(); <-watched }()
	if h.Cfg.Watch {
		w := watch.New(h.L, h.Cfg.KoboFolder, h.Log)
		go func() {
			defer close(watched)
			if err := w.Run(wctx); err != nil {
				h.Log.Error("folder watcher stopped", "err", err)
			}
		}()
	} else {
		close(watched)
	}
	h.Log.Info("listening", "kobo", gl.Addr().String(), "app", ul.Addr().String(), "folder", h.Cfg.KoboFolder)
	select {
	case <-ctx.Done():
	case err = <-errc:
	}
	sctx, scancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer scancel()
	_ = gs.Shutdown(sctx)
	_ = us.Shutdown(sctx)
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return err
}

// PairOutcome reports a USB pairing.
type PairOutcome struct {
	DeviceID string              `json:"device_id"`
	Endpoint string              `json:"endpoint"` // with the token hidden
	Volume   *pairing.Volume     `json:"volume"`
	Baseline pairing.Baseline    `json:"baseline"`
	Result   *pairing.PairResult `json:"result"`
	Warnings []string            `json:"warnings"`
}

// RedactEndpoint hides the token in an endpoint URL.
func RedactEndpoint(ep string) string {
	if i := strings.Index(ep, "/kobo/"); i >= 0 {
		return ep[:i] + "/kobo/…"
	}
	return ep
}

// Pair points a mounted Kobo at this hub (plan section 2.2).
func (h *Hub) Pair(v *pairing.Volume, ip string, force bool) (*PairOutcome, error) {
	out := &PairOutcome{Volume: v}
	if !v.LibraTwo() {
		out.Warnings = append(out.Warnings, fmt.Sprintf("This Kobo (%s) has not been tested; only the Libra 2 has.", v.Model))
	}
	if v.FirmwareMajor() != 4 && !force {
		return nil, fmt.Errorf("firmware %s is not verified yet (only 4.x is); use --force to pair anyway", v.Firmware)
	}
	if ip == "" {
		addrs := pairing.LANAddresses()
		if len(addrs) == 0 {
			return nil, errors.New("no private network address found; connect to the same Wi-Fi as the Kobo, or pass --ip")
		}
		ip = addrs[0]
		if len(addrs) > 1 {
			out.Warnings = append(out.Warnings, fmt.Sprintf("Several addresses found (%s); using %s. Use --ip to choose the one on the Kobo's network.", strings.Join(addrs, ", "), ip))
		}
	}
	if net.ParseIP(ip).To4() == nil {
		return nil, fmt.Errorf("%q is not an IPv4 address", ip)
	}
	now := time.Now().UTC()
	devID, token, err := gateway.NewDevice(h.S.DB, now, "Kobo "+v.Model)
	if err != nil {
		return nil, err
	}
	endpoint := fmt.Sprintf("http://%s:%d/kobo/%s", ip, h.Cfg.GatewayPort, token)
	backups := filepath.Join(h.Dir, "backups", v.Serial)
	out.Baseline = pairing.TakeBaseline(v, backups, now)
	res, err := pairing.Pair(v, endpoint, backups, now)
	if err != nil {
		_, _ = h.S.DB.Exec(`DELETE FROM devices WHERE device_id = ?`, devID)
		return nil, err
	}
	out.Result, out.DeviceID, out.Endpoint = res, devID, RedactEndpoint(endpoint)
	bl, _ := json.Marshal(out.Baseline)
	// Re-pairing the same Kobo replaces its old token.
	_, _ = h.S.DB.Exec(`UPDATE devices SET revoked = 1 WHERE serial = ? AND device_id != ?`, v.Serial, devID)
	_, err = h.S.DB.Exec(`UPDATE devices SET serial = ?, model = ?, firmware = ?, endpoint_url = ?, baseline_json = ?, name = ? WHERE device_id = ?`,
		v.Serial, v.Model, v.Firmware, out.Endpoint, string(bl), "Kobo "+v.Model+" ("+tail(v.Serial, 4)+")", devID)
	if err != nil {
		return nil, err
	}
	h.L.Event(devID, "", "usb_paired", "endpoint set to %s", out.Endpoint)
	if h.Cfg.WelcomeBook {
		if err := h.AddWelcomeBook(); err != nil {
			out.Warnings = append(out.Warnings, "Could not add the welcome book: "+err.Error())
		}
	}
	h.L.Changed()
	return out, nil
}

func tail(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

// Unpair restores the Kobo's original endpoint and forgets the device(s)
// paired with it.
func (h *Hub) Unpair(v *pairing.Volume) (string, error) {
	from, err := pairing.Unpair(v, time.Now())
	if err != nil {
		return "", err
	}
	_, _ = h.S.DB.Exec(`UPDATE devices SET revoked = 1 WHERE serial = ?`, v.Serial)
	if from == "" {
		h.L.Event("", "", "usb_unpaired", "no backup was on the Kobo; set its endpoint back to %s", pairing.StoreEndpoint)
	} else {
		h.L.Event("", "", "usb_unpaired", "restored the Kobo's settings from %s", filepath.Base(from))
	}
	h.L.Changed()
	return from, nil
}

// AddWelcomeBook adds a one-page book that tests download and rendering
// end to end (plan section 2.2 step 7). Its bytes never change, so adding
// it again is a no-op.
func (h *Hub) AddWelcomeBook() error {
	body := `<h1>Welcome to ebook_sync</h1>
<p>If you can read this on your Kobo, your computer and your Kobo are connected.</p>
<p>Put books in your Kobo folder on the computer, then tap Sync on the Kobo. New books arrive five at a time; each Sync brings the next five.</p>
<p>Updated versions replace the old ones under the same entry in My Books. If you are reading a chapter that changed, the update waits until you choose to send it.</p>`
	files := epub.Generate(epub.GenBook{Title: "Welcome to ebook_sync", Authors: []string{"ebook_sync"}, Language: "en",
		UniqueID: "urn:ebook-sync:welcome:1", Chapters: []epub.GenChapter{{Title: "Welcome", Body: body}}})
	data, err := epub.WriteZip(files.Data)
	if err != nil {
		return err
	}
	res, err := h.L.Ingest(library.IngestRequest{Data: data, Filename: "Welcome to ebook_sync.epub", CreatedBy: "drop"})
	if err != nil {
		return err
	}
	if res.Outcome != library.OutcomePublished && res.Outcome != library.OutcomeDuplicate {
		return errors.New(res.Message)
	}
	return nil
}

// Convert runs the pipeline on one file without the library (the CLI's
// convert command).
func Convert(data []byte, name string, preferEPUB bool, mobitool string) (*pipeline.Artifact, *pipeline.Result, error) {
	r, err := pipeline.Analyze(data, name, pipeline.Options{MobiTool: mobitool})
	if err != nil {
		return nil, nil, err
	}
	if r.NeedsConfirm != "" {
		return nil, r, fmt.Errorf("needs input (%s): the text encoding is uncertain; candidates %v", r.NeedsConfirm, r.Encodings)
	}
	a, err := r.Build(store.NewUUID(), preferEPUB)
	return a, r, err
}

// FormatTime is shared by the CLI and UI.
func FormatTime(t time.Time) string { return model.FormatTime(t) }
