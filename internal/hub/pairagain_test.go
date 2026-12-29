package hub

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/gateway"
	"github.com/JonathanJiWu/ebook_sync/internal/kobosim"
	"github.com/JonathanJiWu/ebook_sync/internal/library"
	"github.com/JonathanJiWu/ebook_sync/internal/pairing"
	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
)

// koboInUse is a Kobo that has been paired for a while: the user has read and
// removed books on it, and changed the library.
type koboInUse struct {
	*testing.T
	h    *Hub
	v    *pairing.Volume
	dev  *kobosim.Device
	base string // the gateway's address, up to the token

	onIt      string // on the Kobo, with its file
	listed    string // on the Kobo, but not downloaded yet
	returned  string // on the Kobo again after it was deleted and restored in the app, but not downloaded yet
	outdated  string // on the Kobo; its update was sent but not downloaded yet
	overtaken string // the same, but it is being read, and the next update is held back
	unwanted  string // removed on the Kobo
	takenOff  string // removed from this Kobo in the app, and gone
	leaving   string // removed from this Kobo in the app since the last Sync
	deleted   string // deleted in the app since the last Sync
	reading   string // being read, and an update of the chapter is held back
	readingAt string // the address of the file that is being read

	// night is what happens between the steps of pairing it again.
	night func()
}

func (k *koboInUse) add(title string, edits map[int]int) string {
	k.Helper()
	var seed uint64
	for _, c := range title {
		seed = seed*31 + uint64(c)
	}
	res, err := k.h.L.Ingest(library.IngestRequest{Filename: title + ".epub", Data: testbooks.EPUB(testbooks.Spec{Title: title, Author: "Ada Writer", Language: "en",
		UniqueID: "urn:x:" + title, Chapters: testbooks.Prose(seed, 5, edits), Cover: true})})
	if err != nil || res.Outcome != library.OutcomePublished {
		k.Fatalf("adding %s: %+v, %v", title, res, err)
	}
	return res.BookID
}

func (k *koboInUse) must(err error) {
	k.Helper()
	if err != nil {
		k.Fatal(err)
	}
}

func (k *koboInUse) sync() {
	k.Helper()
	_, err := k.dev.Sync()
	k.must(err)
}

// download has the Kobo fetch a book, and waits until the hub has written that
// down: it does so after the last byte, when the Kobo already goes on.
func (k *koboInUse) download(id string) {
	k.Helper()
	k.must(k.dev.Download(id))
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(time.Millisecond) {
		var known bool
		k.must(k.h.S.DB.QueryRow(`SELECT EXISTS (SELECT 1 FROM device_books WHERE book_id = ?1 AND instr(?2, '/dl/' || ?1 || '/' || downloaded_content_rev || '/'))`,
			id, k.dev.Books[id].FileURL).Scan(&known))
		if known {
			return
		}
		if time.Now().After(end) {
			k.Fatalf("the hub does not know that the Kobo has %s", k.dev.Books[id].Title)
		}
	}
}

// connect has the Kobo use the address in its settings, as a hub on this
// computer answers there.
func (k *koboInUse) connect(prefix string) {
	k.Helper()
	_, token := endpointToken(k.T, k.v, prefix)
	if k.dev == nil {
		k.dev = kobosim.New(k.base + token)
	}
	k.dev.Base = k.base + token
}

func newKoboInUse(t *testing.T) *koboInUse {
	t.Helper()
	st := kobosim.NewStore(1)
	t.Cleanup(st.Close)
	h, _ := onlineHub(t, st.URL())
	h.Cfg.WelcomeBook = false
	h.G.SetNewBookCap(20)
	srv := httptest.NewServer(h.G)
	t.Cleanup(srv.Close)
	h.G.SetOrigin(srv.URL)
	k := &koboInUse{T: t, h: h, v: testVolume(t, "4.38.21908"), base: srv.URL + "/kobo/"}
	_, err := h.Pair(k.v, "192.168.1.20", false)
	k.must(err)
	k.connect("http://192.168.1.20:28765/kobo/")

	k.onIt, k.outdated, k.unwanted = k.add("On it", nil), k.add("Outdated", nil), k.add("Unwanted", nil)
	k.takenOff, k.leaving, k.deleted, k.reading = k.add("Taken off", nil), k.add("Leaving", nil), k.add("Deleted", nil), k.add("Reading", nil)
	k.returned, k.overtaken = k.add("Returned", nil), k.add("Overtaken", nil)
	k.sync()
	for _, id := range []string{k.onIt, k.outdated, k.unwanted, k.takenOff, k.leaving, k.deleted, k.reading, k.returned, k.overtaken} {
		k.download(id)
	}
	k.listed = k.add("Listed", nil)
	k.must(k.dev.Delete(k.unwanted))
	k.must(h.L.RemoveFromDevice(k.takenOff, k.device()))
	k.must(h.L.Trash(k.returned, true))
	for _, id := range []string{k.reading, k.overtaken} {
		k.must(k.dev.PutState(id, "Reading", "OEBPS/text/ch3.xhtml", 43))
	}
	k.add("Reading", map[int]int{3: 2})
	k.add("Outdated", map[int]int{2: 1})
	k.add("Overtaken", map[int]int{2: 1})
	k.sync()
	if !k.dev.Books[k.takenOff].Removed || !k.dev.Books[k.returned].Removed {
		t.Fatal("the Kobo has not removed what it should")
	}
	k.must(h.L.Restore(k.returned))
	k.add("Overtaken", map[int]int{2: 1, 3: 2})
	k.sync()
	k.readingAt = k.dev.Books[k.reading].FileURL
	for id := range k.toDownload() {
		if b := k.dev.Books[id]; b == nil || b.Removed || b.File != nil {
			t.Fatalf("before the Kobo is paired again, it should list this book without its file: %+v", b)
		}
	}
	if k.dev.Books[k.reading].File == nil {
		t.Fatal("the update of the chapter that is being read was not held back")
	}
	// The computer has a new address, so the Kobo hears nothing of these.
	k.must(h.L.Trash(k.deleted, true))
	k.must(h.L.RemoveFromDevice(k.leaving, k.device()))
	k.night = func() {}
	return k
}

