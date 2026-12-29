package hub

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/gateway"
	"github.com/JonathanJiWu/ebook_sync/internal/kobosim"
	"github.com/JonathanJiWu/ebook_sync/internal/library"
	"github.com/JonathanJiWu/ebook_sync/internal/pairing"
	"github.com/JonathanJiWu/ebook_sync/internal/store"
	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
)

func testHub(t *testing.T, upstream string) *Hub {
	t.Helper()
	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.Upstream = upstream
	cfg.KoboFolder = filepath.Join(dir, "Kobo")
	if err := SaveConfig(dir, cfg); err != nil {
		t.Fatal(err)
	}
	h, err := Open(dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	return h
}

func testVolume(t *testing.T, firmware string) *pairing.Volume {
	t.Helper()
	root := t.TempDir()
	if err := kobosim.MakeVolume(root, "N418000000042", firmware); err != nil {
		t.Fatal(err)
	}
	v, err := pairing.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// endpointToken reads the token the Kobo's settings now point at.
func endpointToken(t *testing.T, v *pairing.Volume, prefix string) (string, string) {
	t.Helper()
	conf, err := os.ReadFile(v.ConfPath())
	if err != nil {
		t.Fatal(err)
	}
	ep, n := pairing.GetKey(conf, pairing.Section, "api_endpoint")
	if n != 1 || !strings.HasPrefix(ep, prefix) {
		t.Fatalf("api_endpoint = %q (%d times), want %s<token>", ep, n, prefix)
	}
	return ep, strings.TrimPrefix(ep, prefix)
}

// TestPairSyncUnpair follows the first-run path (plan section 2.2): pair over
// USB, sync the welcome book over Wi-Fi, re-pair, then unpair.
func TestPairSyncUnpair(t *testing.T) {
	st := kobosim.NewStore(2)
	defer st.Close()
	h := testHub(t, st.URL())
	v := testVolume(t, "4.38.21908")

	out, err := h.Pair(v, "192.168.1.20", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Warnings) != 0 {
		t.Errorf("warnings for a Libra 2 on 4.x: %v", out.Warnings)
	}
	if out.Baseline.StoreBooks != 2 || out.Baseline.SideloadedBooks != 1 || out.Baseline.Error != "" {
		t.Errorf("baseline = %+v", out.Baseline)
	}
	// The copy of the Kobo's database that was counted is gone again: it
	// holds what its owner read and wrote, and the Kobo account's keys.
	_ = filepath.WalkDir(h.Dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && strings.Contains(d.Name(), "KoboReader") {
			t.Errorf("pairing left %s", p)
		}
		return nil
	})
	if out.Endpoint != "http://192.168.1.20:28765/kobo/…" {
		t.Errorf("reported endpoint %q should hide the token", out.Endpoint)
	}
	ep, token := endpointToken(t, v, "http://192.168.1.20:28765/kobo/")
	conf, _ := os.ReadFile(v.ConfPath())
	if want := strings.Replace(kobosim.StockConf, "api_endpoint=https://storeapi.kobo.com", "api_endpoint="+ep, 1); string(conf) != want {
		t.Errorf("pairing changed more than api_endpoint:\n%q", conf)
	}
	var clear int
	if err := h.S.DB.QueryRow(`SELECT COUNT(*) FROM devices WHERE endpoint_url LIKE ? OR baseline_json LIKE ?`, "%"+token+"%", "%"+token+"%").Scan(&clear); err != nil || clear != 0 {
		t.Errorf("the token is stored in clear (%d rows, %v)", clear, err)
	}

	// The Kobo, now on Wi-Fi, gets the welcome book and keeps its store books.
	srv := httptest.NewServer(h.G)
	defer srv.Close()
	dev := kobosim.New(srv.URL + "/kobo/" + token)
	if err := dev.Init(); err != nil {
		t.Fatal(err)
	}
	if _, err := dev.Sync(); err != nil {
		t.Fatal(err)
	}
	var hubBooks, storeBooks []*kobosim.Book
	for id, b := range dev.Visible() {
		if h.L.IsHubBook(id) {
			hubBooks = append(hubBooks, b)
		} else {
			storeBooks = append(storeBooks, b)
		}
	}
	if len(hubBooks) != 1 || hubBooks[0].Title != "Welcome to ebook_sync" || len(storeBooks) != 2 {
		t.Fatalf("after the first sync: hub %v, store %v", hubBooks, storeBooks)
	}
	if err := dev.Download(hubBooks[0].ID); err != nil {
		t.Fatal(err)
	}

	// Pairing the same Kobo again replaces its token and does not add a
	// second welcome book.
	if _, err := h.Pair(v, "192.168.1.21", false); err != nil {
		t.Fatal(err)
	}
	_, token2 := endpointToken(t, v, "http://192.168.1.21:28765/kobo/")
	if token2 == token {
		t.Error("re-pairing reused the token")
	}
	if resp, _, err := dev.Do(http.MethodGet, "/v1/library/sync", nil, nil); err != nil || resp.StatusCode != http.StatusForbidden {
		t.Errorf("the replaced token still works: %v %v", resp, err)
	}
	if books, _ := h.L.Books(nil, "active"); len(books) != 1 {
		t.Errorf("%d books after re-pairing, want the one welcome book", len(books))
	}

	// Unpairing restores the stock settings byte for byte.
	if _, err := h.Unpair(v); err != nil {
		t.Fatal(err)
	}
	if conf, _ := os.ReadFile(v.ConfPath()); string(conf) != kobosim.StockConf {
		t.Errorf("unpair left:\n%q", conf)
	}
	var live int
	if err := h.S.DB.QueryRow(`SELECT COUNT(*) FROM devices WHERE revoked = 0`).Scan(&live); err != nil || live != 0 {
		t.Errorf("%d devices still paired after unpair (%v)", live, err)
	}
}

// TestOneSecret: programs that start at the same moment, the first time ever,
// use the same secret, so that the link of each opens the app.
func TestOneSecret(t *testing.T) {
	for range 20 {
		dir := t.TempDir()
		secrets, begin := make(chan string, 2), make(chan struct{})
		for range 2 {
			h, err := Open(dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err != nil {
				t.Fatal(err)
			}
			defer h.Close()
			go func() {
				<-begin
				s, err := h.UISecret()
				if err != nil {
					t.Error(err)
				}
				secrets <- s
			}()
		}
		close(begin)
		if a, b := <-secrets, <-secrets; a != b || len(a) < 32 {
			t.Fatalf("secrets %q and %q", a, b)
		}
	}
}

// TestStopCutsOff: nothing goes on after the hub has stopped, when its
// library is closed.
func TestStopCutsOff(t *testing.T) {
	old := endTime
	endTime = 100 * time.Millisecond
	defer func() { endTime = old }()
	h := testHub(t, "http://127.0.0.1:1")
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	begun, over := make(chan struct{}), make(chan struct{})
	srv := h.server(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(begun)
		<-r.Context().Done()
		close(over)
	}))
	go func() { _ = srv.Serve(l) }()
	go func() {
		if resp, err := http.Get("http://" + l.Addr().String()); err == nil {
			resp.Body.Close()
		}
	}()
	<-begun
	h.shutDown(srv)
	select {
	case <-over:
	case <-time.After(2 * time.Second):
		t.Error("a request goes on")
	}
}

