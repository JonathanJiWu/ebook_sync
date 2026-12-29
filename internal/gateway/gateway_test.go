package gateway_test

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/gateway"
	"github.com/JonathanJiWu/ebook_sync/internal/kobosim"
	"github.com/JonathanJiWu/ebook_sync/internal/library"
	"github.com/JonathanJiWu/ebook_sync/internal/schematest"
	"github.com/JonathanJiWu/ebook_sync/internal/store"
	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type env struct {
	t       *testing.T
	lib     *library.Library
	gw      *gateway.Gateway
	srv     *httptest.Server
	store   *kobosim.Store
	dev     *kobosim.Device
	devID   string
	token   string
	clock   *clock
	offline atomic.Bool
	busy    atomic.Int64 // requests the gateway is still handling
	seq     uint64
}

// quiesce waits for in-flight requests to finish. A download is recorded
// after its last byte is written, which the client can read first.
func (e *env) quiesce() {
	for i := 0; e.busy.Load() > 0 && i < 2000; i++ {
		time.Sleep(time.Millisecond)
	}
}

func setup(t *testing.T, mod func(*gateway.Config)) *env {
	t.Helper()
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	e := &env{t: t, lib: library.New(s), clock: &clock{t: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}}
	e.lib.Now = e.clock.now
	e.store = kobosim.NewStore(3)
	t.Cleanup(e.store.Close)
	cfg := gateway.Config{Upstream: e.store.URL(), SocialEnabled: true, UpstreamTimeout: 3 * time.Second}
	if mod != nil {
		mod(&cfg)
	}
	if e.gw, err = gateway.New(e.lib, cfg); err != nil {
		t.Fatal(err)
	}
	e.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.busy.Add(1)
		defer e.busy.Add(-1)
		if e.offline.Load() { // the laptop is asleep
			if c, _, err := w.(http.Hijacker).Hijack(); err == nil {
				c.Close()
			}
			return
		}
		e.gw.ServeHTTP(w, r)
	}))
	t.Cleanup(e.srv.Close)
	if e.devID, e.token, err = gateway.NewDevice(s.DB, e.clock.now(), "Libra 2"); err != nil {
		t.Fatal(err)
	}
	e.dev = kobosim.New(e.srv.URL + "/kobo/" + e.token)
	return e
}

// add publishes a book and returns its book_id.
func (e *env) add(title string, seed uint64, edits map[int]int) string {
	e.t.Helper()
	uid := fmt.Sprintf("urn:uuid:00000000-0000-4000-8000-%012d", seed)
	data := testbooks.EPUB(testbooks.Spec{Title: title, Author: "Ada Writer", Language: "en", UniqueID: uid,
		Chapters: testbooks.Prose(seed, 5, edits), Cover: true})
	e.seq++
	res, err := e.lib.Ingest(library.IngestRequest{Data: data, Filename: fmt.Sprintf("%s-%d.epub", title, e.seq)})
	if err != nil || res.Outcome != library.OutcomePublished {
		e.t.Fatalf("ingest %s: %+v %v", title, res, err)
	}
	return res.BookID
}

func (e *env) sync() int {
	e.t.Helper()
	pages, err := e.dev.Sync()
	if err != nil {
		e.t.Fatalf("sync: %v", err)
	}
	return pages
}

func (e *env) ledger() map[string]*library.Ledger {
	e.t.Helper()
	e.quiesce()
	l, err := library.LoadLedger(e.lib.S.DB, e.devID)
	if err != nil {
		e.t.Fatal(err)
	}
	return l
}

// hubVisible lists the hub books in the device's My Books.
func (e *env) hubVisible() map[string]*kobosim.Book {
	out := map[string]*kobosim.Book{}
	for id, b := range e.dev.Visible() {
		if e.lib.IsHubBook(id) {
			out[id] = b
		}
	}
	return out
}

// checkConsistent asserts the ledger matches what the device holds.
func (e *env) checkConsistent() {
	e.t.Helper()
	led := e.ledger()
	vis := e.hubVisible()
	for id := range vis {
		if l := led[id]; l == nil || l.State != "acked" {
			e.t.Errorf("device holds %s but the ledger says %+v", id, l)
		}
	}
	for id, l := range led {
		if l.State == "acked" && vis[id] == nil {
			e.t.Errorf("ledger says %s is on the device, but it is not", id)
		}
	}
	m, err := e.lib.FullManifest(e.devID)
	if err != nil {
		e.t.Fatal(err)
	}
	schematest.Validate(e.t, "library-manifest", m)
}

func (e *env) noHubIDsAtStore(ids ...string) {
	e.t.Helper()
	all := strings.Join(e.store.Requests(), "\n") + strings.Join(e.store.Bodies(), "\n")
	for _, id := range ids {
		if strings.Contains(all, id) {
			e.t.Errorf("the store saw hub book %s", id)
		}
	}
	if strings.Contains(all, e.token) {
		e.t.Error("the store saw the device token")
	}
}

func artifact(t *testing.T, l *library.Library, id string) []byte {
	t.Helper()
	b, err := l.Book(nil, id)
	if err != nil {
		t.Fatal(err)
	}
	data, err := l.S.Blobs.Get(b.Rec.Artifact.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func zipContains(t *testing.T, data []byte, needle string) bool {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		if bytes.Contains(b, []byte(needle)) {
			return true
		}
	}
	return false
}

func TestFirstSync(t *testing.T) {
	e := setup(t, nil)
	ids := []string{e.add("Alpha", 1, nil), e.add("Beta", 2, nil), e.add("Gamma", 3, nil)}
	e.sync()

	if e.dev.Resources["store_only_key"] != "kept" {
		t.Error("a store Resources key was dropped")
	}
	if tmpl, _ := e.dev.Resources["image_url_quality_template"].(string); !strings.HasPrefix(tmpl, e.dev.Base+"/img/") {
		t.Errorf("cover template %q does not point at the hub", tmpl)
	}
	if got := len(e.dev.Visible()); got != 6 {
		t.Fatalf("My Books has %d books, want 3 hub + 3 store", got)
	}
	for _, id := range ids {
		b := e.dev.Books[id]
		if b == nil || b.Format != "KEPUB" || b.Announced != 1 {
			t.Fatalf("book %s: %+v", id, b)
		}
		var env struct {
			BookEntitlement map[string]any
			BookMetadata    map[string]any
		}
		if err := json.Unmarshal(b.Envelope, &env); err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{"Id", "RevisionId", "CrossRevisionId"} {
			if env.BookEntitlement[k] != id {
				t.Errorf("%s = %v", k, env.BookEntitlement[k])
			}
		}
		if env.BookMetadata["WorkId"] != id || env.BookMetadata["IsSocialEnabled"] != true || env.BookMetadata["Language"] != "en" {
			t.Errorf("metadata %v", env.BookMetadata)
		}
		if err := e.dev.Download(id); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(b.File, artifact(t, e.lib, id)) {
			t.Fatal("downloaded bytes differ from the artifact")
		}
	}
	for id, l := range e.ledger() {
		if l.State != "acked" || l.DeliveredContentRev != 1 || l.DownloadState != "complete" {
			t.Errorf("ledger %s: %+v", id, l)
		}
	}

	// Covers: hub covers come from the hub, store covers from the store CDN.
	b := e.dev.Books[ids[0]]
	resp, body, err := e.dev.Do(http.MethodGet, e.dev.CoverURL(b.CoverImageID, 300, 400), nil, nil)
	if err != nil || resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/jpeg" {
		t.Fatalf("hub cover: %v %v", resp, err)
	}
	if cfg, err := jpeg.DecodeConfig(bytes.NewReader(body)); err != nil || cfg.Width > 300 || cfg.Height > 400 {
		t.Fatalf("cover size %+v %v", cfg, err)
	}
	storeID := kobosim.StoreBookID(1)
	resp, _, err = e.dev.Do(http.MethodGet, e.dev.CoverURL(storeID, 300, 400), nil, nil)
	if err != nil || resp.StatusCode != http.StatusFound || !strings.HasPrefix(resp.Header.Get("Location"), "https://cdn.kobo.com/book-images/"+storeID+"/300/400/") {
		t.Fatalf("store cover: %v %v", resp, err)
	}

	// Metadata and state endpoints for hub books are answered by the hub.
	resp, body, _ = e.dev.Do(http.MethodGet, "/v1/library/"+ids[0]+"/metadata", nil, nil)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`"Title":"Alpha"`)) {
		t.Fatalf("metadata: %s %s", resp.Status, body)
	}
	resp, body, _ = e.dev.Do(http.MethodGet, "/v1/library/"+ids[0]+"/state", nil, nil)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`"ReadyToRead"`)) {
		t.Fatalf("state: %s %s", resp.Status, body)
	}
	e.checkConsistent()
	e.noHubIDsAtStore(ids...)

	// Nothing new: one page, nothing re-announced.
	if pages := e.sync(); pages != 1 {
		t.Errorf("idle sync took %d pages", pages)
	}
	for _, id := range ids {
		if e.dev.Books[id].Announced != 1 || e.dev.Books[id].Changed != 0 {
			t.Errorf("%s re-sent: %+v", id, e.dev.Books[id])
		}
	}
}