// toDownload are the books that the Kobo lists but has not downloaded yet, with
// the version that it gets when it is paired again before it does.
func (k *koboInUse) toDownload() map[string]int {
	return map[string]int{k.listed: 1, k.returned: 1, k.outdated: 2, k.overtaken: 3}
}

// downloadAll has the Kobo download what it lists.
func (k *koboInUse) downloadAll() {
	k.Helper()
	for id := range k.toDownload() {
		k.download(id)
	}
}

// lieAround has so many days go by in which nobody uses the Kobo: what was
// written down about its pairings gets a day older each time, and every night
// the library is cleaned up, also those between the steps of pairing it again.
func (k *koboInUse) lieAround(days int) {
	k.Helper()
	k.night = func() { k.lieAround(1) }
	for range days {
		k.must(k.h.S.Tx(context.Background(), func(tx *sql.Tx) error {
			const older = `strftime('%Y-%m-%dT%H:%M:%SZ', `
			_, err := tx.Exec(`UPDATE kv SET value = ` + older + `substr(value, 1, 20), '-1 day') || ' ' || COALESCE(` + older + `substr(value, 22), '-1 day'), '') WHERE key = 'cleaned_up'`)
			for table, columns := range map[string][]string{
				"devices": {"created_at", "bind_deadline", "bound_at", "last_contact_at", "last_sync_at"},
				"events":  {"at"}, "sync_batches": {"created_at", "acked_at"},
			} {
				for _, c := range columns {
					if err == nil {
						_, err = tx.Exec(`UPDATE ` + table + ` SET ` + c + ` = ` + older + c + `, '-1 day')`)
					}
				}
			}
			return err
		}))
		k.must(k.h.L.CleanUp())
	}
}

// settings has the Kobo use this settings file.
func (k *koboInUse) settings(conf []byte) {
	k.Helper()
	k.must(os.WriteFile(k.v.ConfPath(), conf, 0o600))
	k.dev.Base, _ = pairing.GetKey(conf, pairing.Section, "api_endpoint")
}

// typeIn has the person type a line with this address into its settings.
func (k *koboInUse) typeIn(address string) {
	k.Helper()
	conf, _, err := pairing.PlanPair(browserKobo(k.T, k.v).Conf, address)
	k.must(err)
	k.settings(conf)
}

// byHand shows a line and has the person type it in. It returns the pairing.
func (k *koboInUse) byHand() string {
	k.Helper()
	id, address, err := k.h.ManualPair()
	k.must(err)
	k.typeIn(address)
	return id
}

// inBrowser has the browser write the settings of a new pairing, but not say
// that it did. It returns the pairing.
func (k *koboInUse) inBrowser() string {
	k.Helper()
	plan, err := k.h.PlanBrowserPair(browserKobo(k.T, k.v), false)
	k.must(err)
	k.settings(plan.Conf)
	return plan.DeviceID
}

func (k *koboInUse) finish(pairing string) {
	k.Helper()
	_, err := k.h.FinishBrowserPair(pairing, "")
	k.must(err)
}

func (k *koboInUse) overUSB(ip string) {
	k.Helper()
	_, err := k.h.Pair(k.v, ip, false)
	k.must(err)
	k.connect("http://" + ip + ":28765/kobo/")
}

// unpairInBrowser puts the settings back, as the browser does.
func (k *koboInUse) unpairInBrowser() {
	k.Helper()
	plan, err := k.h.PlanBrowserUnpair(browserKobo(k.T, k.v), nil)
	k.must(err)
	k.must(k.h.FinishBrowserUnpair(plan.Volume.Serial, plan.RestoredFrom, plan.DeviceID))
	k.settings(plan.Conf)
}

// forget has the person forget the Kobo in the app.
func (k *koboInUse) forget(pairing string) {
	k.Helper()
	k.must(gateway.RevokeDevice(k.h.S.DB, k.h.L.Now(), pairing))
}

// counts is how often each book was sent to the Kobo.
func (k *koboInUse) counts() map[string]int {
	n := map[string]int{}
	for id, b := range k.dev.Books {
		n[id] = b.Announced + b.Changed
	}
	return n
}

// wantNotAgain checks that nothing was sent to the Kobo since then, except for
// these books, once each, and that nothing came back.
func (k *koboInUse) wantNotAgain(before map[string]int, once ...string) {
	k.Helper()
	for id, n := range k.counts() {
		if slices.Contains(once, id) {
			n--
		}
		if n != before[id] {
			k.Errorf("%s was sent %d times, want %d", k.dev.Books[id].Title, n, before[id])
		}
	}
	k.wantUserChoices()
}

// wantLedger checks that the hub knows what is on the Kobo, and that only the
// pairing in use has a record of that.
func (k *koboInUse) wantLedger() {
	k.Helper()
	led, err := library.LoadLedger(k.h.S.DB, k.device())
	k.must(err)
	for id, b := range k.dev.Books {
		if known := led[id] != nil && led[id].State == "acked"; id != kobosim.StoreBookID(1) && known == b.Removed {
			k.Errorf("%s: it is on the Kobo: %v; the hub thinks so: %v", b.Title, !b.Removed, known)
		}
	}
	var others int
	k.must(k.h.S.DB.QueryRow(`SELECT (SELECT COUNT(*) FROM device_books b JOIN devices d USING (device_id) WHERE d.revoked = 1)
		+ (SELECT COUNT(*) FROM reading_states r JOIN devices d USING (device_id) WHERE d.revoked = 1)`).Scan(&others))
	if others != 0 {
		k.Errorf("pairings that are over still have a record of %d books", others)
	}
}

// setUpByHand makes the pairing that there is one that was typed in: nobody
// knows the serial number of the Kobo then.
func (k *koboInUse) setUpByHand() {
	k.Helper()
	_, err := k.h.S.DB.Exec(`UPDATE devices SET serial = '', name = 'Kobo'`)
	k.must(err)
}