// TestCrashIsLogged: a request that crashes ends alone, and the log says why.
func TestCrashIsLogged(t *testing.T) {
	h := testHub(t, "http://127.0.0.1:1")
	var log bytes.Buffer
	h.Log = slog.New(slog.NewTextHandler(&log, nil))
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := h.server(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("oh no") }))
	ended := make(chan struct{})
	go func() { _ = srv.Serve(l); close(ended) }()
	if resp, err := http.Get("http://" + l.Addr().String()); err == nil {
		t.Errorf("answered %s", resp.Status)
	}
	h.shutDown(srv)
	<-ended
	if s := log.String(); !strings.Contains(s, "level=ERROR") || !strings.Contains(s, "panic serving") || !strings.Contains(s, "oh no") {
		t.Errorf("log: %q", s)
	}
}

func TestPairChecksFirmware(t *testing.T) {
	h := testHub(t, "http://127.0.0.1:1")
	v := testVolume(t, "5.2.10000")
	want := "ebook_sync is made for Kobo firmware 4.x, and this Kobo has 5.2.10000"
	if _, err := h.Pair(v, "192.168.1.20", false); !errors.Is(err, ErrUnverifiedFirmware) || err.Error() != want {
		t.Fatalf("paired without --force, or did not say why not: %v", err)
	}
	if conf, _ := os.ReadFile(v.ConfPath()); string(conf) != kobosim.StockConf {
		t.Error("a refused pairing changed the Kobo's settings")
	}
	if ids, _ := os.ReadDir(filepath.Join(h.Dir, "backups")); len(ids) != 0 {
		t.Error("a refused pairing left backups")
	}
	if _, err := h.Pair(v, "192.168.1.20", true); err != nil {
		t.Fatalf("forced pairing: %v", err)
	}
	if _, err := h.Pair(v, "fe80::1", true); err == nil {
		t.Error("accepted an IPv6 address; the Kobo's endpoint needs IPv4")
	}
}