func TestNewBookCap(t *testing.T) {
	e := setup(t, nil)
	var ids []string
	for i := range 12 {
		ids = append(ids, e.add(fmt.Sprintf("Book %02d", i), uint64(100+i), nil))
	}
	taps := 0
	for len(e.hubVisible()) < 12 && taps < 10 {
		e.sync()
		taps++
		if n := len(e.hubVisible()); n > 5*taps {
			t.Fatalf("tap %d delivered %d books; the cap is 5 per session", taps, n)
		}
	}
	if taps > 4 { // ceil(12 / 5) + 1 (AT-08)
		t.Errorf("%d Sync taps for 12 books", taps)
	}
	for _, id := range ids {
		if e.dev.Books[id].Announced != 1 {
			t.Errorf("%s announced %d times", id, e.dev.Books[id].Announced)
		}
	}
	e.checkConsistent()
}

// TestOrderOfChanges: when not everything fits on one page, removals come
// first, then new texts, new details and new books, and of each the oldest
// change (plan section 5.6).
func TestOrderOfChanges(t *testing.T) {
	e := setup(t, func(c *gateway.Config) { c.MaxEnvelopes = 1; c.NewBookCap = 50; c.MaxHubPages = 1 })
	var ids []string
	add := func(name string, n int) {
		for i := range n {
			ids = append(ids, e.add(fmt.Sprintf("%s %d", name, i), uint64(400+len(ids)), nil))
		}
	}
	add("Old", 6)
	for len(e.hubVisible()) < 6 {
		e.sync()
	}
	// The other way round, and not in the order in which the books were added.
	add("New", 6)
	for _, i := range []int{5, 4} {
		title := fmt.Sprintf("Old %d, corrected", i)
		if _, err := e.lib.EditMetadata(ids[i], library.MetadataPatch{Title: &title}); err != nil {
			t.Fatal(err)
		}
		if err := e.lib.Decide(ids[i], library.DecisionPushMetadata); err != nil {
			t.Fatal(err)
		}
	}
	for _, i := range []int{3, 2} {
		e.add(fmt.Sprintf("Old %d", i), uint64(400+i), map[int]int{1: 0})
	}
	for _, i := range []int{1, 0} {
		if err := e.lib.Trash(ids[i], true); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"removed 1", "removed 0", "text 3", "text 2", "details 5", "details 4", "new 6", "new 7", "new 8", "new 9", "new 10", "new 11"}
	var got []string
	for range want {
		before := map[string]kobosim.Book{}
		for _, id := range ids {
			if b := e.dev.Books[id]; b != nil {
				before[id] = *b
			}
		}
		e.sync() // brings one change
		for i, id := range ids {
			b, was := e.dev.Books[id], before[id]
			switch {
			case b == nil:
			case b.Removed && !was.Removed:
				got = append(got, fmt.Sprint("removed ", i))
			case b.Announced > was.Announced:
				got = append(got, fmt.Sprint("new ", i))
			case b.URL != was.URL:
				got = append(got, fmt.Sprint("text ", i))
			case b.Changed > was.Changed:
				got = append(got, fmt.Sprint("details ", i))
			}
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("the Kobo got\n%q, want\n%q", got, want)
	}
	e.checkConsistent()
}

// A safety stop: one Sync sends at most MaxHubPages hub pages, so the hub
// can never keep a Kobo syncing; the next Sync carries on where it stopped.
func TestSyncStopsAfterMaxHubPages(t *testing.T) {
	e := setup(t, func(c *gateway.Config) { c.MaxEnvelopes = 1; c.NewBookCap = 50; c.MaxHubPages = 3 })
	for i := range 7 {
		e.add(fmt.Sprintf("Book %02d", i), uint64(300+i), nil)
	}
	// One book per page: each Sync stops after 3 hub pages, so 3 books.
	for _, want := range []int{3, 6, 7} {
		e.sync()
		if n := len(e.hubVisible()); n != want {
			t.Fatalf("%d books after this Sync, want %d", n, want)
		}
	}
	paused := 0
	evs, _ := e.lib.Events("", 500)
	for _, ev := range evs {
		if ev.Kind == "sync_paused" {
			paused++
		}
	}
	if paused != 2 {
		t.Errorf("%d sync_paused events, want 2 (one per Sync that hit the stop)", paused)
	}
	e.checkConsistent()
}

// The app changes the cap while the hub serves; the next session uses it.
func TestNewBookCapChangesWhileServing(t *testing.T) {
	e := setup(t, nil)
	if got := e.gw.NewBookCap(); got != gateway.DefaultNewBookCap {
		t.Fatalf("cap %d, want the default %d", got, gateway.DefaultNewBookCap)
	}
	for i := range 6 {
		e.add(fmt.Sprintf("Book %02d", i), uint64(200+i), nil)
	}
	e.gw.SetNewBookCap(2)
	e.sync()
	if n := len(e.hubVisible()); n != 2 {
		t.Fatalf("%d books after a session with a cap of 2", n)
	}
	e.gw.SetNewBookCap(0) // not a usable cap: back to the default
	if got := e.gw.NewBookCap(); got != gateway.DefaultNewBookCap {
		t.Fatalf("SetNewBookCap(0) left %d", got)
	}
	e.sync()
	if n := len(e.hubVisible()); n != 6 {
		t.Fatalf("%d books after a session with a cap of %d", n, gateway.DefaultNewBookCap)
	}
	e.checkConsistent()
}

func TestUpdateUnopenedBook(t *testing.T) {
	e := setup(t, nil)
	id := e.add("Serial", 7, nil)
	e.sync()
	if err := e.dev.Download(id); err != nil {
		t.Fatal(err)
	}
	oldURL := e.dev.Books[id].URL
	e.clock.advance(time.Hour)
	if got := e.add("Serial", 7, map[int]int{1: 0}); got != id {
		t.Fatalf("the update became a new book %s", got)
	}
	e.sync()
	b := e.dev.Books[id]
	if b.Changed != 1 || b.Announced != 1 || b.URL == oldURL || b.File != nil {
		t.Fatalf("after the update: changed %d announced %d url %s file %v", b.Changed, b.Announced, b.URL, b.File != nil)
	}
	if err := e.dev.Download(id); err != nil {
		t.Fatal(err)
	}
	if !zipContains(t, b.File, "Sentinel sentence for chapter 1") {
		t.Fatal("the new revision's text is not on the device")
	}
	if l := e.ledger()[id]; l.DeliveredContentRev != 2 || l.DownloadedContentRev != 2 {
		t.Fatalf("ledger %+v", l)
	}
	// New details leave the file on the Kobo as it is.
	title := "Serial, corrected"
	if _, err := e.lib.EditMetadata(id, library.MetadataPatch{Title: &title}); err != nil {
		t.Fatal(err)
	}
	if err := e.lib.Decide(id, library.DecisionPushMetadata); err != nil {
		t.Fatal(err)
	}
	e.sync()
	if l := e.ledger()[id]; b.Changed != 2 || l.DownloadState != "complete" || l.DownloadedContentRev != 2 {
		t.Errorf("after new details: changed %d, ledger %+v", b.Changed, l)
	}
	// The old URL still serves the old bytes: URLs are immutable.
	resp, _, _ := e.dev.Do(http.MethodGet, oldURL, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("old URL: %s", resp.Status)
	}
	e.checkConsistent()
}

func TestHoldWhileReading(t *testing.T) {
	e := setup(t, nil)
	id := e.add("Long Read", 11, nil)
	e.sync()
	if err := e.dev.Download(id); err != nil {
		t.Fatal(err)
	}
	if err := e.dev.PutState(id, "Reading", "OEBPS/text/ch3.xhtml", 43); err != nil {
		t.Fatal(err)
	}
	url1 := e.dev.Books[id].URL

	// CR2: chapter 5 changes; the reader is in chapter 3: delivered.
	e.add("Long Read", 11, map[int]int{5: 3})
	e.sync()
	url2 := e.dev.Books[id].URL
	if url2 == url1 {
		t.Fatal("a safe update was not delivered")
	}
	if err := e.dev.Download(id); err != nil {
		t.Fatal(err)
	}

	// CR3: chapter 3 changes: held across three syncs.
	e.add("Long Read", 11, map[int]int{5: 3, 3: 2})
	for range 3 {
		e.sync()
	}
	if b := e.dev.Books[id]; b.URL != url2 || b.File == nil {
		t.Fatal("an update to the chapter being read was delivered")
	}
	// "Update now".
	if err := e.lib.Decide(id, library.DecisionUpdateNow); err != nil {
		t.Fatal(err)
	}
	e.sync()
	if b := e.dev.Books[id]; b.URL == url2 {
		t.Fatal("Update now did not deliver")
	}
	e.checkConsistent()
}

func TestLostResponses(t *testing.T) {
	e := setup(t, func(c *gateway.Config) { c.MaxEnvelopes = 3; c.NewBookCap = 20 })
	var ids []string
	for i := range 8 {
		ids = append(ids, e.add(fmt.Sprintf("Lost %d", i), uint64(200+i), nil))
	}
	faults := []func(){
		func() { e.dev.DropAfter = 1 },
		func() { e.dev.DropBefore = 1 },
		func() { e.dev.DropAfter = 1 },
		func() {},
		func() { e.dev.DropAfter = 1 },
	}
	clean := false
	for i := 0; i < 20 && !clean; i++ {
		if i < len(faults) {
			faults[i]()
		}
		_, err := e.dev.Sync()
		if err != nil && !errors.Is(err, kobosim.ErrLost) {
			t.Fatal(err)
		}
		clean = err == nil && len(e.hubVisible()) == len(ids)
	}
	if !clean {
		t.Fatal("never converged")
	}
	for _, id := range ids {
		if e.dev.Books[id] == nil || e.dev.Books[id].Removed {
			t.Errorf("%s missing", id)
		}
	}
	e.checkConsistent()
}

// TestLostUpdate: the answer with an update gets lost. That the Kobo goes on
// with the version it has is no proof of the new one, which still has to come.
func TestLostUpdate(t *testing.T) {
	for what, goOn := range map[string]func(*env, string) error{
		"it tells the place in it": func(e *env, id string) error { return e.dev.PutState(id, "Finished", "OEBPS/text/ch5.xhtml", 100) },
		"it downloads it again":    func(e *env, id string) error { return e.dev.Download(id) },
	} {
		t.Run(what, func(t *testing.T) {
			e := setup(t, nil)
			text, title := e.add("Serial", 7, nil), e.add("Working Title", 8, nil)
			e.sync()
			for _, id := range []string{text, title} {
				if err := e.dev.Download(id); err != nil {
					t.Fatal(err)
				}
			}
			e.sync()
			e.add("Serial", 7, map[int]int{1: 0})
			final := "Final Title"
			if _, err := e.lib.EditMetadata(title, library.MetadataPatch{Title: &final}); err != nil {
				t.Fatal(err)
			}
			if err := e.lib.Decide(title, library.DecisionPushMetadata); err != nil {
				t.Fatal(err)
			}
			e.dev.DropAfter = 1
			if _, err := e.dev.Sync(); !errors.Is(err, kobosim.ErrLost) {
				t.Fatal(err)
			}
			for _, id := range []string{text, title} {
				if err := goOn(e, id); err != nil {
					t.Fatal(err)
				}
			}
			e.quiesce()
			e.sync()
			if b := e.dev.Books[text]; b.Changed != 1 {
				t.Errorf("the new version came %d times, want once", b.Changed)
			}
			if b := e.dev.Books[title]; b.Title != final {
				t.Errorf("the book is still called %q", b.Title)
			}
		})
	}
}

// TestLostConfirmation: a new book arrives, but the Kobo does not keep the token
// that would confirm it. The answer with the next version gets lost. That the Kobo
// downloads the first version, and tells the place in it, is no proof of the next.
func TestLostConfirmation(t *testing.T) {
	e := setup(t, nil)
	e.add("Other Book", 8, nil)
	e.sync()
	id, token := e.add("Serial", 7, nil), e.dev.Token
	if _, err := e.dev.SyncPage(); err != nil {
		t.Fatal(err)
	}
	e.dev.Token = token
	e.add("Serial", 7, map[int]int{1: 0})
	e.dev.DropAfter = 1
	if _, err := e.dev.Sync(); !errors.Is(err, kobosim.ErrLost) {
		t.Fatal(err)
	}
	if err := errors.Join(e.dev.Download(id), e.dev.PutState(id, "Finished", "OEBPS/text/ch5.xhtml", 100)); err != nil {
		t.Fatal(err)
	}
	if l := e.ledger()[id]; l == nil || l.DeliveredContentRev != 1 || l.DownloadedContentRev != 1 {
		t.Errorf("ledger %+v, want version 1", l)
	}
	e.quiesce()
	e.sync()
	if b := e.dev.Books[id]; b.Changed != 1 || b.File != nil {
		t.Errorf("version 2 came %d times, want once", b.Changed)
	}
	e.checkConsistent()
}

// TestNewestFromTheDetails: a Kobo that takes the address of a file from the
// book's details gets the newest version, though it was told of an older one. It
// is not sent that version again, which would cost it the file.
func TestNewestFromTheDetails(t *testing.T) {
	e := setup(t, nil)
	id := e.add("Serial", 7, nil)
	if _, err := e.dev.SyncPage(); err != nil {
		t.Fatal(err)
	}
	e.add("Serial", 7, map[int]int{1: 0})
	if err := e.dev.Refresh(id); err != nil {
		t.Fatal(err)
	}
	// Until the whole file is there, the Kobo may fall back to the older one.
	if _, _, err := e.dev.Do(http.MethodGet, e.dev.Books[id].URL, nil, map[string]string{"Range": "bytes=0-99"}); err != nil {
		t.Fatal(err)
	}
	if l := e.ledger()[id]; l.DeliveredContentRev != 1 || l.DownloadState != "partial" {
		t.Errorf("after the first 100 bytes: %+v", l)
	}
	if err := e.dev.Download(id); err != nil {
		t.Fatal(err)
	}
	e.quiesce()
	for range 2 {
		e.sync()
	}
	if b := e.dev.Books[id]; b.File == nil || b.Changed != 0 {
		t.Errorf("version 2 was sent %d times more, and the file is on the Kobo: %v", b.Changed, b.File != nil)
	}
	if l := e.ledger()[id]; l.DeliveredRev != 2 || l.DeliveredContentRev != 2 {
		t.Errorf("ledger %+v", l)
	}
	e.checkConsistent()
}

// TestSlowDisk: a change that has to outlast a power cut waits for the disk,
// and on a slow one it keeps every other program waiting, too. A Sync with
// nothing new makes no such change. Turning a page makes one: of the place in
// the book, and that it was opened.
func TestSlowDisk(t *testing.T) {
	e := setup(t, nil)
	id := e.add("Harbor", 1, nil)
	e.sync()
	if err := e.dev.Download(id); err != nil {
		t.Fatal(err)
	}
	e.sync()
	e.quiesce()
	e.lib.S.DB.SetMaxOpenConns(1) // whose changes can be counted
	changes := func(do func()) int {
		t.Helper()
		var before, after int
		for i, n := range []*int{&before, &after} {
			if i == 1 {
				do()
				e.quiesce()
			}
			if err := e.lib.S.DB.QueryRow(`SELECT total_changes()`).Scan(n); err != nil {
				t.Fatal(err)
			}
		}
		return after - before
	}
	if n := changes(func() { e.clock.advance(time.Minute); e.sync() }); n != 0 {
		t.Errorf("a Sync with nothing new changed %d rows that wait for the disk", n)
	}
	if n := changes(func() {
		if err := e.dev.PutState(id, "Reading", "OEBPS/text/ch2.xhtml", 40); err != nil {
			t.Error(err)
		}
	}); n != 2 {
		t.Errorf("turning a page changed %d rows that wait for the disk, want 2", n)
	}
}

func TestDeleteAndRestore(t *testing.T) {
	e := setup(t, nil)
	keep, gone := e.add("Keep", 21, nil), e.add("Gone", 22, nil)
	e.sync()
	if err := e.dev.Download(gone); err != nil {
		t.Fatal(err)
	}
	if err := e.dev.PutState(gone, "Reading", "OEBPS/text/ch1.xhtml", 10); err != nil {
		t.Fatal(err)
	}
	if err := e.lib.Trash(gone, true); err != nil {
		t.Fatal(err)
	}
	e.sync()
	if b := e.dev.Books[gone]; !b.Removed {
		t.Fatal("trashed book still on the device")
	}
	if e.dev.Books[keep].Removed {
		t.Fatal("the wrong book was removed")
	}
	if l := e.ledger()[gone]; l.State != "removed" {
		t.Fatalf("ledger %+v", l)
	}
	if err := e.lib.Restore(gone); err != nil {
		t.Fatal(err)
	}
	e.sync()
	if b := e.dev.Books[gone]; b.Removed || b.Announced != 2 {
		t.Fatalf("restored book: %+v", b)
	}
	// Its file went with it: the Kobo has to download the book once more.
	if l := e.ledger()[gone]; l.DownloadState != "none" || l.DownloadedContentRev != 0 || l.DownloadedAt != "" || l.OpenedAt != "" {
		t.Errorf("restored book: ledger %+v", l)
	}
	e.checkConsistent()
}

// TestSendAgainAfterABrokenSync: a book arrives, but the Kobo cannot say so any
// more, or does not know that it has to. Then the user removes the book there,
// and wants it again.
func TestSendAgainAfterABrokenSync(t *testing.T) {
	for _, forgotten := range []bool{false, true} {
		e := setup(t, nil)
		e.add("Older Book", 8, nil)
		e.sync()
		token, id, other := e.dev.Token, e.add("Harbor", 1, nil), e.add("Lighthouse", 2, nil)
		if _, err := e.dev.SyncPage(); err != nil || len(e.hubVisible()) != 3 {
			t.Fatal("the books did not arrive", err)
		}
		if forgotten {
			e.dev.Token, e.dev.DropAfter = token, 1
			if _, err := e.dev.Sync(); !errors.Is(err, kobosim.ErrLost) {
				t.Fatal(err)
			}
		}
		e.clock.advance(time.Minute)
		// The place in the book is from before it was removed.
		if err := errors.Join(e.dev.Delete(id), e.lib.SendAgain(id, e.devID), e.dev.PutState(id, "Finished", "OEBPS/text/ch5.xhtml", 100)); err != nil {
			t.Fatal(err)
		}
		e.sync()
		if b := e.dev.Books[id]; b.Removed || b.Announced != 2 {
			t.Errorf("forgotten %v: the book is on the Kobo: %v; it came %d times, want twice", forgotten, !b.Removed, b.Announced)
		}
		if n := e.dev.Books[other].Announced; n != 1 && !forgotten {
			t.Errorf("the other book came %d times, want once", n)
		}
		e.checkConsistent()
	}
}

// TestDeletedLongAgo: a Kobo that was away while a deleted book's files and
// details went is still told to remove it, in the form it knows.
func TestDeletedLongAgo(t *testing.T) {
	e := setup(t, nil)
	keep, gone := e.add("Keep", 23, nil), e.add("Gone", 24, nil)
	e.sync()
	if err := e.lib.Trash(gone, true); err != nil {
		t.Fatal(err)
	}
	for range 2 { // two days in a row
		e.clock.advance(50 * 24 * time.Hour)
		if err := e.lib.CleanUp(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.lib.Book(nil, gone); !errors.Is(err, library.ErrNotFound) {
		t.Fatalf("the book's details are still there: %v", err)
	}
	usual := e.dev.Books[keep].Envelope
	e.sync()
	b := e.dev.Books[gone]
	if !b.Removed {
		t.Fatal("the deleted book is still on the device")
	}
	if e.dev.Books[keep].Removed {
		t.Fatal("the wrong book was removed")
	}
	// Every field of a normal book is there, with the same kind of value.
	var want, got map[string]map[string]any
	if err := errors.Join(json.Unmarshal(usual, &want), json.Unmarshal(b.Envelope, &got)); err != nil {
		t.Fatal(err)
	}
	for part, fields := range want {
		for name, w := range fields {
			g, ok := got[part][name]
			if name == "CoverImageId" { // left out by a book without a cover, too
				continue
			}
			if !ok || fmt.Sprintf("%T", g) != fmt.Sprintf("%T", w) {
				t.Errorf("%s.%s is %#v; a normal book has %#v", part, name, g, w)
			}
			if w == keep && g != gone {
				t.Errorf("%s.%s is %#v, not the book's ID", part, name, g)
			}
		}
	}
	if title, _ := got["BookMetadata"]["Title"].(string); title == "" || strings.Contains(string(b.Envelope), "Gone") {
		t.Errorf("title %q in %s", title, b.Envelope)
	}
	if l := e.ledger()[gone]; l.State != "removed" {
		t.Errorf("ledger %+v", l)
	}
	e.checkConsistent()
	// The Kobo confirmed it: it is not told again, and nothing of the book
	// is left with the next clean-up but its ID.
	if err := e.lib.CleanUp(); err != nil {
		t.Fatal(err)
	}
	if l := e.ledger()[gone]; l != nil {
		t.Errorf("the ledger still has it: %+v", l)
	}
	changed := b.Changed
	e.sync()
	if b := e.dev.Books[gone]; b.Changed != changed {
		t.Error("the Kobo was told again")
	}
}

func TestRemoveOnKobo(t *testing.T) {
	e := setup(t, nil)
	id := e.add("Unwanted", 31, nil)
	e.sync()
	if err := e.dev.Delete(id); err != nil {
		t.Fatal(err)
	}
	if l := e.ledger()[id]; l.State != "removed_on_kobo" {
		t.Fatalf("ledger %+v", l)
	}
	for range 3 {
		e.sync()
	}
	if b := e.dev.Books[id]; !b.Removed || b.Announced != 1 {
		t.Fatalf("resent after removal on the Kobo: %+v", b)
	}
	if err := e.lib.SendAgain(id, e.devID); err != nil {
		t.Fatal(err)
	}
	e.sync()
	if b := e.dev.Books[id]; b.Removed {
		t.Fatal("Send again did not deliver")
	}
	e.checkConsistent()
}

// DELETE answers 200 for hub books and for IDs that neither the hub nor the
// store knows (plan sections 5.5 and 5.9, P9); store books are proxied.
func TestDeleteAnswers200(t *testing.T) {
	e := setup(t, nil)
	id := e.add("Unwanted", 32, nil)
	e.sync()
	for _, c := range []struct{ name, id string }{
		{"hub book", id},
		{"store book", kobosim.StoreBookID(1)},
		{"unknown book", "0badc0de-0000-4000-8000-000000000000"},
	} {
		resp, body, err := e.dev.Do(http.MethodDelete, "/v1/library/"+c.id, nil, nil)
		if err != nil || resp.StatusCode != http.StatusOK || len(body) != 0 {
			t.Errorf("%s: %v %q %v", c.name, resp, body, err)
		}
	}
	reqs := strings.Join(e.store.Requests(), "\n")
	if strings.Contains(reqs, id) {
		t.Error("the store saw a hub book's DELETE")
	}
	if !strings.Contains(reqs, "DELETE /v1/library/"+kobosim.StoreBookID(1)) {
		t.Error("a store book's DELETE did not reach the store")
	}
}

func TestStoreOutageAndAuthExpiry(t *testing.T) {
	e := setup(t, nil)
	e.sync() // the store is reached once, and the hub keeps its Resources
	if n := len(e.dev.Visible()); n != 3 {
		t.Fatalf("%d books", n)
	}
	id := e.add("Offline Store", 41, nil)
	e.store.SetDown(true)
	e.store.AddBook(kobosim.StoreBookID(7))
	e.sync()
	if e.dev.Books[id] == nil {
		t.Fatal("hub book not delivered while the store is down")
	}
	if n := len(e.dev.Visible()); n != 4 {
		t.Fatalf("%d books", n)
	}
	if e.dev.Resources["store_only_key"] != "kept" {
		t.Fatalf("Resources while the store is down: %v", e.dev.Resources)
	}
	e.store.SetDown(false)
	e.sync()
	if e.dev.Books[kobosim.StoreBookID(7)] == nil {
		t.Fatal("the store book bought during the outage did not arrive after it")
	}

	// Expired store credentials: the 401 reaches the device, which refreshes
	// through the hub and syncs again with nothing lost.
	e.store.AddBook(kobosim.StoreBookID(9))
	e.store.ExpireAuth()
	if _, err := e.dev.Sync(); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("expected a 401, got %v", err)
	}
	if resp, _, err := e.dev.Do(http.MethodPost, "/v1/auth/refresh", []byte(`{"RefreshToken":"r"}`), nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("refresh: %v %v", resp, err)
	}
	e.sync()
	if e.dev.Books[kobosim.StoreBookID(9)] == nil {
		t.Fatal("store book bought during the outage is missing")
	}
	e.checkConsistent()
}

// Until the store has been reached once, the hub has no Resources to give:
// it answers initialization with 503, as if the Kobo were offline, and never
// a partial list, because the Kobo saves some keys of the list in its
// settings and loses one left out (P10). Once reached, the Resources are
// kept, across restarts too.
func TestFirstSyncNeedsTheStore(t *testing.T) {
	e := setup(t, nil)
	id := e.add("Waiting", 42, nil)
	e.store.SetDown(true)
	if _, err := e.dev.Sync(); err == nil || !strings.Contains(err.Error(), "initialization: 503") {
		t.Fatalf("the first Sync with the store down: %v, want a 503 for initialization", err)
	}
	if len(e.dev.Books) != 0 || e.dev.Resources != nil {
		t.Fatalf("the Kobo got %d books and Resources %v", len(e.dev.Books), e.dev.Resources)
	}
	evs, err := e.lib.Events("", 5)
	if err != nil || len(evs) == 0 || evs[0].Kind != "store_unreachable" || evs[0].DeviceID != e.devID {
		t.Fatalf("events %+v %v", evs, err)
	}

	e.store.SetDown(false)
	e.sync()
	if e.dev.Books[id] == nil || len(e.dev.Visible()) != 4 {
		t.Fatalf("after the store was reached: %d books", len(e.dev.Visible()))
	}

	// A restarted hub has the Resources while the store is down.
	e.store.SetDown(true)
	gw, err := gateway.New(e.lib, gateway.Config{Upstream: e.store.URL(), UpstreamTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	gw.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/kobo/"+e.token+"/v1/initialization", nil))
	var init struct{ Resources map[string]any }
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &init) != nil || init.Resources["store_only_key"] != "kept" {
		t.Fatalf("a restarted hub with the store down: %d %s", rec.Code, rec.Body)
	}
}

// A Kobo whose sign-in at the store has run out must be told so, in the store's
// own words: it then renews the sign-in and asks again. That goes for its first
// Sync through the hub too, when there is no copy of the Resources yet.
func TestOldSignIn(t *testing.T) {
	e := setup(t, nil)
	id := e.add("Waiting", 42, nil)
	refused := func(path string) {
		t.Helper()
		resp, body, err := e.dev.Do(http.MethodGet, path, nil, map[string]string{"X-Kobo-SyncToken": e.dev.Token})
		if err != nil || resp.StatusCode != http.StatusUnauthorized || string(body) != kobosim.SignInAgain || resp.Header.Get("Www-Authenticate") != "Bearer" {
			t.Fatalf("%s with an old sign-in: %v %s %v", path, resp, body, err)
		}
	}
	refresh := func() {
		t.Helper()
		if resp, _, err := e.dev.Do(http.MethodPost, "/v1/auth/refresh", []byte(`{"RefreshToken":"r"}`), nil); err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("refresh: %v %v", resp, err)
		}
	}
	e.store.ExpireAuth()
	refused("/v1/initialization")
	if evs, err := e.lib.Events("", 5); err != nil || slices.ContainsFunc(evs, func(ev library.EventRow) bool { return ev.Kind == "store_unreachable" }) {
		t.Errorf("the store answered, but the app says that it could not be reached: %+v %v", evs, err)
	}
	refresh()
	e.sync()
	if e.dev.Books[id] == nil {
		t.Fatal("the book did not arrive")
	}

	// Later, the copy of the Resources is good enough, and the Sync says it.
	e.store.ExpireAuth()
	if err := e.dev.Init(); err != nil {
		t.Fatal(err)
	}
	refused("/v1/library/sync")
	refresh()
	e.sync()
	e.checkConsistent()
}

// Every reply the hub writes says its length: Go sends a reply over 2 KiB
// chunked otherwise, and chunked replies have been seen to break a Kobo's
// sync. The simulated Kobo refuses replies without a length, so every test
// checks this; here the replies are large.
func TestRepliesSayTheirLength(t *testing.T) {
	e := setup(t, nil)
	var ids []string
	for i := range 6 {
		ids = append(ids, e.add(fmt.Sprintf("A Rather Long Title for Book Number %d", i), uint64(60+i), nil))
	}
	if err := e.dev.Init(); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		path string
		min  int
	}{
		{"/v1/library/sync", 2049},
		{"/v1/library/" + ids[0] + "/metadata", 1},
		{"/v1/library/" + ids[0] + "/state", 1},
	} {
		resp, body, err := e.dev.Do(http.MethodGet, c.path, nil, nil)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: %v %v", c.path, resp, err)
		}
		if resp.ContentLength != int64(len(body)) || len(resp.TransferEncoding) != 0 {
			t.Errorf("%s: Content-Length %d for %d bytes, Transfer-Encoding %v", c.path, resp.ContentLength, len(body), resp.TransferEncoding)
		}
		if len(body) < c.min {
			t.Errorf("%s: %d bytes; the test needs at least %d", c.path, len(body), c.min)
		}
	}
}