// paired are the pairings there are. An address that was shown for typing in,
// and that no Kobo has used yet, is none: another Kobo may get it. Neither is one
// that the browser has not finished, until the Kobo calls with it.
func (k *koboInUse) paired() []string {
	k.Helper()
	return slices.DeleteFunc(liveDevices(k.T, k.h), func(id string) bool {
		var none bool
		k.must(k.h.S.DB.QueryRow(`SELECT bound_at IS NULL AND (serial = '' OR EXISTS (SELECT 1 FROM kv WHERE key = 'pending_pair:' || device_id))
			FROM devices WHERE device_id = ?`, id).Scan(&none))
		return none
	})
}

// device is the ID of the one pairing there is, or the one in use.
func (k *koboInUse) device() string {
	k.Helper()
	live := k.paired()
	if len(live) > 1 {
		live = slices.DeleteFunc(live, func(id string) bool {
			var unused bool
			k.must(k.h.S.DB.QueryRow(`SELECT bound_at IS NULL FROM devices WHERE device_id = ?`, id).Scan(&unused))
			return unused
		})
	}
	if len(live) != 1 {
		k.Fatalf("paired devices: %v", live)
	}
	return live[0]
}

// wantUserChoices checks what never comes back, or has to go.
func (k *koboInUse) wantUserChoices() {
	k.Helper()
	for what, id := range map[string]string{
		"the user removed on the Kobo": k.unwanted, "the user took off this Kobo": k.takenOff,
		"the user took off this Kobo just before": k.leaving, "the user deleted": k.deleted,
	} {
		if b := k.dev.Books[id]; b != nil && !b.Removed {
			k.Errorf("a book that %s is on the Kobo", what)
		}
	}
}

// pairings are the ways to pair a Kobo again.
func (k *koboInUse) pairings() map[string]func() {
	return map[string]func(){
		"over USB":                               func() { k.overUSB("192.168.1.21") },
		"over USB, twice":                        func() { k.overUSB("192.168.1.21"); k.overUSB("192.168.1.22") },
		"in the browser":                         func() { k.finish(k.inBrowser()) },
		"in the browser, at the second try":      func() { k.inBrowser(); k.finish(k.inBrowser()) },
		"in a browser that was closed too early": func() { k.inBrowser() },
		"in a browser that was slow to say so":   func() { id := k.inBrowser(); k.sync(); k.finish(id) },
		"by hand":                                func() { k.byHand() },
		"by hand, at the second try":             func() { k.byHand(); k.byHand() },
		"by hand, by a Kobo that does not say at once which it is": func() {
			k.byHand()
			id := k.dev.KoboID
			k.dev.KoboID = ""
			k.must(k.dev.Init())
			k.dev.KoboID = id
		},
		"in the browser, and then by hand": func() { k.finish(k.inBrowser()); k.night(); k.byHand() },
		"over USB, and then by hand":       func() { k.overUSB("192.168.1.21"); k.night(); k.byHand() },
		"by hand, and then in the browser": func() { k.byHand(); k.night(); k.finish(k.inBrowser()) },
		"after unpairing": func() {
			_, err := k.h.Unpair(k.v)
			k.must(err)
			k.night()
			k.overUSB("192.168.1.20")
		},
	}
}