func TestUpdateSettings(t *testing.T) {
	h := testHub(t, "http://127.0.0.1:1")
	// A key the app does not change keeps its value in config.json.
	disk, err := LoadConfig(h.Dir)
	if err != nil {
		t.Fatal(err)
	}
	disk.Upstream = "http://127.0.0.1:2"
	if err := SaveConfig(h.Dir, disk); err != nil {
		t.Fatal(err)
	}
	before := h.Config()

	base := t.TempDir()
	file := filepath.Join(base, "a file")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	onKobo := filepath.Join(testVolume(t, "4.38.21908").Root, "Books")
	for _, c := range []struct {
		name string
		s    Settings
		want string
	}{
		{"no folder", Settings{KoboFolder: "  ", NewBookCap: 5}, "choose a Kobo folder"},
		{"relative folder", Settings{KoboFolder: "Books", NewBookCap: 5}, "not a full path"},
		{"cap of 0", Settings{KoboFolder: base, NewBookCap: 0}, "between 1 and"},
		{"cap too high", Settings{KoboFolder: base, NewBookCap: MaxNewBookCap + 1}, "between 1 and"},
		{"inside the data folder", Settings{KoboFolder: filepath.Join(h.Dir, "books"), NewBookCap: 5}, "data folder"},
		{"holds the data folder", Settings{KoboFolder: filepath.Dir(h.Dir), NewBookCap: 5}, "data folder"},
		{"a file", Settings{KoboFolder: file, NewBookCap: 5}, "cannot use"},
		{"on the Kobo", Settings{KoboFolder: onKobo, NewBookCap: 5}, "is on the Kobo"},
	} {
		if _, err := h.UpdateSettings(c.s); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want an error with %q", c.name, err, c.want)
		}
	}
	if _, err := os.Stat(onKobo); !os.IsNotExist(err) {
		t.Errorf("a refused folder was made on the Kobo: %v", err)
	}
	if h.Config() != before || h.G.NewBookCap() != before.NewBookCap {
		t.Errorf("refused settings changed the config: %+v", h.Config())
	}
	if disk, _ := LoadConfig(h.Dir); disk.KoboFolder != before.KoboFolder {
		t.Errorf("refused settings were saved: %+v", disk)
	}

	// Quotes and spaces around a pasted path are dropped.
	folder := filepath.Join(base, "Kobo Books")
	cfg, err := h.UpdateSettings(Settings{KoboFolder: ` "` + folder + `" `, NewBookCap: 7})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.KoboFolder != folder || cfg.NewBookCap != 7 || h.Config() != cfg || h.G.NewBookCap() != 7 {
		t.Errorf("after the change: %+v, gateway cap %d", cfg, h.G.NewBookCap())
	}
	if fi, err := os.Stat(folder); err != nil || !fi.IsDir() {
		t.Errorf("the new Kobo folder was not made: %v", err)
	}
	disk, err = LoadConfig(h.Dir)
	if err != nil || disk.KoboFolder != folder || disk.NewBookCap != 7 || disk.Upstream != "http://127.0.0.1:2" {
		t.Errorf("config.json: %+v %v", disk, err)
	}
	settingsEvents := func() int {
		evs, _ := h.L.Events("", 50)
		n := 0
		for _, e := range evs {
			if e.Kind == "settings" {
				n++
			}
		}
		return n
	}
	if n := settingsEvents(); n != 2 {
		t.Errorf("%d settings events, want one for the folder and one for the cap", n)
	}
	if _, err := h.UpdateSettings(Settings{KoboFolder: folder, NewBookCap: 7}); err != nil {
		t.Fatal(err)
	}
	if n := settingsEvents(); n != 2 {
		t.Errorf("saving the same settings again logged %d events", n-2)
	}
}

