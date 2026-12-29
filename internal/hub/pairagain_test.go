package hub

import (
	"bytes"
	"fmt"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/kobosim"
	"github.com/JonathanJiWu/ebook_sync/internal/library"
	"github.com/JonathanJiWu/ebook_sync/internal/model"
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
	outdated  string // on the Kobo; its update was sent but not downloaded yet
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
	k.sync()
	for _, id := range []string{k.onIt, k.outdated, k.unwanted, k.takenOff, k.leaving, k.deleted, k.reading} {
		k.must(k.dev.Download(id))
	}
	k.listed = k.add("Listed", nil)
	k.must(k.dev.Delete(k.unwanted))
	k.must(h.L.RemoveFromDevice(k.takenOff, k.device()))
	k.must(k.dev.PutState(k.reading, "Reading", "OEBPS/text/ch3.xhtml", 43))
	k.add("Reading", map[int]int{3: 2})
	k.add("Outdated", map[int]int{2: 1})
	k.sync()
	k.readingAt = k.dev.Books[k.reading].FileURL
	if k.dev.Books[k.outdated].File != nil || k.dev.Books[k.reading].File == nil || !k.dev.Books[k.takenOff].Removed {
		t.Fatal("the Kobo is not as it should be before it is paired again")
	}
	// The computer has a new address, so the Kobo hears nothing of these.
	k.must(h.L.Trash(k.deleted, true))
	k.must(h.L.RemoveFromDevice(k.leaving, k.device()))
	k.night = func() {}
	return k
}

// lieAround has the Kobo last call so many days ago, and the library cleaned
// up every night: last night too, and between the steps of pairing it again.
func (k *koboInUse) lieAround(days int) {
	k.Helper()
	now := time.Now()
	k.h.L.Now = func() time.Time { return now }
	k.night = func() {
		k.must(k.h.L.CleanUp())
		now = now.AddDate(0, 0, 1)
	}
	at := model.FormatTime(now.AddDate(0, 0, -days))
	_, err := k.h.S.DB.Exec(`UPDATE devices SET created_at = ?1, bound_at = ?1, last_contact_at = ?1, last_sync_at = ?1`, at)
	k.must(err)
	k.night()
}

// setUpByHand makes the pairing that there is one that was typed in: nobody
// knows the serial number of the Kobo then.
func (k *koboInUse) setUpByHand() {
	k.Helper()
	_, err := k.h.S.DB.Exec(`UPDATE devices SET serial = '', name = 'Kobo'`)
	k.must(err)
}

// device is the ID of the one pairing there is. An address that was shown for
// typing in, and that no Kobo has used yet, is none: another Kobo may get it.
func (k *koboInUse) device() string {
	k.Helper()
	live := slices.DeleteFunc(liveDevices(k.T, k.h), func(id string) bool {
		var shown bool
		k.must(k.h.S.DB.QueryRow(`SELECT bound_at IS NULL AND serial = '' FROM devices WHERE device_id = ?`, id).Scan(&shown))
		return shown
	})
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
	inBrowser := func() string {
		plan, err := k.h.PlanBrowserPair(browserKobo(k.T, k.v), false)
		k.must(err)
		ep, _ := pairing.GetKey(plan.Conf, pairing.Section, "api_endpoint")
		k.dev.Base = ep
		return plan.DeviceID
	}
	finish := func(id string) {
		_, err := k.h.FinishBrowserPair(id, "")
		k.must(err)
	}
	byHand := func() {
		_, ep, err := k.h.ManualPair()
		k.must(err)
		k.dev.Base = ep
	}
	return map[string]func(){
		"over USB": func() {
			_, err := k.h.Pair(k.v, "192.168.1.21", false)
			k.must(err)
			k.connect("http://192.168.1.21:28765/kobo/")
		},
		"over USB, twice": func() {
			for _, ip := range []string{"192.168.1.21", "192.168.1.22"} {
				_, err := k.h.Pair(k.v, ip, false)
				k.must(err)
			}
			k.connect("http://192.168.1.22:28765/kobo/")
		},
		"in the browser":                         func() { finish(inBrowser()) },
		"in the browser, at the second try":      func() { inBrowser(); finish(inBrowser()) },
		"in a browser that was closed too early": func() { inBrowser() },
		"in a browser that was slow to say so":   func() { id := inBrowser(); k.sync(); finish(id) },
		"by hand":                                byHand,
		"by hand, at the second try":             func() { byHand(); byHand() },
		"by hand, by a Kobo that does not say at once which it is": func() {
			byHand()
			id := k.dev.KoboID
			k.dev.KoboID = ""
			k.must(k.dev.Init())
			k.dev.KoboID = id
		},
		"after unpairing": func() {
			_, err := k.h.Unpair(k.v)
			k.must(err)
			k.night()
			_, err = k.h.Pair(k.v, "192.168.1.20", false)
			k.must(err)
			k.connect("http://192.168.1.20:28765/kobo/")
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
	}
	cases := map[string]again{}
	for _, how := range []string{"over USB", "over USB, twice", "after unpairing", "in the browser", "in the browser, at the second try",
		"in a browser that was closed too early", "in a browser that was slow to say so", "by hand", "by hand, at the second try",
		"by hand, by a Kobo that does not say at once which it is"} {
		cases[how] = again{how, func(*koboInUse) {}}
		cases[how+", after 40 days"] = again{how, func(k *koboInUse) { k.lieAround(40) }}
	}
	for _, how := range []string{"in the browser", "in a browser that was closed too early", "by hand"} {
		cases["first by hand, then "+how] = again{how, (*koboInUse).setUpByHand}
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			k := newKoboInUse(t)
			c.prior(k)
			before := map[string]int{}
			for id, b := range k.dev.Books {
				before[id] = b.Announced + b.Changed
			}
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
			for id, rev := range map[string]int{k.listed: 1, k.outdated: 2} {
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
			// The app still calls it by its serial number, if it ever knew that.
			var serial, title string
			k.must(k.h.S.DB.QueryRow(`SELECT serial, name FROM devices WHERE device_id = ?`, k.device()).Scan(&serial, &title))
			if want := koboName(k.v); name != "first by hand, then by hand" && (serial != k.v.Serial || title != want) {
				t.Errorf("the Kobo is called %q, serial number %q, want %q, %q", title, serial, want, k.v.Serial)
			}
			k.dev.Base = old
			if _, err := k.dev.Sync(); err == nil {
				t.Error("the address from before still works")
			}
		})
	}
}

// TestUnpairAfterByHand: a Kobo whose settings were changed by hand is no
// longer listed once the browser has unpaired it.
func TestUnpairAfterByHand(t *testing.T) {
	k := newKoboInUse(t)
	k.setUpByHand()
	plan, err := k.h.PlanBrowserUnpair(browserKobo(t, k.v), nil)
	k.must(err)
	k.must(k.h.FinishBrowserUnpair(plan.Volume.Serial, plan.RestoredFrom))
	if live := liveDevices(t, k.h); len(live) != 0 {
		t.Errorf("still paired: %v", live)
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
			for _, id := range []string{k.onIt, k.listed, k.outdated, k.reading} {
				if b := k.dev.Books[id]; b == nil || b.Removed {
					t.Errorf("a book is missing: %+v", b)
				} else if err := k.dev.Download(id); err != nil {
					t.Errorf("%s: %v", b.Title, err)
				}
			}
		})
	}
}
