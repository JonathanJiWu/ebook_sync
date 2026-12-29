// Package hub runs the laptop side: the library, the Kobo gateway on the
// LAN, the local web UI on loopback, and the folder watcher.
package hub

import (
	"context"
	"crypto/rand"
	"database/sql"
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
	"sync"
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
	p := filepath.Join(dir, "config.json")
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("the settings in %s cannot be read (%w). Correct the file, or delete it to start with the default settings", p, err)
	}
	return c, nil
}

// SaveConfig writes config.json.
func SaveConfig(dir string, c Config) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return store.WriteFile(filepath.Join(dir, "config.json"), append(b, '\n'), 0o600)
}

// Hub is an open library with its services.
type Hub struct {
	Dir string
	// Cfg may be changed before Serve; while the hub serves, read it with
	// Config and change it with UpdateSettings.
	Cfg Config
	S   *store.Store
	L   *library.Library
	G   *gateway.Gateway
	Log *slog.Logger
	// OnListening, if set, runs once Serve listens on both ports, or once
	// ServeOnline listens.
	OnListening func()
	// Online is set for a hub run as an online server; set it before
	// serving.
	Online *Online

	smu   sync.Mutex // serializes changes of the settings
	mu    sync.Mutex // guards Cfg while serving, watchErr and check
	check *gateway.OriginCheck
	// checkTransport, if set, replaces the transport of the public address
	// check (in tests).
	checkTransport http.RoundTripper

	wmu       sync.Mutex // serializes watcher starts and stops
	serveCtx  context.Context
	watchStop context.CancelFunc
	watchDone chan struct{}
	watchErr  string

	stopping chan struct{} // see Stopping
	stopOnce sync.Once
}

// Config returns the current configuration.
func (h *Hub) Config() Config {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.Cfg
}

// WatchError is why the Kobo folder is not being watched, if it is not.
func (h *Hub) WatchError() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.watchErr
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
	l.Opt.Log = log
	g, err := gateway.New(l, gateway.Config{Upstream: cfg.Upstream, NewBookCap: cfg.NewBookCap, SocialEnabled: cfg.SocialEnabled, Logger: log})
	if err != nil {
		s.Close()
		return nil, err
	}
	return &Hub{Dir: dir, Cfg: cfg, S: s, L: l, G: g, Log: log, stopping: make(chan struct{})}, nil
}

// Close closes the library.
func (h *Hub) Close() error { return h.S.Close() }

// ReadUISecret reads the app's login secret from a data directory without
// opening the library (to sign in to a hub that is already running).
func ReadUISecret(dir string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, "ui-secret"))
	if err != nil {
		return "", err
	}
	s := strings.TrimSpace(string(b))
	if len(s) < 32 {
		return "", errors.New("the app's sign-in secret is missing")
	}
	return s, nil
}

// UISecret returns the web UI's login secret, creating it on first use.
func (h *Hub) UISecret() (string, error) {
	s, err := ReadUISecret(h.Dir)
	if err == nil {
		return s, nil
	}
	// In a transaction, so that programs which start together make one.
	err = h.S.Tx(context.Background(), func(*sql.Tx) error {
		if s, err = ReadUISecret(h.Dir); err == nil {
			return nil
		}
		var r [32]byte
		if _, err := rand.Read(r[:]); err != nil {
			return err
		}
		s = base64.RawURLEncoding.EncodeToString(r[:])
		return store.WriteFile(filepath.Join(h.Dir, "ui-secret"), []byte(s+"\n"), 0o600)
	})
	return s, err
}

// ErrPortInUse is why a hub cannot serve while something else has its port.
var ErrPortInUse = errors.New("is in use: is ebook_sync already running?")