// TestSettingsSavedTogether: settings saved at the same time, in two windows,
// leave one of the two: in the file, in the running hub, and in both the same.
func TestSettingsSavedTogether(t *testing.T) {
	h := testHub(t, "http://127.0.0.1:1")
	base := t.TempDir()
	for round := range 40 {
		var wg sync.WaitGroup
		for i := range 4 {
			wg.Go(func() {
				s := Settings{KoboFolder: filepath.Join(base, fmt.Sprint(i)), NewBookCap: 1 + i}
				if _, err := h.UpdateSettings(s); err != nil {
					t.Errorf("round %d: %v", round, err)
				}
			})
		}
		wg.Wait()
		disk, err := LoadConfig(h.Dir)
		if err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		if cfg := h.Config(); disk != cfg || h.G.NewBookCap() != cfg.NewBookCap || filepath.Base(cfg.KoboFolder) != fmt.Sprint(cfg.NewBookCap-1) {
			t.Fatalf("round %d: the file has %s and %d, the hub %s and %d, the gateway %d", round,
				disk.KoboFolder, disk.NewBookCap, cfg.KoboFolder, cfg.NewBookCap, h.G.NewBookCap())
		}
	}
}

// TestBrokenSettings: a settings file that cannot be read is named, with
// what to do about it.
func TestBrokenSettings(t *testing.T) {
	for _, text := range []string{"", "{", `{"new_book_cap": "five"}`} {
		dir := t.TempDir()
		p := filepath.Join(dir, "config.json")
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		h, err := Open(dir, nil)
		if err == nil {
			h.Close()
			t.Errorf("%q: opened", text)
			continue
		}
		if !strings.Contains(err.Error(), p) || !strings.Contains(err.Error(), "delete it") {
			t.Errorf("%q: %v", text, err)
		}
		if b, _ := os.ReadFile(p); string(b) != text {
			t.Errorf("%q: the file was changed to %q", text, b)
		}
	}
}

func TestVolumeStatus(t *testing.T) {
	h := testHub(t, "http://127.0.0.1:1")
	other := testHub(t, "http://127.0.0.1:1")
	v := testVolume(t, "4.38.21908")
	status := func() string {
		t.Helper()
		s, _ := h.VolumeStatus(v)
		return s
	}
	if s := status(); s != "store" {
		t.Errorf("a stock Kobo: %s", s)
	}
	out, err := h.Pair(v, "192.168.1.20", false)
	if err != nil {
		t.Fatal(err)
	}
	if s, id := h.VolumeStatus(v); s != "this" || id != out.DeviceID {
		t.Errorf("after pairing: %s %q, want this %q", s, id, out.DeviceID)
	}
	if _, err := other.Pair(v, "192.168.1.21", false); err != nil {
		t.Fatal(err)
	}
	if s := status(); s != "other" {
		t.Errorf("paired with another library: %s", s)
	}
	out, err = h.Pair(v, "192.168.1.20", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := gateway.RevokeDevice(h.S.DB, time.Now(), out.DeviceID); err != nil {
		t.Fatal(err)
	}
	if s := status(); s != "other" {
		t.Errorf("a forgotten Kobo: %s", s)
	}
	if _, err := h.Unpair(v); err != nil {
		t.Fatal(err)
	}
	if s := status(); s != "store" {
		t.Errorf("after unpairing: %s", s)
	}
	if err := os.Remove(v.ConfPath()); err != nil {
		t.Fatal(err)
	}
	if s := status(); s != "unknown" {
		t.Errorf("without its settings file: %s", s)
	}
}

// freePort returns a port that nothing listens on, a different one each
// time. It counts up from 24000, below the ports the system hands out by
// itself (from 32768 on Linux, 49152 on Windows and macOS, by default): a
// port the system handed out could go to another test's connection before
// the hub listens on it. The tests of cmd/ebsync, which run at the same
// time, count up from 21000.
func freePort(t *testing.T) int {
	t.Helper()
	ports.Lock()
	defer ports.Unlock()
	for ports.next < 3000 {
		p := 24000 + ports.next
		ports.next++
		if l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p)); err == nil {
			l.Close()
			return p
		}
	}
	t.Fatal("no free port from 24000 to 26999")
	return 0
}