func TestHubOffline(t *testing.T) {
	e := setup(t, nil)
	e.add("Before", 51, nil)
	e.sync()
	e.offline.Store(true)
	later := e.add("While Asleep", 52, nil)
	if _, err := e.dev.Sync(); err == nil {
		t.Fatal("sync succeeded while the laptop was asleep")
	}
	if n := len(e.dev.Visible()); n != 4 {
		t.Fatalf("device changed while the hub was offline: %d books", n)
	}
	e.offline.Store(false)
	e.sync()
	if b := e.dev.Books[later]; b == nil || b.Announced != 1 {
		t.Fatalf("pending book after wake: %+v", b)
	}
	e.checkConsistent()
}

func TestDeviceReset(t *testing.T) {
	e := setup(t, nil)
	ids := []string{e.add("One", 61, nil), e.add("Two", 62, nil), e.add("Three", 63, nil)}
	e.sync()
	e.dev.Reset()
	e.sync()
	for _, id := range ids {
		if b := e.dev.Books[id]; b == nil || b.Removed || b.Announced != 1 {
			t.Fatalf("after reset %s: %+v", id, b)
		}
	}
	events, _ := e.lib.Events("", 50)
	found := false
	for _, ev := range events {
		found = found || ev.Kind == "device_reset"
	}
	if !found {
		t.Error("no device_reset event")
	}
	e.checkConsistent()
}