// Serve runs the gateway, the UI (handler ui) and the watcher until ctx ends.
func (h *Hub) Serve(ctx context.Context, ui http.Handler) error {
	cfg := h.Config()
	conf := filepath.Join(h.Dir, "config.json")
	gl, err := net.Listen("tcp", fmt.Sprintf(":%d", cfg.GatewayPort))
	if err != nil {
		return fmt.Errorf("port %d, which the Kobo connects to, %w If another program uses it, set gateway_port in %s and pair the Kobo again (%w)", cfg.GatewayPort, ErrPortInUse, conf, err)
	}
	ul, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", cfg.UIPort))
	if err != nil {
		gl.Close()
		return fmt.Errorf("port %d, which the app uses, %w If another program uses it, set ui_port in %s (%w)", cfg.UIPort, ErrPortInUse, conf, err)
	}
	release, err := h.claim(ctx)
	if err != nil {
		gl.Close()
		ul.Close()
		if ctx.Err() != nil {
			return nil // stopped while it waited
		}
		return err
	}
	defer release()
	gs, us := h.server(h.G), h.server(ui)
	errc := make(chan error, 3)
	go func() { errc <- gs.Serve(gl) }()
	go func() { errc <- us.Serve(ul) }()
	h.wmu.Lock()
	h.serveCtx = ctx
	h.wmu.Unlock()
	h.restartWatcher()
	// The watcher must finish its current import, and the daily care its
	// work, before the caller closes the database.
	defer h.stopServing()
	defer h.startCare(ctx)()
	h.Log.Info("listening", "kobo", gl.Addr().String(), "app", ul.Addr().String(), "folder", cfg.KoboFolder)
	if h.OnListening != nil {
		h.OnListening()
	}
	select {
	case <-ctx.Done():
	case err = <-errc:
	}
	h.shutDown(gs, us)
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return err
}

// restartWatcher stops the folder watcher, if one runs, and starts one for
// the current Kobo folder while the hub serves.
func (h *Hub) restartWatcher() {
	h.wmu.Lock()
	defer h.wmu.Unlock()
	h.stopWatcherLocked()
	cfg := h.Config()
	h.mu.Lock()
	h.watchErr = ""
	h.mu.Unlock()
	if h.serveCtx == nil || !cfg.Watch {
		return
	}
	// A Kobo folder on the Kobo itself (set in an older version, or in
	// config.json by hand) is not watched: the hub writes nothing there.
	if root := pairing.OnKobo(cfg.KoboFolder); root != "" {
		h.mu.Lock()
		h.watchErr = fmt.Sprintf("%s is on the Kobo connected at %s, so ebook_sync does not watch it. Choose a folder on this computer in Settings.", cfg.KoboFolder, root)
		h.mu.Unlock()
		h.Log.Error("Kobo folder is on a Kobo; not watching it", "folder", cfg.KoboFolder)
		return
	}
	ctx, cancel := context.WithCancel(h.serveCtx)
	done := make(chan struct{})
	w := watch.New(h.L, cfg.KoboFolder, h.Log)
	w.Report = func(err error) {
		text := ""
		if err != nil {
			text = err.Error() + "."
			h.Log.Error("the Kobo folder is not being watched", "err", err)
		} else {
			h.Log.Info("the Kobo folder is being watched again", "folder", cfg.KoboFolder)
		}
		h.mu.Lock()
		h.watchErr = text
		h.mu.Unlock()
		h.L.Changed()
	}
	go func() {
		defer close(done)
		w.Run(ctx)
	}()
	h.watchStop, h.watchDone = cancel, done
}

func (h *Hub) stopWatcherLocked() {
	if h.watchStop != nil {
		h.watchStop()
		<-h.watchDone
		h.watchStop, h.watchDone = nil, nil
	}
}

// stopServing stops the watcher for good: a settings change that arrives
// during shutdown does not start a new one.
func (h *Hub) stopServing() {
	h.wmu.Lock()
	defer h.wmu.Unlock()
	h.serveCtx = nil
	h.stopWatcherLocked()
}

// Settings are the options the app can change while the hub runs.
type Settings struct {
	KoboFolder string `json:"kobo_folder"`
	NewBookCap int    `json:"new_book_cap"`
}

// MaxNewBookCap bounds Settings.NewBookCap: a sync session that downloads
// many books at once is slow on the Kobo and easy to interrupt.
const MaxNewBookCap = 50