// TestPairAgain: pairing a Kobo again, because the computer has a new address
// for example, changes the way to it, and nothing else. That is so in every
// way to pair it, whichever was used before, and however long it was not used.
func TestPairAgain(t *testing.T) {
	type again struct {
		how   string
		prior func(*koboInUse)
		left  int // pairings that have the Kobo's serial number, but nobody can tell that it is this one
	}
	cases := map[string]again{}
	for _, how := range []string{"over USB", "over USB, twice", "after unpairing", "in the browser", "in the browser, at the second try",
		"in a browser that was closed too early", "in a browser that was slow to say so", "by hand", "by hand, at the second try",
		"by hand, by a Kobo that does not say at once which it is", "in the browser, and then by hand", "over USB, and then by hand",
		"by hand, and then in the browser"} {
		cases[how] = again{how: how, prior: func(*koboInUse) {}}
		cases[how+", after 40 days"] = again{how: how, prior: func(k *koboInUse) { k.lieAround(40) }}
	}
	for _, how := range []string{"in the browser", "in a browser that was closed too early", "by hand"} {
		cases["first by hand, then "+how] = again{how: how, prior: (*koboInUse).setUpByHand}
	}
	cases["first by hand, by a Kobo that never said which it is, then in the browser"] = again{how: "in the browser", prior: func(k *koboInUse) {
		k.setUpByHand()
		_, err := k.h.S.DB.Exec(`UPDATE devices SET kobo_device_id = NULL`)
		k.must(err)
	}}
	for _, how := range []string{"over USB", "in the browser"} {
		cases[how+", when it had not synced since it was paired 40 days ago"] = again{how: "over USB", prior: func(k *koboInUse) {
			k.pairings()[how]()
			k.lieAround(42)
		}}
	}
	// Of a Kobo that was set up by hand, only the ID is known. A new pairing in
	// the browser tells the serial number, but not the ID until the first Sync.
	for what, c := range map[string]again{
		"unpaired and paired in the browser": {left: 1, prior: func(k *koboInUse) {
			k.unpairInBrowser()
			k.finish(k.inBrowser())
			k.lieAround(42)
		}},
		"paired in the browser, and the older one of the two that the app then shows was forgotten": {left: 1, prior: func(k *koboInUse) {
			old := k.device()
			k.finish(k.inBrowser())
			k.forget(old)
			k.lieAround(42)
		}},
		"paired by hand again, but its first Sync did not get far": {prior: func(k *koboInUse) {
			k.byHand()
			k.must(k.dev.Init())
			k.lieAround(42)
		}},
		"unpaired and paired in the browser, and forgotten after a while": {prior: func(k *koboInUse) {
			k.unpairInBrowser()
			id := k.inBrowser()
			k.finish(id)
			k.lieAround(20)
			k.forget(id)
			k.lieAround(20)
		}},
	} {
		prior := func(k *koboInUse) { k.setUpByHand(); c.prior(k) }
		cases["first by hand; "+what+"; not used for 40 days; then in the browser"] = again{how: "in the browser", prior: prior}
		cases["first by hand; "+what+"; not used for 40 days; then by hand"] = again{how: "by hand", prior: prior, left: c.left}
	}
	cases["in the browser, forgotten after a while, then by hand"] = again{how: "by hand", prior: func(k *koboInUse) {
		id := k.inBrowser()
		k.finish(id)
		k.lieAround(20)
		k.forget(id)
		k.lieAround(20)
	}}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			k := newKoboInUse(t)
			c.prior(k)
			before := k.counts()
			old := k.dev.Base
			k.pairings()[c.how]()
			k.night()
			for range 2 {
				k.sync()
			}
			k.wantUserChoices()
			b := k.dev.Books[k.reading]
			if b.FileURL != k.readingAt || b.File == nil {
				t.Error("the update of the chapter that is being read was not held back")
			}
			// What is on the Kobo is not sent again, neither by the hub nor by
			// the store.
			for _, id := range []string{k.onIt, k.reading, kobosim.StoreBookID(1)} {
				if b := k.dev.Books[id]; b.Removed || b.Announced+b.Changed != before[id] || id == k.onIt && b.File == nil {
					t.Errorf("%s was sent again: %d times, %d before", b.Title, b.Announced+b.Changed, before[id])
				}
			}
			// What is still to be downloaded has an address that works, and was
			// sent for that once.
			for id, rev := range k.toDownload() {
				if b := k.dev.Books[id]; b.Announced+b.Changed != before[id]+1 {
					t.Errorf("%s was sent %d times more, want once", b.Title, b.Announced+b.Changed-before[id])
				}
				if err := k.dev.Download(id); err != nil {
					t.Errorf("%s: %v", k.dev.Books[id].Title, err)
					continue
				}
				if want := fmt.Sprintf("/dl/%s/%d/", id, rev); !bytes.Contains([]byte(k.dev.Books[id].FileURL), []byte(want)) {
					t.Errorf("%s was downloaded from %s, want %s", k.dev.Books[id].Title, k.dev.Books[id].FileURL, want)
				}
			}
			k.sync()
			st, err := k.h.L.DeviceState(nil, k.device())
			k.must(err)
			for _, e := range st.Entries {
				if waits := e.NeedsNew || e.NeedsContent; waits != (e.Book.BookID == k.reading) {
					t.Errorf("%s: waits to be sent: %v", k.dev.Books[e.Book.BookID].Title, waits)
				}
			}
			if len(st.Removals) != 0 {
				t.Errorf("%d removals left", len(st.Removals))
			}
			if rs, err := library.LoadReading(k.h.S.DB, k.device()); err != nil || rs[k.reading] == nil || rs[k.reading].Progress != 0.43 {
				t.Errorf("the place in the book is forgotten: %+v, %v", rs[k.reading], err)
			}
			if n := len(k.paired()); n != 1+c.left {
				t.Errorf("the app lists %d Kobos, want %d", n, 1+c.left)
			}
			k.wantLedger()
			// The app still calls it by its serial number, if it ever knew that.
			var serial, title string
			k.must(k.h.S.DB.QueryRow(`SELECT serial, name FROM devices WHERE device_id = ?`, k.device()).Scan(&serial, &title))
			wantSerial, wantTitle := k.v.Serial, koboName(k.v)
			if strings.HasPrefix(name, "first by hand") && strings.HasSuffix(name, "by hand") {
				wantSerial, wantTitle = "", "Kobo"
			}
			if serial != wantSerial || title != wantTitle {
				t.Errorf("the Kobo is called %q, serial number %q, want %q, %q", title, serial, wantTitle, wantSerial)
			}
			k.dev.Base = old
			if _, err := k.dev.Sync(); err == nil {
				t.Error("the address from before still works")
			}
		})
	}
}

// TestPairAgainWithoutTheFile: a book whose file was removed on the Kobo is not
// sent again with the new address of the file. The Kobo finds that in the book's
// details, and else the user can remove the book and send it again.
func TestPairAgainWithoutTheFile(t *testing.T) {
	k := newKoboInUse(t)
	k.sync()
	before := k.counts()
	k.overUSB("192.168.1.21")
	k.sync()
	k.wantNotAgain(before, slices.Collect(maps.Keys(k.toDownload()))...)
	b := k.dev.Books[k.onIt]
	b.File = nil
	if k.dev.Download(k.onIt) == nil {
		t.Error("the address from the last pairing still works")
	}
	old := b.URL
	k.must(k.dev.Refresh(k.onIt))
	k.download(k.onIt)

	b.URL, b.File = old, nil
	k.must(k.h.L.RemoveFromDevice(k.onIt, k.device()))
	k.sync()
	k.must(k.h.L.SendAgain(k.onIt, k.device()))
	k.sync()
	k.download(k.onIt)
	k.wantLedger()
}

// TestPairAgainBrokenDownload: the answer to the first Sync with the new address
// gets lost. The Kobo finds the address of a file in the book's details, but the
// download breaks off. In its list, that address is still the dead one. So the
// book is announced again, though it is being read.
func TestPairAgainBrokenDownload(t *testing.T) {
	k := newKoboInUse(t)
	k.overUSB("192.168.1.21")
	k.dev.DropAfter = 1
	if _, err := k.dev.Sync(); !errors.Is(err, kobosim.ErrLost) {
		t.Fatal(err)
	}
	b := k.dev.Books[k.overtaken]
	old := b.URL
	k.must(k.dev.Refresh(k.overtaken))
	_, _, err := k.dev.Do(http.MethodGet, b.URL, nil, map[string]string{"Range": "bytes=0-99"})
	k.must(err)
	b.URL = old
	k.sync()
	k.download(k.overtaken)
	k.wantLedger()
}