var ports struct {
	sync.Mutex
	next int
}

// TestNoWatcherOnTheKobo: a Kobo folder on a Kobo, set before the hub
// refused one, is not watched, so the hub writes nothing on the Kobo.
func TestNoWatcherOnTheKobo(t *testing.T) {
	h := testHub(t, "http://127.0.0.1:1")
	folder := filepath.Join(testVolume(t, "4.38.21908").Root, "Books")
	h.Cfg.KoboFolder, h.Cfg.Watch = folder, true
	h.serveCtx = context.Background()
	h.restartWatcher()
	defer h.stopServing()
	if h.watchStop != nil || !strings.Contains(h.WatchError(), "is on the Kobo") {
		t.Fatalf("watcher started: %v, error %q", h.watchStop != nil, h.WatchError())
	}
	if _, err := os.Stat(folder); !os.IsNotExist(err) {
		t.Errorf("the folder was made on the Kobo: %v", err)
	}
}

// TestDailyCare: a hub that serves copies its database, deletes what is over
// and clears what was left half-written, at its start and once a day.
func TestDailyCare(t *testing.T) {
	old := careInterval
	careInterval = 10 * time.Millisecond
	defer func() { careInterval = old }()
	h := testHub(t, "http://127.0.0.1:1")
	h.Cfg.GatewayPort, h.Cfg.UIPort, h.Cfg.Watch = freePort(t), freePort(t), false
	var mu sync.Mutex
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	h.L.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	res, err := h.L.Ingest(library.IngestRequest{Filename: "Gone.epub", Data: testbooks.EPUB(testbooks.Spec{Title: "Gone", Author: "Ada Writer",
		Language: "en", UniqueID: "urn:uuid:00000000-0000-4000-8000-000000000303", Chapters: testbooks.Prose(303, 3, nil)})})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.L.Trash(res.BookID, true); err != nil {
		t.Fatal(err)
	}
	half := filepath.Join(h.Dir, "blobs", "tmp", "put-1")
	leaveHalf := func() { // a file from the second day, half-written
		t.Helper()
		if err := os.WriteFile(half, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		at := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
		if err := os.Chtimes(half, at, at); err != nil {
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- h.Serve(ctx, http.NotFoundHandler()) }()
	copied := func(day string) bool {
		_, err := os.Stat(filepath.Join(h.Dir, "library-copies", "library-"+day+".db"))
		return err == nil
	}
	wait := func(what string, done func() bool) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); !done(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal(what)
			}
		}
	}
	wait("no copy at the start", func() bool { return copied("2026-12-01") })
	if _, err := h.L.Book(nil, res.BookID); err != nil {
		t.Errorf("the book in the Trash went too early: %v", err)
	}
	for _, day := range []string{"2027-01-01", "2027-01-02"} { // over on two days in a row
		leaveHalf()
		mu.Lock()
		now, _ = time.Parse(time.DateOnly, day)
		mu.Unlock()
		wait("the half-written file is still there on "+day, func() bool { // it goes last
			_, err := os.Stat(half)
			return errors.Is(err, os.ErrNotExist)
		})
		if !copied(day) {
			t.Error("no copy on " + day)
		}
	}
	if _, err := h.L.Book(nil, res.BookID); !errors.Is(err, library.ErrNotFound) {
		t.Errorf("the deleted book is still there after 32 days: %v", err)
	}

	// A copy that cannot be made is told in the app.
	if err := os.Rename(filepath.Join(h.Dir, "library-copies"), filepath.Join(h.Dir, "elsewhere")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.Dir, "library-copies"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	now = now.AddDate(0, 0, 1)
	mu.Unlock()
	wait("a failed copy is not in the list of events", func() bool {
		events, _ := h.L.Events("", 10)
		return slices.ContainsFunc(events, func(e library.EventRow) bool { return e.Kind == "copy_failed" && e.Detail != "" })
	})
	cancel()
	if err := <-served; err != nil {
		t.Error(err)
	}
}