func TestForgedToken(t *testing.T) {
	e := setup(t, nil)
	id := e.add("Forged", 71, nil)
	e.sync()
	e.dev.Token = "ebs1.eyJ2IjoxfQ.AAAA"
	e.sync()
	if b := e.dev.Books[id]; b.Removed || b.Announced != 2 {
		t.Fatalf("after a forged token: %+v", b)
	}
	e.checkConsistent()
}

// failingWriter is a connection that drops after limit body bytes.
type failingWriter struct {
	h      http.Header
	status int
	n      int
	limit  int
}

func (f *failingWriter) Header() http.Header { return f.h }
func (f *failingWriter) WriteHeader(s int)   { f.status = s }
func (f *failingWriter) Write(b []byte) (int, error) {
	if f.n+len(b) > f.limit {
		k := f.limit - f.n
		f.n = f.limit
		return k, errors.New("connection reset")
	}
	f.n += len(b)
	return len(b), nil
}

func TestInterruptedDownload(t *testing.T) {
	e := setup(t, nil)
	id := e.add("Big Book", 81, nil)
	e.sync()
	b := e.dev.Books[id]
	req := httptest.NewRequest(http.MethodGet, b.URL, nil)
	req.Header.Set("User-Agent", kobosim.UserAgent)
	fw := &failingWriter{h: http.Header{}, limit: 1000}
	e.gw.ServeHTTP(fw, req)
	if l := e.ledger()[id]; l.DownloadState != "interrupted" {
		t.Fatalf("after a dropped connection: %+v", l)
	}
	if b.File != nil {
		t.Fatal("a partial file was kept")
	}
	full := artifact(t, e.lib, id)
	if err := e.dev.DownloadResume(id, full[:1000]); err != nil {
		t.Fatal(err)
	}
	if l := e.ledger()[id]; l.DownloadState != "complete" || l.DownloadedContentRev != 1 {
		t.Fatalf("after resuming: %+v", l)
	}
	// If-Range with a stale validator returns the whole file.
	resp, body, _ := e.dev.Do(http.MethodGet, b.URL, nil, map[string]string{"Range": "bytes=10-", "If-Range": `"sha256:stale"`})
	if resp.StatusCode != http.StatusOK || len(body) != len(full) {
		t.Fatalf("If-Range with a stale ETag: %s, %d bytes", resp.Status, len(body))
	}
	if resp.Header.Get("Cache-Control") != "private, max-age=31536000, immutable" || resp.Header.Get("Content-Type") != "application/epub+zip" {
		t.Errorf("headers %v", resp.Header)
	}
}

