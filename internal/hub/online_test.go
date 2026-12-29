package hub

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/kobosim"
	"github.com/JonathanJiWu/ebook_sync/internal/pairing"
	"github.com/JonathanJiWu/ebook_sync/internal/store"
)

func TestParseOrigin(t *testing.T) {
	for in, want := range map[string]string{
		"https://books.example.com":          "https://books.example.com",
		" HTTPS://Books.Example.COM/ ":       "https://books.example.com",
		"https://books.example.com:443":      "https://books.example.com",
		"http://books.example.com:80/":       "http://books.example.com",
		"https://books.example.com:8443":     "https://books.example.com:8443",
		"http://192.168.1.20:8080":           "http://192.168.1.20:8080",
		"http://localhost:8080":              "http://localhost:8080",
		"https://ebook-sync-jw.fly.dev":      "https://ebook-sync-jw.fly.dev",
		"https://xn--bcher-kva.example.com/": "https://xn--bcher-kva.example.com",
	} {
		if got, err := ParseOrigin(in); err != nil || got != want {
			t.Errorf("ParseOrigin(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for in, want := range map[string]string{
		"":                                      "set EBSYNC_PUBLIC_URL",
		"   ":                                   "set EBSYNC_PUBLIC_URL",
		"books.example.com":                     "not a web address",
		"ftp://books.example.com":               "not a web address",
		"https://":                              "not a web address",
		"https://user:secret@books.example.com": "must be only the address",
		"https://books.example.com/ebsync":      "must be only the address",
		"https://books.example.com/?a=1":        "must be only the address",
		"https://books.example.com/#top":        "must be only the address",
		"https://[::1]:8080":                    "IPv4",
		"https://bad_name.example.com":          "valid host name",
		"https://-bad.example.com":              "valid host name",
		"https://books.example.com:0":           "invalid port",
		"https://books.example.com:65536":       "invalid port",
		"https://books.example.com:08080":       "invalid port",
	} {
		if got, err := ParseOrigin(in); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("ParseOrigin(%q) = %q, %v; want an error with %q", in, got, err, want)
		}
	}
}

// onlineHub is a hub running online, at the address of a test server that
// serves its gateway.
func onlineHub(t *testing.T, upstream string) (*Hub, string) {
	t.Helper()
	h := testHub(t, upstream)
	srv := httptest.NewServer(h.G)
	t.Cleanup(srv.Close)
	h.Online = &Online{Origin: srv.URL}
	h.G.SetOrigin(srv.URL)
	return h, srv.URL
}

// browserKobo is the Kobo at v as the browser reads it.
func browserKobo(t *testing.T, v *pairing.Volume) BrowserKobo {
	t.Helper()
	version, err := os.ReadFile(filepath.Join(v.Root, ".kobo", "version"))
	if err != nil {
		t.Fatal(err)
	}
	conf, err := os.ReadFile(v.ConfPath())
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(v.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	return BrowserKobo{Version: string(version), Conf: conf, DBSize: fi.Size()}
}

// zipHas reports whether a file in the zip holds text.
func zipHas(t *testing.T, data []byte, text string) bool {
	t.Helper()
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range z.File {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(r)
		r.Close()
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte(text)) {
			return true
		}
	}
	return false
}

func liveDevices(t *testing.T, h *Hub) []string {
	t.Helper()
	rows, err := h.S.DB.Query(`SELECT device_id FROM devices WHERE revoked = 0 ORDER BY rowid`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out = append(out, id)
	}
	return out
}

// TestBrowserPairSyncUnpair follows pairing from the browser: the hub plans
// the edit, the "browser" writes it, the Kobo syncs through the public
// address, then pairs again and unpairs.
func TestBrowserPairSyncUnpair(t *testing.T) {
	st := kobosim.NewStore(2)
	defer st.Close()
	h, origin := onlineHub(t, st.URL())
	v := testVolume(t, "4.38.21908")

	plan, err := h.PlanBrowserPair(browserKobo(t, v), false)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Volume.Serial != "N418000000042" || plan.Volume.Model != "Libra 2" || len(plan.Warnings) != 0 {
		t.Errorf("plan for a Libra 2: %+v", plan)
	}
	prefix := origin + "/kobo/"
	ep, n := pairing.GetKey(plan.Conf, pairing.Section, "api_endpoint")
	if n != 1 || !strings.HasPrefix(ep, prefix) || len(ep) < len(prefix)+40 {
		t.Fatalf("planned api_endpoint %q", ep)
	}
	if want := strings.Replace(kobosim.StockConf, "api_endpoint=https://storeapi.kobo.com", "api_endpoint="+ep, 1); string(plan.Conf) != want {
		t.Errorf("the plan changes more than api_endpoint:\n%q", plan.Conf)
	}
	if plan.Endpoint != prefix+"…" || plan.Previous != pairing.StoreEndpoint {
		t.Errorf("reported endpoints %q, %q", plan.Endpoint, plan.Previous)
	}
	if !pairing.IsPairBackup(plan.BackupName) {
		t.Errorf("backup name %q", plan.BackupName)
	}
	if b, err := os.ReadFile(filepath.Join(h.Dir, plan.ServerBackup)); err != nil || string(b) != kobosim.StockConf ||
		!strings.HasPrefix(plan.ServerBackup, filepath.Join("backups", "N418000000042")) {
		t.Errorf("the server's copy %q: %v", plan.ServerBackup, err)
	}
	if store.KVGet(h.S.DB, pendingKey(plan.DeviceID)) == "" {
		t.Error("an unconfirmed pairing is not marked pending")
	}
	if books, _ := h.L.Books(nil, "active"); len(books) != 0 {
		t.Errorf("%d books before the browser confirmed the pairing", len(books))
	}

	// The browser writes the plan and confirms it.
	if err := os.WriteFile(v.ConfPath(), plan.Conf, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(v.ConfPath()), plan.BackupName), []byte(kobosim.StockConf), 0o644); err != nil {
		t.Fatal(err)
	}
	done, err := h.FinishBrowserPair(plan.DeviceID, plan.BackupName)
	if err != nil || done.DeviceID != plan.DeviceID || len(done.Warnings) != 0 {
		t.Fatalf("finish: %+v %v", done, err)
	}
	if store.KVGet(h.S.DB, pendingKey(plan.DeviceID)) != "" {
		t.Error("a confirmed pairing is still pending")
	}
	if st, dev := h.ConfStatus(plan.Conf); st != "this" || dev != plan.DeviceID {
		t.Errorf("status of the paired settings: %s %s", st, dev)
	}

	// The Kobo syncs through the public address and gets the welcome book.
	dev := kobosim.New(ep)
	if _, err := dev.Sync(); err != nil {
		t.Fatal(err)
	}
	var welcome *kobosim.Book
	for id, b := range dev.Visible() {
		if h.L.IsHubBook(id) {
			welcome = b
		}
	}
	if welcome == nil || welcome.Title != "Welcome to ebook_sync" || !strings.HasPrefix(welcome.URL, ep+"/") {
		t.Fatalf("after the first sync: %+v", welcome)
	}
	if err := dev.Download(welcome.ID); err != nil {
		t.Fatal(err)
	}
	if !zipHas(t, welcome.File, "ebook_sync server are connected") {
		t.Error("the welcome book online does not speak of the server")
	}

	// Pairing again replaces the token, and adds no second welcome book.
	v2 := browserKobo(t, v)
	plan2, err := h.PlanBrowserPair(v2, false)
	if err != nil {
		t.Fatal(err)
	}
	if plan2.Previous != prefix+"…" {
		t.Errorf("previous endpoint %q should hide the old token", plan2.Previous)
	}
	if _, err := h.FinishBrowserPair(plan2.DeviceID, plan2.BackupName); err != nil {
		t.Fatal(err)
	}
	if resp, _, err := dev.Do(http.MethodGet, "/v1/library/sync", nil, nil); err != nil || resp.StatusCode != http.StatusForbidden {
		t.Errorf("the replaced token still works: %v %v", resp, err)
	}
	if books, _ := h.L.Books(nil, "active"); len(books) != 1 {
		t.Errorf("%d books after pairing again, want the one welcome book", len(books))
	}
	if live := liveDevices(t, h); len(live) != 1 || live[0] != plan2.DeviceID {
		t.Errorf("devices after pairing again: %v", live)
	}

	// Cancelling a confirmed pairing changes nothing; cancelling one the
	// browser could not finish forgets it.
	if err := h.CancelBrowserPair(plan2.DeviceID); err != nil || len(liveDevices(t, h)) != 1 {
		t.Errorf("cancel after confirming: %v, devices %v", err, liveDevices(t, h))
	}
	plan3, err := h.PlanBrowserPair(v2, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.CancelBrowserPair(plan3.DeviceID); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := h.S.DB.QueryRow(`SELECT COUNT(*) FROM devices WHERE device_id = ?`, plan3.DeviceID).Scan(&left); err != nil || left != 0 {
		t.Errorf("a cancelled pairing left %d rows (%v)", left, err)
	}
	if _, err := h.FinishBrowserPair(plan3.DeviceID, plan3.BackupName); err == nil {
		t.Error("finished a cancelled pairing")
	}

	// Unpairing puts back the settings from the oldest pairing backup.
	paired := plan2.Conf
	oldest := pairing.ConfName + ".ebsync-20261201T120000Z"
	newer := pairing.ConfName + ".ebsync-20261201T120500Z"
	up, err := h.PlanBrowserUnpair(BrowserKobo{Version: v2.Version, Conf: paired, DBSize: v2.DBSize}, []BackupFile{
		{Name: newer},
		{Name: "notes.txt", Data: []byte("not a backup")},
		{Name: oldest, Data: []byte(kobosim.StockConf)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(up.Conf) != kobosim.StockConf || up.Endpoint != pairing.StoreEndpoint {
		t.Errorf("unpair plan: endpoint %q, conf\n%q", up.Endpoint, up.Conf)
	}
	if up.RestoredFrom != pairing.UsedBackupName(oldest) || !strings.HasPrefix(up.SaveAs, pairing.ConfName+".ebsync-unpair-") {
		t.Errorf("unpair plan: restored from %q, save as %q", up.RestoredFrom, up.SaveAs)
	}
	if fmt.Sprint(up.Retire) != fmt.Sprint([]Rename{{oldest, pairing.UsedBackupName(oldest)}, {newer, pairing.UsedBackupName(newer)}}) {
		t.Errorf("retire %v", up.Retire)
	}
	if err := h.FinishBrowserUnpair("N418000000042", up.RestoredFrom, up.DeviceID); err != nil {
		t.Fatal(err)
	}
	if live := liveDevices(t, h); len(live) != 0 {
		t.Errorf("devices after unpairing: %v", live)
	}

	// With no backup, unpairing points the Kobo at the store.
	up, err = h.PlanBrowserUnpair(BrowserKobo{Version: v2.Version, Conf: paired, DBSize: v2.DBSize}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ep, _ := pairing.GetKey(up.Conf, pairing.Section, "api_endpoint"); ep != pairing.StoreEndpoint || up.RestoredFrom != "" {
		t.Errorf("unpair without a backup: %q, restored from %q", ep, up.RestoredFrom)
	}
	for _, c := range [][2]string{
		{"../N418000000042", ""},
		{"N418000000042,4.1.15", ""},
		{"", ""},
		{"N418000000042", "../../config.json"},
		{"N418000000042", pairing.ConfName + ".ebsync-20261201T120000Z"},
	} {
		if err := h.FinishBrowserUnpair(c[0], c[1], ""); err == nil {
			t.Errorf("FinishBrowserUnpair(%q, %q) took it", c[0], c[1])
		}
	}
}

func TestBrowserPairRefusals(t *testing.T) {
	local := testHub(t, "http://127.0.0.1:1")
	k := browserKobo(t, testVolume(t, "4.38.21908"))
	if _, err := local.PlanBrowserPair(k, false); !errors.Is(err, errOffline) {
		t.Errorf("pairing from the browser on this computer: %v", err)
	}
	if _, _, err := local.ManualPair(); !errors.Is(err, errOffline) {
		t.Errorf("manual pairing on this computer: %v", err)
	}
	if _, err := local.PlanBrowserUnpair(k, nil); !errors.Is(err, errOffline) {
		t.Errorf("unpairing from the browser on this computer: %v", err)
	}

	h, _ := onlineHub(t, "http://127.0.0.1:1")
	notSetUp := k
	notSetUp.DBSize = 0
	newer := browserKobo(t, testVolume(t, "5.2.10000"))
	other := k
	other.Version = "N418000000042,4.1.15,4.38.21908,4.1.15,4.1.15,00000000-0000-0000-0000-000000000999"
	for name, c := range map[string]struct {
		k    BrowserKobo
		want string
	}{
		"not set up":     {notSetUp, "KoboReader.sqlite"},
		"firmware 5":     {newer, "ebook_sync is made for Kobo firmware 4.x, and this Kobo has 5.2.10000"},
		"not a Kobo's":   {BrowserKobo{Version: k.Version, Conf: []byte("hello\n"), DBSize: 1}, ""},
		"empty settings": {BrowserKobo{Version: k.Version, DBSize: 1}, ""},
		"bad serial":     {BrowserKobo{Version: "../../x,4.1.15,4.38.21908", Conf: k.Conf, DBSize: 1}, "serial"},
		"no version":     {BrowserKobo{Conf: k.Conf, DBSize: 1}, "serial"},
		"binary version": {BrowserKobo{Version: "N41\x00", Conf: k.Conf, DBSize: 1}, "does not look like"},
		"a huge version": {BrowserKobo{Version: strings.Repeat("N", pairing.MaxVersionBytes+1), Conf: k.Conf, DBSize: 1}, "does not look like"},
	} {
		if _, err := h.PlanBrowserPair(c.k, false); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want an error with %q", name, err, c.want)
		}
	}
	var n int
	if err := h.S.DB.QueryRow(`SELECT COUNT(*) FROM devices`).Scan(&n); err != nil || n != 0 {
		t.Errorf("refused pairings left %d devices (%v)", n, err)
	}
	if _, err := os.Stat(filepath.Join(h.Dir, "backups", "N418000000042")); err == nil {
		if entries, _ := os.ReadDir(filepath.Join(h.Dir, "backups", "N418000000042")); len(entries) != 0 {
			t.Errorf("refused pairings kept %d backups", len(entries))
		}
	}

	// Untested firmware goes ahead when asked twice; another model gets a
	// warning.
	if _, err := h.PlanBrowserPair(newer, true); err != nil {
		t.Errorf("forced pairing: %v", err)
	}
	if plan, err := h.PlanBrowserPair(other, false); err != nil || len(plan.Warnings) != 1 || !strings.Contains(plan.Warnings[0], "made for the Kobo Libra 2") {
		t.Errorf("another model: %+v %v", plan, err)
	}
	if _, err := h.FinishBrowserPair("no-such-device", ""); err == nil {
		t.Error("finished a pairing that does not exist")
	}
}

func TestManualPair(t *testing.T) {
	st := kobosim.NewStore(1)
	defer st.Close()
	h, origin := onlineHub(t, st.URL())
	id, ep, err := h.ManualPair()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(ep, origin+"/kobo/") || store.KVGet(h.S.DB, ManualKey(id)) == "" {
		t.Errorf("manual pairing: %s %s", id, ep)
	}
	var stored string
	if err := h.S.DB.QueryRow(`SELECT endpoint_url FROM devices WHERE device_id = ?`, id).Scan(&stored); err != nil || stored != origin+"/kobo/…" {
		t.Errorf("stored endpoint %q (%v)", stored, err)
	}
	dev := kobosim.New(ep)
	if _, err := dev.Sync(); err != nil {
		t.Fatalf("a Kobo set up by hand: %v", err)
	}
	var bound string
	if err := h.S.DB.QueryRow(`SELECT COALESCE(bound_at, '') FROM devices WHERE device_id = ?`, id).Scan(&bound); err != nil || bound == "" {
		t.Errorf("not bound after a sync (%v)", err)
	}
}

// TestOldPairingNotEnded: if the pairing that a Kobo had before cannot be
// ended, as when the disk is full, the person is told: its token still works.
func TestOldPairingNotEnded(t *testing.T) {
	v := testVolume(t, "4.38.21908")
	h, _ := onlineHub(t, "http://127.0.0.1:1")
	pair := func() error { _, err := h.Pair(v, "192.168.1.20", false); return err }
	if err := pair(); err != nil {
		t.Fatal(err)
	}
	plan, err := h.PlanBrowserPair(browserKobo(t, v), false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.S.DB.Exec(`CREATE TRIGGER full BEFORE UPDATE OF revoked ON devices BEGIN SELECT RAISE(ABORT, 'the disk is full'); END`); err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]func() error{
		"pair":                  pair,
		"pair in the browser":   func() error { _, err := h.FinishBrowserPair(plan.DeviceID, ""); return err },
		"unpair":                func() error { _, err := h.Unpair(v); return err },
		"unpair in the browser": func() error { return h.FinishBrowserUnpair(v.Serial, "", "") },
	} {
		if err := f(); err == nil || !strings.Contains(err.Error(), "the disk is full") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestServeOnline runs an online hub: it listens, answers on one address,
// checks its own public address soon after it starts, and stops.
func TestServeOnline(t *testing.T) {
	old := firstCheck
	firstCheck = 10 * time.Millisecond
	defer func() { firstCheck = old }()
	h := testHub(t, "http://127.0.0.1:1")
	if err := h.ServeOnline(context.Background(), "127.0.0.1:0", h.G); err == nil {
		t.Error("served online without a public address")
	}
	addr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	h.Online = &Online{Origin: "http://" + addr}
	h.G.SetOrigin(h.Online.Origin)
	listening := make(chan struct{})
	h.OnListening = func() { close(listening) }
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- h.ServeOnline(ctx, addr, h.G) }()
	select {
	case <-listening:
	case err := <-errc:
		t.Fatal(err)
	}
	for i := 0; i < 500 && h.LastCheck() == nil; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if c := h.LastCheck(); c == nil || !c.OK {
		t.Errorf("the check of the public address: %+v", c)
	}
	cancel()
	select {
	case err := <-errc:
		if err != nil {
			t.Errorf("ServeOnline: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("ServeOnline did not stop")
	}

	// A public address that leads elsewhere fails the check, and the
	// result is kept for the app.
	h.Online = &Online{Origin: "http://127.0.0.1:1"}
	if c := h.CheckOrigin(context.Background()); c.OK || h.LastCheck().OK || h.LastCheck().Problem == "" {
		t.Errorf("check of an address nothing answers at: %+v", c)
	}
}

// failFirst fails the first n checks, as a new address does until its name
// and certificate work, and passes the rest on to the address.
type failFirst struct {
	mu       sync.Mutex
	n, calls int
}

func (f *failFirst) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.calls++
	fail := f.calls <= f.n
	f.mu.Unlock()
	if fail {
		return nil, errors.New("no such host")
	}
	return (&http.Transport{DisableKeepAlives: true, DisableCompression: true}).RoundTrip(r)
}

func (f *failFirst) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// After a failed check of the public address, the hub checks again after
// each of retryChecks, and after that every CheckInterval, as it does once a
// check passes.
func TestCheckRetries(t *testing.T) {
	oldFirst, oldRetries, oldInterval := firstCheck, retryChecks, CheckInterval
	firstCheck, retryChecks, CheckInterval = 10*time.Millisecond, []time.Duration{10 * time.Millisecond, 20 * time.Millisecond}, time.Hour
	defer func() { firstCheck, retryChecks, CheckInterval = oldFirst, oldRetries, oldInterval }()
	h := testHub(t, "http://127.0.0.1:1")
	srv := httptest.NewServer(h.G)
	defer srv.Close()
	h.Online = &Online{Origin: srv.URL}
	h.G.SetOrigin(srv.URL)
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		for i := 0; i < 500 && !ok(); i++ {
			time.Sleep(10 * time.Millisecond)
		}
		if !ok() {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
	// run starts a check loop; stop ends it and waits until it has.
	run := func(tr *failFirst) (stop func()) {
		h.checkTransport = tr
		h.mu.Lock()
		h.check = nil
		h.mu.Unlock()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { h.checkLoop(ctx); close(done) }()
		return func() { cancel(); <-done }
	}

	// Two failed checks, then one that passes; the next is CheckInterval
	// away.
	tr := &failFirst{n: 2}
	stop := run(tr)
	waitFor("a check that passes", func() bool { c := h.LastCheck(); return c != nil && c.OK })
	time.Sleep(100 * time.Millisecond)
	stop()
	if n := tr.count(); n != 3 {
		t.Errorf("%d checks, want 3: two that failed and one that passed", n)
	}

	// After as many retries as retryChecks has, the hub waits CheckInterval.
	tr = &failFirst{n: 3}
	stop = run(tr)
	defer stop()
	waitFor("three checks", func() bool { return tr.count() >= 3 })
	time.Sleep(100 * time.Millisecond)
	if n, c := tr.count(), h.LastCheck(); n != 3 || c == nil || c.OK {
		t.Errorf("%d checks, the last %+v; want 3 that failed", n, c)
	}
}