// UpdateSettings checks and applies s, saves it to config.json, and moves
// the folder watcher to a new Kobo folder. Other keys in config.json, and
// options given on the command line, are left as they are.
func (h *Hub) UpdateSettings(s Settings) (Config, error) {
	h.smu.Lock()
	defer h.smu.Unlock()
	if h.Online != nil {
		// An online hub has no Kobo folder: books are added in the app.
		return h.updateBookCap(s.NewBookCap)
	}
	folder := strings.TrimSpace(s.KoboFolder)
	if len(folder) >= 2 && folder[0] == '"' && folder[len(folder)-1] == '"' {
		folder = strings.TrimSpace(folder[1 : len(folder)-1])
	}
	switch {
	case folder == "":
		return Config{}, errors.New("choose a Kobo folder")
	case !filepath.IsAbs(folder):
		return Config{}, fmt.Errorf("%q is not a full path; start it at the drive or the top folder, like %s", folder, DefaultConfig().KoboFolder)
	case s.NewBookCap < 1 || s.NewBookCap > MaxNewBookCap:
		return Config{}, fmt.Errorf("new books per Sync must be between 1 and %d", MaxNewBookCap)
	}
	folder = filepath.Clean(folder)
	if inside(h.Dir, folder) || inside(folder, h.Dir) {
		return Config{}, errors.New("the Kobo folder cannot hold, or be inside, the app's own data folder")
	}
	if root := pairing.OnKobo(folder); root != "" {
		return Config{}, fmt.Errorf("%s is on the Kobo connected at %s. Choose a folder on this computer: ebook_sync sends its books to the Kobo over Wi-Fi", folder, root)
	}
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return Config{}, fmt.Errorf("cannot use %s: %w", folder, err)
	}
	if fi, err := os.Stat(folder); err != nil || !fi.IsDir() {
		return Config{}, fmt.Errorf("%s is not a folder", folder)
	}
	disk, err := LoadConfig(h.Dir)
	if err != nil {
		return Config{}, err
	}
	disk.KoboFolder, disk.NewBookCap = folder, s.NewBookCap
	if err := SaveConfig(h.Dir, disk); err != nil {
		return Config{}, err
	}
	h.mu.Lock()
	moved := h.Cfg.KoboFolder != folder
	capChanged := h.Cfg.NewBookCap != s.NewBookCap
	h.Cfg.KoboFolder, h.Cfg.NewBookCap = folder, s.NewBookCap
	cfg := h.Cfg
	h.mu.Unlock()
	h.G.SetNewBookCap(s.NewBookCap)
	if moved {
		h.restartWatcher()
		h.L.Event("", "", "settings", "Kobo folder set to %s", folder)
	}
	if capChanged {
		h.L.Event("", "", "settings", "new books per Sync set to %d", s.NewBookCap)
	}
	h.L.Changed()
	return cfg, nil
}

func (h *Hub) updateBookCap(n int) (Config, error) {
	if n < 1 || n > MaxNewBookCap {
		return Config{}, fmt.Errorf("new books per Sync must be between 1 and %d", MaxNewBookCap)
	}
	disk, err := LoadConfig(h.Dir)
	if err != nil {
		return Config{}, err
	}
	disk.NewBookCap = n
	if err := SaveConfig(h.Dir, disk); err != nil {
		return Config{}, err
	}
	h.mu.Lock()
	changed := h.Cfg.NewBookCap != n
	h.Cfg.NewBookCap = n
	cfg := h.Cfg
	h.mu.Unlock()
	h.G.SetNewBookCap(n)
	if changed {
		h.L.Event("", "", "settings", "new books per Sync set to %d", n)
	}
	h.L.Changed()
	return cfg, nil
}