// TestPairAgainWhileReading: a book that is being read keeps its file when the
// Kobo is paired again and an update changes that chapter, however the file came
// to the Kobo.
func TestPairAgainWhileReading(t *testing.T) {
	read := func(k *koboInUse, id string) string {
		k.must(k.dev.PutState(id, "Reading", "OEBPS/text/ch3.xhtml", 43))
		return id
	}
	for what, start := range map[string]func(*koboInUse) string{
		"the update got lost on the way before": func(k *koboInUse) string {
			k.downloadAll()
			k.sync()
			k.add("On it", map[int]int{3: 2})
			k.dev.DropAfter = 1
			if _, err := k.dev.Sync(); !errors.Is(err, kobosim.ErrLost) {
				k.Fatal(err)
			}
			read(k, k.onIt)
			k.sync()
			k.overUSB("192.168.1.21")
			return k.onIt
		},
		"the Kobo found a newer version than it was sent in the book's details": func(k *koboInUse) string {
			id := k.add("Fresh", nil)
			k.sync()
			k.add("Fresh", map[int]int{3: 2})
			k.must(k.dev.Refresh(id))
			k.download(id)
			read(k, id)
			k.overUSB("192.168.1.21")
			return id
		},
		"the Kobo found the new address in the book's details": func(k *koboInUse) string {
			k.overUSB("192.168.1.21")
			k.must(k.dev.Refresh(k.listed))
			k.download(k.listed)
			read(k, k.listed)
			k.add("Listed", map[int]int{3: 2})
			return k.listed
		},
	} {
		t.Run(what, func(t *testing.T) {
			k := newKoboInUse(t)
			k.sync()
			id := start(k)
			file := k.dev.Books[id].FileURL
			for range 2 {
				k.sync()
			}
			if b := k.dev.Books[id]; b.File == nil || b.FileURL != file {
				t.Error("the file is gone")
			}
			k.wantLedger()
		})
	}
}

// TestPairAgainAnyOrder: a person tries this and that, puts the Kobo in a drawer
// and comes back to it. Unless it had no pairing for a month, it goes on where it
// was once it is paired and syncs.
func TestPairAgainAnyOrder(t *testing.T) {
	ends := []string{"over USB", "in the browser", "by hand"}
	steps := append([]string{"begun in the browser", "read by the browser", "the line before", "unpaired", "forgotten", "a Sync", "a Sync", "a call",
		"a book taken off", "a day", "5 days", "20 days", "35 days"}, ends...)
	for n := range uint64(40) {
		// These find the most of what was wrong when this was written.
		rnd := rand.New(rand.NewPCG(110+n, 0))
		var plan []string
		for range 2 + rnd.IntN(6) {
			plan = append(plan, steps[rnd.IntN(len(steps))])
		}
		plan = append(plan, ends[rnd.IntN(len(ends))])
		byHand := rnd.IntN(2) == 0
		t.Run(fmt.Sprintf("set up by hand: %v; %s", byHand, strings.Join(plan, "; ")), func(t *testing.T) {
			k := newKoboInUse(t)
			k.sync()
			k.downloadAll()
			if byHand {
				k.setUpByHand()
			}
			before := k.counts()
			var lines, takenOff []string
			unpaired := 0 // days
			for _, step := range plan {
				var days int
				_, ours := k.h.ConfStatus(browserKobo(t, k.v).Conf)
				switch step {
				case "over USB":
					k.overUSB("192.168.1.21")
				case "in the browser":
					k.finish(k.inBrowser())
				case "begun in the browser":
					k.inBrowser()
				case "read by the browser":
					_, err := k.h.PlanBrowserPair(browserKobo(t, k.v), false)
					k.must(err)
				case "by hand":
					k.byHand()
					lines = append(lines, k.dev.Base)
				case "the line before":
					if len(lines) > 1 {
						k.typeIn(lines[len(lines)-2])
					}
				case "unpaired":
					if ours != "" {
						k.unpairInBrowser()
					}
				case "forgotten":
					if paired := k.paired(); len(paired) > 0 {
						k.forget(paired[0])
					}
				case "a Sync", "a call": // it fails if the pairing is over
					if ours != "" && step == "a Sync" {
						_, _ = k.dev.Sync()
					} else if ours != "" {
						_ = k.dev.Init()
					}
				case "a book taken off": // the Kobo in the app that has it
					for _, id := range k.paired() {
						if led, err := library.LoadLedger(k.h.S.DB, id); err != nil || led[k.onIt] != nil && led[k.onIt].State == "acked" {
							k.must(errors.Join(err, k.h.L.RemoveFromDevice(k.onIt, id)))
							takenOff = []string{k.onIt}
						}
					}
				case "a day":
					days = 1
				default:
					_, err := fmt.Sscanf(step, "%d days", &days)
					k.must(err)
				}
				for range days {
					k.lieAround(1)
					if unpaired++; len(k.paired()) > 0 {
						unpaired = 0
					}
					if unpaired == library.RecordDays-1 {
						return // it starts anew then
					}
				}
			}
			for range 3 {
				k.sync()
			}
			if len(takenOff) > 0 && !k.dev.Books[k.onIt].Removed {
				t.Error("the book that was taken off is still on the Kobo")
			}
			k.wantNotAgain(before, takenOff...)
			k.wantLedger()
		})
	}
}

// TestPairAgainMeanwhile: a line was typed into the Kobo's settings, and nobody
// knows yet which Kobo it is. What happens until then counts, and so does what
// was before.
func TestPairAgainMeanwhile(t *testing.T) {
	type at struct {
		*koboInUse
		pairing string
	}
	for what, c := range map[string]struct {
		do   func(at) // before the Kobo tells which it is
		once func(*koboInUse) []string
		want func(at)
	}{
		"a book is taken off it in the app": {
			do:   func(k at) { k.must(k.h.L.RemoveFromDevice(k.onIt, k.pairing)) },
			once: func(k *koboInUse) []string { return []string{k.onIt} },
			want: func(k at) {
				if !k.dev.Books[k.onIt].Removed {
					k.Error("the book is still on the Kobo")
				}
			},
		},
		"a book that was taken off it is wanted again": {
			do: func(k at) {
				k.must(k.h.L.RemoveFromDevice(k.takenOff, k.pairing))
				k.must(k.h.L.SendAgain(k.takenOff, k.pairing))
			},
			once: func(k *koboInUse) []string { return []string{k.takenOff} },
			want: func(k at) {
				if k.dev.Books[k.takenOff].Removed {
					k.Error("the book is not on the Kobo")
				}
				k.dev.Books[k.takenOff].Removed = true // it is no choice any more
			},
		},
		"a book is removed on it": {
			do: func(k at) { k.must(k.dev.Delete(k.onIt)) },
			want: func(k at) {
				if led, err := library.LoadLedger(k.h.S.DB, k.pairing); err != nil || led[k.onIt] == nil || led[k.onIt].State != "removed_on_kobo" {
					k.Errorf("the hub knows of the book: %+v, %v", led[k.onIt], err)
				}
			},
		},
		"it tells the place in a book": {
			do: func(k at) { k.must(k.dev.PutState(k.reading, "Reading", "OEBPS/text/ch3.xhtml", 44)) },
			want: func(k at) {
				if rs, err := library.LoadReading(k.h.S.DB, k.pairing); err != nil || rs[k.reading] == nil || rs[k.reading].Progress != 0.44 {
					k.Errorf("the hub knows this place: %+v, %v", rs[k.reading], err)
				}
			},
		},
	} {
		t.Run(what, func(t *testing.T) {
			k := newKoboInUse(t)
			k.sync()
			k.downloadAll()
			before := k.counts()
			pairing, ep, err := k.h.ManualPair()
			k.must(err)
			id := k.dev.KoboID
			k.dev.Base, k.dev.KoboID = ep, ""
			k.must(k.dev.Init())
			c.do(at{k, pairing})
			k.dev.KoboID = id
			for range 2 {
				k.sync()
			}
			c.want(at{k, pairing})
			var once []string
			if c.once != nil {
				once = c.once(k)
			}
			k.wantNotAgain(before, once...)
		})
	}
}