// olderBuild makes a book's file look as if an older ebook_sync had made it:
// made again today, it has other bytes.
func (e *env) olderBuild(id string) {
	e.t.Helper()
	b, err := e.lib.Book(nil, id)
	if err != nil {
		e.t.Fatal(err)
	}
	data := append(artifact(e.t, e.lib, id), 0)
	if b.Rec.Artifact.SHA256, err = e.lib.S.Blobs.Put(data); err != nil {
		e.t.Fatal(err)
	}
	b.Rec.Artifact.Size = int64(len(data))
	js, _ := json.Marshal(b.Rec)
	if _, err := e.lib.S.DB.Exec(`UPDATE revisions SET artifact_sha256 = ?, artifact_size = ?, record_json = ? WHERE book_id = ? AND rev = ?`,
		b.Rec.Artifact.SHA256, len(data), string(js), id, b.CurrentRev); err != nil {
		e.t.Fatal(err)
	}
}

// spoil damages the stored file of a book: one bit is wrong, or it is gone.
func (e *env) spoil(id, how string) {
	e.t.Helper()
	b, err := e.lib.Book(nil, id)
	if err != nil {
		e.t.Fatal(err)
	}
	p := e.lib.S.Blobs.Path(b.Rec.Artifact.SHA256)
	if how == "missing" {
		err = os.Remove(p)
	} else {
		data := artifact(e.t, e.lib, id)
		data[len(data)/2] ^= 1
		err = os.WriteFile(p, data, 0o600)
	}
	if err != nil {
		e.t.Fatal(err)
	}
}