// inside reports whether p is dir or inside it.
func inside(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// VolumeStatus tells whether a connected Kobo syncs with this hub
// ("this"), with another ebook_sync library or an old pairing ("other"),
// or with the Kobo store ("store"). deviceID is set for "this".
func (h *Hub) VolumeStatus(v *pairing.Volume) (status, deviceID string) {
	conf, err := os.ReadFile(v.ConfPath())
	if err != nil {
		return "unknown", ""
	}
	return h.ConfStatus(conf)
}

// ConfStatus is VolumeStatus for the contents of a Kobo's settings file.
func (h *Hub) ConfStatus(conf []byte) (status, deviceID string) {
	ep, _ := pairing.GetKey(conf, pairing.Section, "api_endpoint")
	i := strings.Index(ep, "/kobo/")
	if i < 0 {
		return "store", ""
	}
	token := strings.TrimRight(ep[i+len("/kobo/"):], "/")
	var revoked int
	err := h.S.DB.QueryRow(`SELECT device_id, revoked FROM devices WHERE token_hash = ?`, gateway.TokenHash(token)).Scan(&deviceID, &revoked)
	if err != nil || revoked != 0 {
		return "other", ""
	}
	return "this", deviceID
}

// PairOutcome reports a USB pairing.
type PairOutcome struct {
	DeviceID string              `json:"device_id"`
	Endpoint string              `json:"endpoint"` // with the token hidden
	Volume   *pairing.Volume     `json:"volume"`
	Baseline pairing.Baseline    `json:"baseline"`
	Result   *pairing.PairResult `json:"result"` // Previous with any token hidden
	Warnings []string            `json:"warnings"`
	// The settings file pairing changed and its backup on the Kobo, as
	// paths from the Kobo's top folder.
	ConfFile         string `json:"conf_file"`
	DeviceBackupFile string `json:"device_backup_file"`
}

// RedactEndpoint hides the token in an endpoint URL.
func RedactEndpoint(ep string) string {
	if i := strings.Index(ep, "/kobo/"); i >= 0 {
		return ep[:i] + "/kobo/…"
	}
	return ep
}

// ErrUnverifiedFirmware means the Kobo runs a firmware version pairing has
// not been verified with; Pair needs force to go ahead.
var ErrUnverifiedFirmware = errors.New("unverified firmware")

// ErrNoAddress means this computer has no private network address to give
// the Kobo.
var ErrNoAddress = errors.New("no private network address found; connect this computer to the same Wi-Fi as the Kobo")

// Pair points a mounted Kobo at this hub (plan section 2.2). An empty ip
// picks this computer's first private address.
func (h *Hub) Pair(v *pairing.Volume, ip string, force bool) (*PairOutcome, error) {
	out := &PairOutcome{Volume: v}
	if !v.LibraTwo() {
		out.Warnings = append(out.Warnings, fmt.Sprintf("This Kobo (%s) has not been tested; only the Libra 2 has.", v.Model))
	}
	if v.FirmwareMajor() != 4 && !force {
		return nil, fmt.Errorf("%w: the Kobo's firmware %s has not been tested (only 4.x has)", ErrUnverifiedFirmware, v.Firmware)
	}
	if ip == "" {
		addrs := pairing.LANAddresses()
		if len(addrs) == 0 {
			return nil, ErrNoAddress
		}
		ip = addrs[0]
		if len(addrs) > 1 {
			out.Warnings = append(out.Warnings, fmt.Sprintf("This computer has several network addresses (%s); the Kobo was given %s. If it cannot connect, pair again with the address of the network the Kobo uses.", strings.Join(addrs, ", "), ip))
		}
	}
	if net.ParseIP(strings.TrimSpace(ip)).To4() == nil {
		return nil, fmt.Errorf("%q is not an IPv4 address like 192.168.1.20", ip)
	}
	ip = strings.TrimSpace(ip)
	cfg := h.Config()
	now := time.Now().UTC()
	devID, token, err := gateway.NewDevice(h.S.DB, now, "Kobo "+v.Model)
	if err != nil {
		return nil, err
	}
	endpoint := fmt.Sprintf("http://%s:%d/kobo/%s", ip, cfg.GatewayPort, token)
	backups := filepath.Join(h.Dir, "backups", v.Serial)
	out.Baseline = pairing.TakeBaseline(v, now)
	res, err := pairing.Pair(v, endpoint, backups, now)
	if err != nil {
		_, _ = h.S.DB.Exec(`DELETE FROM devices WHERE device_id = ?`, devID)
		return nil, err
	}
	res.Previous = RedactEndpoint(res.Previous)
	out.Result, out.DeviceID, out.Endpoint = res, devID, RedactEndpoint(endpoint)
	out.ConfFile, _ = filepath.Rel(v.Root, v.ConfPath())
	out.DeviceBackupFile, _ = filepath.Rel(v.Root, res.DeviceBackup)
	bl, _ := json.Marshal(out.Baseline)
	_, err = h.S.DB.Exec(`UPDATE devices SET serial = ?, model = ?, firmware = ?, endpoint_url = ?, baseline_json = ?, name = ? WHERE device_id = ?`,
		v.Serial, v.Model, v.Firmware, out.Endpoint, string(bl), koboName(v), devID)
	if err != nil {
		return nil, err
	}
	if err := h.endPairings(v.Serial, devID); err != nil {
		return nil, err
	}
	h.L.Event(devID, "", "usb_paired", "endpoint set to %s", out.Endpoint)
	if cfg.WelcomeBook {
		if err := h.AddWelcomeBook(); err != nil {
			out.Warnings = append(out.Warnings, "Could not add the welcome book: "+err.Error())
		}
	}
	h.L.Changed()
	return out, nil
}

// endPairings ends the pairings of a Kobo: their tokens stop working. The new
// pairing, if there is one, goes on where they ended.
func (h *Hub) endPairings(serial, newDevice string) error {
	now := model.FormatTime(h.L.Now())
	err := h.S.Tx(context.Background(), func(tx *sql.Tx) error {
		if newDevice != "" {
			return library.TakeOver(tx, newDevice, now)
		}
		return library.EndPairings(tx, `serial = ?1`, serial, now)
	})
	if err != nil {
		return fmt.Errorf("the Kobo's settings are changed, but its old pairing could not be ended here; try again: %w", err)
	}
	return nil
}

// koboName is what the app calls a Kobo.
func koboName(v *pairing.Volume) string {
	return "Kobo " + v.Model + " (" + v.Serial[max(0, len(v.Serial)-4):] + ")"
}

// Unpair restores the Kobo's original endpoint and forgets the device(s)
// paired with it.
func (h *Hub) Unpair(v *pairing.Volume) (string, error) {
	from, err := pairing.Unpair(v, time.Now())
	if err != nil {
		return "", err
	}
	if err := h.endPairings(v.Serial, ""); err != nil {
		return from, err
	}
	if from == "" {
		h.L.Event("", "", "usb_unpaired", "no backup was on the Kobo; set its endpoint back to %s", pairing.StoreEndpoint)
	} else {
		h.L.Event("", "", "usb_unpaired", "restored the Kobo's settings from %s", filepath.Base(from))
	}
	h.L.Changed()
	return from, nil
}

// AddWelcomeBook adds a one-page book that tests download and rendering
// end to end (plan section 2.2 step 7). Its bytes never change (for a hub
// that runs on this computer, and for one online), so adding it again is a
// no-op.
func (h *Hub) AddWelcomeBook() error {
	intro := `<p>If you can read this on your Kobo, your computer and your Kobo are connected.</p>
<p>Put books in your Kobo folder on the computer, then tap Sync on the Kobo. New books arrive five at a time; each Sync brings the next five.</p>`
	if h.Online != nil {
		intro = `<p>If you can read this on your Kobo, your Kobo and your ebook_sync server are connected.</p>
<p>Add books in the ebook_sync app, from any computer or phone, then tap Sync on the Kobo. New books arrive five at a time; each Sync brings the next five.</p>`
	}
	body := `<h1>Welcome to ebook_sync</h1>
` + intro + `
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
func Convert(data []byte, name string, preferEPUB bool, opt pipeline.Options) (*pipeline.Artifact, *pipeline.Result, error) {
	opt.Log = slog.Default()
	r, err := pipeline.Analyze(data, name, opt)
	if err != nil {
		return nil, nil, err
	}
	if r.NeedsConfirm != "" {
		return nil, r, fmt.Errorf("the encoding of this text file is not certain; name the right one with --encoding (perhaps %s)", strings.Join(r.Encodings, ", "))
	}
	a, err := r.Build(store.NewUUID(), preferEPUB)
	return a, r, err
}