// TestPairAgainOlderLine: the person typed in the newer of two lines that were
// shown, then the older one, and then yet another.
func TestPairAgainOlderLine(t *testing.T) {
	k := newKoboInUse(t)
	k.sync()
	k.downloadAll()
	before := k.counts()
	line := func() string {
		_, ep, err := k.h.ManualPair()
		k.must(err)
		return ep
	}
	older, newer := line(), line()
	for _, ep := range []string{newer, older, line()} {
		k.dev.Base = ep
		k.sync()
		k.wantNotAgain(before)
	}
}

// TestPairAgainWhichLast: of several earlier pairings, the last one in use knows
// what is on the Kobo.
func TestPairAgainWhichLast(t *testing.T) {
	const knows = `INSERT INTO device_books(device_id, book_id, state, delivered_rev, delivered_content_rev, delivered_metadata_rev, downloaded_content_rev)
				SELECT 'another', book_id, IIF(EXISTS (SELECT 1 FROM device_books b WHERE b.book_id = books.book_id), 'removed', 'acked'), 1, 1, 1, 1 FROM books`
	const takenOff = "a newer one was not used, but a book was taken off it"
	for what, change := range map[string]string{
		// Version 1.1.0 left both alone, each with what it had sent. That one is
		// about a time when the Kobo had other books, and also the newest one.
		"another one has its own records, and was made later": `
			INSERT INTO devices(device_id, token_hash, hmac_key, name, serial, kobo_device_id, created_at, bound_at, last_sync_at)
				SELECT 'another', 'another', x'00', name, serial, kobo_device_id, '2099-01-01T00:00:00Z', '2099-01-01T00:00:00Z', '2099-01-01T00:00:00Z' FROM devices;
			` + knows + `;
			UPDATE devices SET last_sync_at = '2099-01-02T00:00:00Z' WHERE device_id != 'another'`,
		"another one, set up by hand, has its own records": `
			INSERT INTO devices(device_id, token_hash, hmac_key, name, kobo_device_id, created_at, bound_at, last_sync_at)
				SELECT 'another', 'another', x'00', 'Kobo', kobo_device_id, '2020-01-01T00:00:00Z', '2020-01-01T00:00:00Z', '2020-01-01T00:00:00Z' FROM devices;
			` + knows + ``,
		"this one was set up by hand, and another one has its own records": `
			INSERT INTO devices(device_id, token_hash, hmac_key, name, serial, kobo_device_id, created_at, bound_at, last_sync_at)
				SELECT 'another', 'another', x'00', name, serial, kobo_device_id, '2020-01-01T00:00:00Z', '2020-01-01T00:00:00Z', '2020-01-01T00:00:00Z' FROM devices;
			UPDATE devices SET serial = '', name = 'Kobo' WHERE device_id != 'another';
			` + knows + ``,
		"the computer's clock was ahead when another one was used": `
			INSERT INTO devices(device_id, token_hash, hmac_key, name, serial, kobo_device_id, created_at, bound_at, last_sync_at)
				SELECT 'another', 'another', x'00', name, serial, kobo_device_id, created_at, bound_at, '2099-01-01T00:00:00Z' FROM devices`,
		takenOff: `
			INSERT INTO devices(device_id, token_hash, hmac_key, name, serial, created_at)
				SELECT 'another', 'another', x'00', name, serial, '2099-01-01T00:00:00Z' FROM devices;
			INSERT INTO device_books(device_id, book_id, state, excluded) SELECT 'another', book_id, 'removed', 1 FROM books WHERE title = 'On it'`,
	} {
		for _, how := range []string{"over USB", "in the browser", "by hand"} {
			t.Run(what+", "+how, func(t *testing.T) {
				k := newKoboInUse(t)
				k.sync()
				k.downloadAll()
				before := k.counts()
				added := k.add("Added since", nil)
				_, err := k.h.S.DB.Exec(change)
				k.must(err)
				k.pairings()[how]()
				for range 2 {
					k.sync()
				}
				if b := k.dev.Books[added]; b == nil || b.Removed {
					t.Errorf("a new book did not get to the Kobo: %+v", b)
				}
				once := []string{added}
				if what == takenOff {
					once = append(once, k.onIt)
				}
				if gone := k.dev.Books[k.onIt].Removed; gone != (what == takenOff) {
					t.Errorf("the book left the Kobo: %v", gone)
				}
				k.wantNotAgain(before, once...)
				k.wantLedger()
			})
		}
	}
}