// TestDamagedFile: a stored file that is damaged or missing never reaches the
// Kobo. It is made again from the book's original, and the download works.
func TestDamagedFile(t *testing.T) {
	for _, how := range []string{"changed", "missing"} {
		e := setup(t, nil)
		id := e.add("Harbor", 91, nil)
		want := artifact(t, e.lib, id)
		e.sync()
		e.spoil(id, how)
		if err := e.dev.Download(id); err != nil {
			t.Errorf("%s: %v", how, err)
			continue
		}
		if !bytes.Equal(e.dev.Books[id].File, want) {
			t.Errorf("%s: the Kobo has another file", how)
		}
		if l := e.ledger()[id]; l.DownloadState != "complete" || l.DownloadedContentRev != 1 {
			t.Errorf("%s: ledger %+v", how, l)
		}
		if pages := e.sync(); pages != 1 || e.dev.Books[id].Changed != 0 {
			t.Errorf("%s: the next Sync brought a change: %+v", how, e.dev.Books[id])
		}
		e.checkConsistent()
	}
}

// TestDamagedFileOfAnOlderVersion: a file made by an older ebook_sync can come
// out differently now. The Kobo then gets it as an update at the next Sync,
// also if the user holds updates: the file the Kobo knows is gone.
func TestDamagedFileOfAnOlderVersion(t *testing.T) {
	e := setup(t, nil)
	id := e.add("Harbor", 91, nil)
	e.olderBuild(id)
	e.sync()
	if err := e.lib.Decide(id, library.DecisionHold); err != nil {
		t.Fatal(err)
	}
	e.spoil(id, "changed")
	for range 2 { // the Kobo may try again before it syncs
		if err := e.dev.Download(id); err == nil {
			t.Fatal("the Kobo got a file with other bytes than announced")
		}
	}
	e.sync()
	if err := e.dev.Download(id); err != nil {
		t.Fatalf("after the next Sync: %v", err)
	}
	if !bytes.Equal(e.dev.Books[id].File, artifact(t, e.lib, id)) {
		t.Error("the Kobo has another file")
	}
	if b, _ := e.lib.Book(nil, id); b.CurrentRev != 2 {
		t.Errorf("version %d, want 2", b.CurrentRev)
	}
	e.checkConsistent()
}