// TestKoboAfterRecovery: a Kobo goes on syncing with a library whose database
// was damaged and replaced by a daily copy.
func TestKoboAfterRecovery(t *testing.T) {
	st := kobosim.NewStore(1)
	defer st.Close()
	h := testHub(t, st.URL())
	h.Cfg.WelcomeBook = false
	book := func(title string, seed uint64, edits map[int]int) library.IngestRequest {
		return library.IngestRequest{Filename: title + ".epub", Data: testbooks.EPUB(testbooks.Spec{Title: title, Author: "Ada Writer", Language: "en",
			UniqueID: fmt.Sprintf("urn:uuid:00000000-0000-4000-8000-%012d", seed), Chapters: testbooks.Prose(seed, 3, edits)})}
	}
	add := func(h *Hub, r library.IngestRequest) string {
		t.Helper()
		res, err := h.L.Ingest(r)
		if err != nil || res.Outcome != library.OutcomePublished {
			t.Fatalf("add: %+v, %v", res, err)
		}
		return res.BookID
	}
	v := testVolume(t, "4.38.21908")
	if _, err := h.Pair(v, "192.168.1.20", false); err != nil {
		t.Fatal(err)
	}
	_, token := endpointToken(t, v, "http://192.168.1.20:28765/kobo/")
	srv := httptest.NewServer(h.G)
	dev := kobosim.New(srv.URL + "/kobo/" + token)
	sync := func() {
		t.Helper()
		if _, err := dev.Sync(); err != nil {
			t.Fatalf("sync: %v", err)
		}
	}
	kept, changed := add(h, book("Kept", 601, nil)), add(h, book("Changed", 602, nil))
	sync()
	if _, err := h.S.Copy(time.Now()); err != nil {
		t.Fatal(err)
	}
	// After the copy, a book comes, one goes, and one gets a new version.
	late := add(h, book("Late", 603, nil))
	if got := add(h, book("Changed", 602, map[int]int{1: 2})); got != changed {
		t.Fatal("the new version is another book")
	}
	if err := h.L.Trash(kept, true); err != nil {
		t.Fatal(err)
	}
	sync()
	if !dev.Books[kept].Removed || dev.Books[late] == nil {
		t.Fatal("the Kobo did not follow")
	}
	srv.Close()
	h.Close()
	db := filepath.Join(h.Dir, "library.db")
	b, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	clear(b[4096:20480])
	if err := os.WriteFile(db, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(h.Dir, h.Log); err == nil {
		t.Fatal("opened a damaged library")
	}
	if _, err := store.Recover(h.Dir, time.Now()); err != nil {
		t.Fatal(err)
	}

	h, err = Open(h.Dir, h.Log)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	srv = httptest.NewServer(h.G)
	defer srv.Close()
	dev.Base = srv.URL + "/kobo/" + token
	sync()
	// What the library no longer knows of stays on the Kobo as it is.
	if b := dev.Books[late]; b.Removed || b.Changed != 0 {
		t.Errorf("the book from after the copy: %+v", b)
	}
	// Added again, the new version arrives, and so does another book. The one
	// from after the copy is the same book as before.
	if got := add(h, book("Changed", 602, map[int]int{1: 2})); got != changed {
		t.Error("the new version is another book now")
	}
	if got := add(h, book("Late", 603, nil)); got != late {
		t.Error("the book from after the copy is another one now")
	}
	more := add(h, book("More", 604, nil))
	sync()
	titles := map[string]int{}
	for _, b := range dev.Books {
		if !b.Removed {
			titles[b.Title]++
		}
	}
	if want := map[string]int{"Changed": 1, "Late": 1, "More": 1, "Store book 001": 1}; !maps.Equal(titles, want) {
		t.Errorf("on the Kobo: %v, want %v", titles, want)
	}
	for _, id := range []string{changed, late, more} {
		if err := dev.Download(id); err != nil {
			t.Errorf("%s: %v", dev.Books[id].Title, err)
		}
	}
	// The deleted book is in the library again, and not on the Kobo. Deleting
	// it again, or sending it again, both work.
	if b, err := h.L.Book(nil, kept); err != nil || b.Status != "active" {
		t.Errorf("the deleted book: %+v, %v", b, err)
	}
	if err := h.L.Trash(kept, true); err != nil {
		t.Error(err)
	}
	sync()
	if err := h.L.Restore(kept); err != nil {
		t.Error(err)
	}
	sync()
	if dev.Books[kept].Removed {
		t.Error("the restored book did not reach the Kobo")
	}
	// The daily work does not harm the copy that is in use.
	h.care(time.Now())
	for _, id := range []string{kept, changed, more} {
		b, err := h.L.Book(nil, id)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.S.Blobs.Verify(b.Rec.Artifact.SHA256); err != nil {
			t.Error(err)
		}
	}
}

// TestSettingsMoveTheWatcher changes the Kobo folder while the hub serves:
// the folder watcher follows it and leaves the old folder alone.
func TestSettingsMoveTheWatcher(t *testing.T) {
	h := testHub(t, "http://127.0.0.1:1")
	h.Cfg.GatewayPort, h.Cfg.UIPort, h.Cfg.Watch = freePort(t), freePort(t), true
	listening := make(chan struct{})
	h.OnListening = func() { close(listening) }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- h.Serve(ctx, http.NotFoundHandler()) }()
	select {
	case <-listening:
	case err := <-served:
		t.Fatalf("serve: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the hub did not start")
	}

	old := h.Config().KoboFolder
	moved := filepath.Join(t.TempDir(), "Books")
	if _, err := h.UpdateSettings(Settings{KoboFolder: moved, NewBookCap: 5}); err != nil {
		t.Fatal(err)
	}
	book := func(title string, seed uint64) []byte {
		return testbooks.EPUB(testbooks.Spec{Title: title, Author: "Ada Writer", Language: "en",
			UniqueID: fmt.Sprintf("urn:uuid:00000000-0000-4000-8000-%012d", seed), Chapters: testbooks.Prose(seed, 3, nil)})
	}
	if err := os.MkdirAll(old, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old, "Old Folder.epub"), book("Old Folder", 301), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(moved, "New Folder.epub"), book("New Folder", 302), 0o644); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(20 * time.Second); ; {
		titles := map[string]bool{}
		books, _ := h.L.Books(nil, "active")
		for _, b := range books {
			if b.Rec != nil {
				titles[b.Rec.Metadata.Title] = true
			}
		}
		if titles["New Folder"] {
			if titles["Old Folder"] {
				t.Error("the old Kobo folder is still watched")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a book put in the new Kobo folder was not added")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if e := h.WatchError(); e != "" {
		t.Errorf("watch error %q", e)
	}

	// A folder that cannot be opened is reported, until another one is chosen.
	drive := filepath.Join(t.TempDir(), "drive")
	if err := os.WriteFile(drive, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.Cfg.KoboFolder = filepath.Join(drive, "Books") // as when its drive is gone
	h.mu.Unlock()
	h.restartWatcher()
	for deadline := time.Now().Add(20 * time.Second); !strings.HasPrefix(h.WatchError(), h.Config().KoboFolder+" cannot be opened: "); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("watch error %q for a folder that cannot be opened", h.WatchError())
		}
	}
	if _, err := h.UpdateSettings(Settings{KoboFolder: moved, NewBookCap: 5}); err != nil {
		t.Fatal(err)
	}
	if e := h.WatchError(); e != "" {
		t.Errorf("watch error %q with a good folder", e)
	}

	cancel()
	if err := <-served; err != nil {
		t.Fatalf("serve: %v", err)
	}
	// Once the hub has stopped, a settings change starts no watcher.
	if _, err := h.UpdateSettings(Settings{KoboFolder: filepath.Join(t.TempDir(), "Books 3"), NewBookCap: 5}); err != nil {
		t.Fatal(err)
	}
	if h.watchStop != nil {
		t.Error("a watcher started after the hub stopped")
	}
}