// TestPairAgainLate: a line was typed into the Kobo's settings, and the Kobo gets
// books before it says which one it is. From then on, that counts, and not what
// was before.
func TestPairAgainLate(t *testing.T) {
	for what, begin := range map[string]func(*koboInUse){
		"after a Sync": (*koboInUse).sync,
		"in the middle of the first Sync": func(k *koboInUse) {
			k.must(k.dev.Init())
			if more, err := k.dev.SyncPage(); err != nil || !more {
				k.Fatalf("the first page: more to come: %v, %v", more, err)
			}
		},
	} {
		t.Run(what, func(t *testing.T) {
			k := newKoboInUse(t)
			k.sync()
			id := k.dev.KoboID
			k.byHand()
			k.dev.KoboID = ""
			begin(k)
			k.dev.KoboID = id
			k.sync()
			k.wantLedger()
			before := k.counts()
			k.sync()
			if after := k.counts(); !maps.Equal(before, after) {
				t.Errorf("sent again: %v, before %v", after, before)
			}
		})
	}
}

// TestPairAgainNoAnswer: the Kobo has called with its new pairing, but the answer
// to its Sync did not arrive. It still shows the token that the pairing before gave
// it, also when it is not used for weeks after that.
func TestPairAgainNoAnswer(t *testing.T) {
	for _, how := range []string{"over USB", "in the browser", "by hand"} {
		t.Run(how, func(t *testing.T) {
			k := newKoboInUse(t)
			k.sync()
			k.downloadAll()
			before := k.counts()
			k.pairings()[how]()
			for range 2 {
				k.dev.DropAfter = 1
				if _, err := k.dev.Sync(); err == nil {
					t.Fatal("the answer arrived")
				}
				k.lieAround(40)
			}
			for range 2 {
				k.sync()
			}
			k.wantNotAgain(before)
			k.wantLedger()
		})
	}
}

// TestPairAgainUnconfirmed: the Kobo got a page of a Sync, but then the connection
// was lost. That it has the page, it can only say with its new pairing. Until then
// the person has decided otherwise about some of the books.
func TestPairAgainUnconfirmed(t *testing.T) {
	for _, how := range []string{"over USB", "in the browser", "by hand"} {
		for _, days := range []int{0, 40} {
			t.Run(fmt.Sprintf("%s, %d days later", how, days), func(t *testing.T) {
				k := newKoboInUse(t)
				fresh := k.add("Fresh", nil)
				k.add("On it", map[int]int{1: 1})
				if _, err := k.dev.SyncPage(); err != nil {
					t.Fatal(err)
				}
				before := k.counts()
				if b := k.dev.Books; !b[k.deleted].Removed || !b[k.leaving].Removed || b[fresh] == nil || b[k.onIt].File != nil {
					t.Fatal("the page has not what it should")
				}
				k.must(k.h.L.Restore(k.deleted))
				k.must(k.h.L.SendAgain(k.leaving, k.device()))
				k.must(k.h.L.Trash(fresh, true))
				k.lieAround(days)
				k.pairings()[how]()
				k.dev.DropAfter = 1
				if _, err := k.dev.Sync(); err == nil {
					t.Fatal("the answer arrived")
				}
				for range 2 {
					k.sync()
				}
				for _, id := range []string{k.deleted, k.leaving, k.onIt} {
					k.download(id)
				}
				for range 2 {
					k.sync()
				}
				k.wantLedger()
				if !k.dev.Books[fresh].Removed {
					t.Error("a book that was deleted is still on the Kobo")
				}
				// Two come back, one goes, and the others have a new address.
				once := append(slices.Collect(maps.Keys(k.toDownload())), k.deleted, k.leaving, fresh, k.onIt)
				for id, n := range k.counts() {
					want := before[id]
					if slices.Contains(once, id) {
						want++
					}
					if n != want {
						t.Errorf("%s was sent %d times, want %d", k.dev.Books[id].Title, n, want)
					}
				}
			})
		}
	}
}

// TestNameStays: a Kobo that was set up by hand has its name from an earlier
// pairing. It keeps it when that one is deleted, whatever is paired after that.
func TestNameStays(t *testing.T) {
	k := newKoboInUse(t)
	want := func(when string) {
		t.Helper()
		var serial, name string
		k.must(k.h.S.DB.QueryRow(`SELECT serial, name FROM devices WHERE revoked = 0 AND kobo_device_id = ?`, k.dev.KoboID).Scan(&serial, &name))
		if serial != k.v.Serial || name != koboName(k.v) {
			t.Errorf("%s, the Kobo is called %q, serial number %q, want %q, %q", when, name, serial, koboName(k.v), k.v.Serial)
		}
	}
	k.byHand()
	k.sync()
	want("set up by hand")
	k.lieAround(1)
	k.sync()
	k.lieAround(40)
	var others int
	k.must(k.h.S.DB.QueryRow(`SELECT COUNT(*) FROM devices WHERE revoked = 1`).Scan(&others))
	if others > 0 {
		t.Error("the earlier pairing is still there")
	}
	other := k.second()
	other.byHand()
	other.sync()
	other.overUSB("192.168.1.20")
	other.sync()
	want("when another one was paired")
	k.must(k.h.S.DB.QueryRow(`SELECT COUNT(*) FROM devices WHERE serial = ''`).Scan(&others))
	if others > 0 {
		t.Error("the other Kobo has a name now, but the pairing by hand that it had before has none")
	}
	k.byHand()
	k.sync()
	want("set up by hand again")
}

// TestUnpairAfterByHand: a Kobo whose settings were changed by hand is no
// longer listed once the browser has unpaired it. If another one has tried to
// sync with the same line, this can be either, and the person is told.
func TestUnpairAfterByHand(t *testing.T) {
	for _, tried := range []bool{false, true} {
		k := newKoboInUse(t)
		k.setUpByHand()
		if tried {
			second := k.second()
			second.typeIn(k.dev.Base)
			if _, err := second.dev.Sync(); err == nil {
				t.Fatal("two Kobos sync with one line")
			}
		}
		plan, err := k.h.PlanBrowserUnpair(browserKobo(t, k.v), nil)
		k.must(err)
		k.must(k.h.FinishBrowserUnpair(plan.Volume.Serial, plan.RestoredFrom, plan.DeviceID))
		if live := liveDevices(t, k.h); len(live) == 0 == tried || plan.Warning == "" == tried {
			t.Errorf("another Kobo tried it, too: %v; still paired: %v; warning: %q", tried, live, plan.Warning)
		}
	}
}