// TestUnreadableRecord: a book whose record cannot be read does not keep the
// others from the Kobo, and a deleted one still leaves it.
func TestUnreadableRecord(t *testing.T) {
	e := setup(t, nil)
	first, second, third := e.add("Harbor", 1, nil), e.add("Lighthouse", 2, nil), e.add("Tide", 3, nil)
	spoil := func(id string) {
		t.Helper()
		if _, err := e.lib.S.DB.Exec(`UPDATE revisions SET record_json = '{' WHERE book_id = ?`, id); err != nil {
			t.Fatal(err)
		}
	}
	spoil(first)
	e.sync()
	if v := e.hubVisible(); len(v) != 2 || v[second] == nil || v[third] == nil {
		t.Fatalf("on the Kobo: %v", v)
	}
	if err := e.lib.Trash(second, true); err != nil {
		t.Fatal(err)
	}
	spoil(second)
	e.sync()
	if v := e.hubVisible(); len(v) != 1 || v[third] == nil {
		t.Fatalf("on the Kobo after deleting one: %v", v)
	}
}

func TestRequestHygiene(t *testing.T) {
	e := setup(t, nil)
	id := e.add("Guarded", 91, nil)

	// A desktop browser can't trigger a sync.
	req, _ := http.NewRequest(http.MethodGet, e.dev.Base+"/v1/library/sync", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/130.0")
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("browser sync: %v %v", resp, err)
	}
	resp.Body.Close()
	if len(e.ledger()) != 0 {
		t.Fatal("a browser visit changed the ledger")
	}

	// Unknown token.
	other := kobosim.New(e.srv.URL + "/kobo/" + strings.Repeat("x", 43))
	if _, err := other.Sync(); err == nil {
		t.Fatal("an unknown token synced")
	}
	// The token binds to the first device that uses it.
	e.sync()
	thief := kobosim.New(e.dev.Base)
	thief.KoboID = "N418999999999"
	if _, err := thief.Sync(); err == nil {
		t.Fatal("a second device used the token")
	}
	// Static page, no token.
	resp, err = http.Get(e.srv.URL + "/")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("static page: %v %v", resp, err)
	}
	resp.Body.Close()

	// Analytics and catalog lookups never carry hub IDs to the store.
	storeID := kobosim.StoreBookID(2)
	body := fmt.Sprintf(`{"Events":[{"EventType":"OpenContent","Attributes":{"ContentId":%q}},{"EventType":"OpenContent","Attributes":{"ContentId":%q}}]}`, id, storeID)
	if resp, _, err := e.dev.Do(http.MethodPost, "/v1/analytics/event", []byte(body), nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("analytics: %v %v", resp, err)
	}
	resp2, _, _ := e.dev.Do(http.MethodGet, "/v1/products/"+id+"/nextread", nil, nil)
	if resp2.StatusCode != http.StatusNotFound {
		t.Errorf("hub product lookup: %s", resp2.Status)
	}
	e.dev.Do(http.MethodGet, "/v1/products/"+storeID+"/nextread", nil, nil)
	if !strings.Contains(strings.Join(e.store.Bodies(), ""), storeID) {
		t.Error("the store event was not forwarded")
	}
	if !strings.Contains(strings.Join(e.store.Requests(), "\n"), "/v1/products/"+storeID+"/nextread") {
		t.Error("the store lookup was not forwarded")
	}
	e.noHubIDsAtStore(id)

	// Revoked device.
	if err := gateway.RevokeDevice(e.lib.S.DB, time.Now(), e.devID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.dev.Sync(); err == nil {
		t.Fatal("a revoked device synced")
	}
}