// TestSameLineInTwoKobos: the line that was shown for one Kobo is in the
// settings of another one, too. What the browser then does with that one leaves
// the first one as it is.
func TestSameLineInTwoKobos(t *testing.T) {
	for _, c := range []struct {
		tried, byHand bool
		days          int // since then
	}{{true, true, 0}, {true, true, 40}, {false, true, 0}, {false, false, 0}} {
		for _, how := range []string{"pairing", "unpairing"} {
			t.Run(fmt.Sprintf("%s it %d days later, it has tried to sync: %v, the first was set up by hand: %v", how, c.days, c.tried, c.byHand), func(t *testing.T) {
				k := newKoboInUse(t)
				k.sync()
				k.downloadAll()
				if c.byHand {
					k.setUpByHand()
				}
				before := k.counts()

				second := k.second()
				second.typeIn(k.dev.Base)
				if c.tried {
					if _, err := second.dev.Sync(); err == nil {
						t.Fatal("two Kobos sync with one line")
					}
				}
				k.lieAround(c.days)
				if how == "pairing" {
					second.finish(second.inBrowser())
					second.wantAll()
				} else {
					second.unpairInBrowser()
					if c.byHand && !c.tried {
						// Nothing tells that this is not the first one. That one has
						// to be paired again, and goes on then.
						k.pairings()["over USB"]()
					}
				}
				for range 2 {
					k.sync()
				}
				k.wantNotAgain(before)
			})
		}
	}
}

// second is another Kobo, which has never been paired.
func (k *koboInUse) second() *koboInUse {
	k.Helper()
	root := k.TempDir()
	k.must(kobosim.MakeVolume(root, "N418000000043", "4.38.21908"))
	v, err := pairing.Open(root)
	k.must(err)
	dev := kobosim.New("")
	dev.KoboID = "2222222222222222222222222222222222222222"
	books := *k
	books.v, books.dev = v, dev
	return &books
}

// wantAll has a Kobo that was never paired before sync, and checks that it gets
// all books, also those that are not wanted on the other one.
func (k *koboInUse) wantAll() {
	k.Helper()
	for range 2 {
		k.sync()
	}
	for _, id := range append(slices.Collect(maps.Keys(k.toDownload())), k.onIt, k.unwanted, k.takenOff, k.leaving, k.reading) {
		if b := k.dev.Books[id]; b == nil || b.Removed || b.Announced != 1 {
			k.Errorf("the second Kobo did not get a book once: %+v", b)
		}
	}
}

// TestLineReadOnAnotherKobo: a new line is typed into two Kobos, and the browser
// reads the settings of the second one before the first one calls with it. The
// line belongs to the first one all the same.
func TestLineReadOnAnotherKobo(t *testing.T) {
	for _, byHand := range []bool{false, true} {
		for _, inUse := range []bool{false, true} {
			t.Run(fmt.Sprintf("the first was set up by hand: %v, the second is in use: %v", byHand, inUse), func(t *testing.T) {
				k := newKoboInUse(t)
				k.sync()
				k.downloadAll()
				if byHand {
					k.setUpByHand()
				}
				second := k.second()
				var its map[string]int
				if inUse {
					second.finish(second.inBrowser())
					second.wantAll()
					for id := range second.dev.Visible() {
						if id != kobosim.StoreBookID(1) {
							k.must(second.dev.Download(id))
						}
					}
					its = second.counts()
				}
				before, address := k.counts(), second.dev.Base
				k.byHand()
				second.typeIn(k.dev.Base)
				_, err := k.h.PlanBrowserUnpair(browserKobo(t, second.v), nil) // and then the person closes the page
				k.must(err)
				for range 2 {
					k.sync()
				}
				k.wantNotAgain(before)
				if inUse {
					second.dev.Base = address
					second.sync() // its own pairing goes on
				}
				second.finish(second.inBrowser())
				if inUse {
					for range 2 {
						second.sync()
					}
					if again := second.counts(); !maps.Equal(again, its) {
						t.Errorf("sent to the second Kobo again: %v, before %v", again, its)
					}
				} else {
					second.wantAll()
				}
				k.sync()
				k.wantNotAgain(before)
			})
		}
	}
}

// TestTwoKobos: pairing one Kobo leaves another one alone, also if both give
// the same ID, which only their serial numbers can tell then.
func TestTwoKobos(t *testing.T) {
	k := newKoboInUse(t)
	k.sync()
	other := testVolume(t, "4.38.21908")
	other.Serial = "N418000000043"
	out, err := k.h.Pair(other, "192.168.1.20", false)
	k.must(err)
	_, token := endpointToken(t, other, "http://192.168.1.20:28765/kobo/")
	second := kobosim.New(k.base + token)
	second.KoboID = k.dev.KoboID
	_, err = second.Sync()
	k.must(err)
	if live := liveDevices(t, k.h); len(live) != 2 || live[1] != out.DeviceID {
		t.Errorf("paired Kobos: %v", live)
	}
	if b := second.Books[k.reading]; b == nil || b.Announced != 1 {
		t.Errorf("the second Kobo did not get the books: %+v", b)
	}
	k.sync()
}

// TestPairAgainAfterReset: a Kobo that has forgotten its books gets them again,
// except those that the user does not want on it.
func TestPairAgainAfterReset(t *testing.T) {
	for how, change := range map[string]func(*kobosim.Device){
		"after a factory reset":           (*kobosim.Device).Reset,
		"after a Sync with the store":     func(d *kobosim.Device) { d.Token = "store:1" },
		"with a token that is not signed": func(d *kobosim.Device) { d.Token = d.Token[:len(d.Token)-4] + "AAAA" },
	} {
		t.Run(how, func(t *testing.T) {
			k := newKoboInUse(t)
			change(k.dev)
			k.pairings()["over USB"]()
			for range 2 {
				k.sync()
			}
			k.wantUserChoices()
			for _, id := range append(slices.Collect(maps.Keys(k.toDownload())), k.onIt, k.reading) {
				if b := k.dev.Books[id]; b == nil || b.Removed {
					t.Errorf("a book is missing: %+v", b)
				} else if err := k.dev.Download(id); err != nil {
					t.Errorf("%s: %v", b.Title, err)
				}
			}
		})
	}
}