// TestBusyLibrary: a Kobo does not wait for its notes to be written while
// something else has the library to itself for a long time.
func TestBusyLibrary(t *testing.T) {
	e := setup(t, nil)
	id := e.add("The Lighthouse", 11, nil)
	e.sync()
	other, err := store.Open(e.lib.S.Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	tx, err := other.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	begin := time.Now()
	resp, _, err := e.dev.Do(http.MethodGet, "/v1/library/"+id+"/metadata", nil, nil)
	if took := time.Since(begin); err != nil || resp.StatusCode != http.StatusOK || took > 10*time.Second {
		t.Errorf("a book's details: %v %v after %s", resp, err, took.Round(time.Second))
	}
}

// told counts the events of one kind in the Activity list.
func (e *env) told(kind string) int {
	e.t.Helper()
	list, err := e.lib.Events("", 1000)
	if err != nil {
		e.t.Fatal(err)
	}
	n := 0
	for _, ev := range list {
		if ev.Kind == kind {
			n++
		}
	}
	return n
}

func TestBindWindow(t *testing.T) {
	e := setup(t, nil)
	e.clock.advance(gateway.BindWindow + time.Hour)
	for range 5 {
		if _, err := e.dev.Sync(); err == nil {
			t.Fatal("a token unused for longer than the bind window still works")
		}
	}
	if n := e.told("bind_expired"); n != 1 {
		t.Errorf("the Activity list says %d times that the pairing expired, want once", n)
	}
}

// TestFirstContactEndsOldPairing: when a Kobo first uses a new pairing, the
// one it had before ends. If that fails, it is done at the next contact.
func TestFirstContactEndsOldPairing(t *testing.T) {
	e := setup(t, nil)
	db := e.lib.S.DB
	run := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	old, _, err := gateway.NewDevice(db, e.clock.now(), "Libra 2")
	if err != nil {
		t.Fatal(err)
	}
	run(`UPDATE devices SET serial = 'N418000000042'`)
	run(`CREATE TRIGGER full BEFORE UPDATE OF revoked ON devices BEGIN SELECT RAISE(ABORT, 'the disk is full'); END`)
	if err := e.dev.Init(); err == nil {
		t.Error("the Kobo was answered as if all was well")
	}
	run(`DROP TRIGGER full`)
	if err := e.dev.Init(); err != nil {
		t.Fatal(err)
	}
	if ids, err := gateway.DeviceIDs(db); err != nil || len(ids) != 1 || ids[0] != e.devID {
		t.Errorf("paired: %v (%v), want only %s and not %s", ids, err, e.devID, old)
	}
}

// TestTroubleToldOnce: a Kobo asks for many things in one Sync, and tries
// again and again. What is wrong is told once, not every time.
func TestTroubleToldOnce(t *testing.T) {
	e := setup(t, nil)
	e.store.SetDown(true)
	for range 5 {
		_ = e.dev.Init()
	}
	if n := e.told("store_unreachable"); n != 1 {
		t.Errorf("the Activity list says %d times that the store could not be reached, want once", n)
	}
	thief := kobosim.New(e.dev.Base)
	thief.KoboID = "N418999999999"
	for range 5 {
		_, _ = thief.Sync()
	}
	if n := e.told("foreign_device"); n != 1 {
		t.Errorf("the Activity list says %d times that another device was refused, want once", n)
	}
	// An hour later it is worth telling again.
	if _, err := e.lib.S.DB.Exec(`UPDATE events SET at = '2026-01-01T00:00:00Z'`); err != nil {
		t.Fatal(err)
	}
	_ = e.dev.Init()
	if n := e.told("store_unreachable"); n != 2 {
		t.Errorf("trouble that is still there later is told %d times, want twice", n)
	}
}

// TestNotForTheStore: the store gets neither the hub's own sync token nor
// half a request.
func TestNotForTheStore(t *testing.T) {
	e := setup(t, nil)
	e.add("Guarded", 91, nil)
	e.sync()
	before := len(e.store.Requests())
	for _, method := range []string{http.MethodPost, http.MethodHead, http.MethodPut} {
		resp, _, err := e.dev.Do(method, "/v1/library/sync", nil, map[string]string{"X-Kobo-Synctoken": "the hub's"})
		if err != nil || resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET" {
			t.Errorf("%s of the sync address: %v, %v", method, resp, err)
		}
	}
	long := []byte(`{"Events":["` + strings.Repeat("x", 8<<20) + `"]}`)
	if resp, _, err := e.dev.Do(http.MethodPost, "/v1/analytics/event", long, nil); err != nil || resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("more than eight megabytes of statistics: %v, %v", resp, err)
	}
	if got := e.store.Requests()[before:]; len(got) != 0 {
		t.Errorf("the store got %v", got)
	}
}

func TestReadingStateMerge(t *testing.T) {
	e := setup(t, nil)
	id := e.add("Stateful", 101, nil)
	e.sync()
	if err := e.dev.PutState(id, "Reading", "OEBPS/text/ch2.xhtml", 20); err != nil {
		t.Fatal(err)
	}
	partial := fmt.Sprintf(`{"ReadingStates":[{"EntitlementId":%q,"Statistics":{"LastModified":"2026-12-01T13:00:00Z","SpentReadingMinutes":42}}]}`, id)
	if resp, _, err := e.dev.Do(http.MethodPut, "/v1/library/"+id+"/state", []byte(partial), nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("partial state: %v %v", resp, err)
	}
	_, body, _ := e.dev.Do(http.MethodGet, "/v1/library/"+id+"/state", nil, nil)
	var states []map[string]any
	if err := json.Unmarshal(body, &states); err != nil || len(states) != 1 {
		t.Fatalf("state: %s", body)
	}
	si, _ := states[0]["StatusInfo"].(map[string]any)
	st, _ := states[0]["Statistics"].(map[string]any)
	if si["Status"] != "Reading" || st["SpentReadingMinutes"] != float64(42) {
		t.Fatalf("merged state %v", states[0])
	}
	rs, _ := library.LoadReading(e.lib.S.DB, e.devID)
	if r := rs[id]; r == nil || r.Status != "Reading" || r.LocationSource != "OEBPS/text/ch2.xhtml" || r.Progress != 0.2 {
		t.Fatalf("mirror %+v", rs[id])
	}
}
