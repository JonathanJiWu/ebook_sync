package pairing

// Tests that pairing changes nothing on a Kobo but the one line it means to,
// and refuses, without writing anything, whatever it cannot do safely.

import (
	"bytes"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var testEndpoint = "http://192.168.1.23:28765/kobo/" + strings.Repeat("A", 43)

// realisticKobo is fakeKobo with more of what a Libra 2's USB volume holds.
func realisticKobo(t *testing.T) *Volume {
	t.Helper()
	v := fakeKobo(t)
	for name, data := range map[string]string{
		".kobo/affiliate.conf":                             "[General]\naffiliate=Kobo\n",
		".kobo/BookReader.sqlite":                          "SQLite format 3\x00 not really",
		".kobo/kepub/0a1b2c3d-0000-4000-8000-000000000001": "store book bytes",
		".kobo/Kobo/Kobo eReader.conf.bak":                 "a backup the user made",
		".kobo/fonts/MyFont.ttf":                           "font",
		".adds/nm/config":                                  "menu_item :main :Test :cmd_output :500:true\n",
		"books/Sideloaded.kepub.epub":                      "PK\x03\x04 book",
		"Digital Editions/manifest.xml":                    "<x/>",
	} {
		p := filepath.Join(v.Root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return v
}

// snapshot reads every file and folder under root.
func snapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	m := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			m[rel+"/"] = ""
			return nil
		}
		b, err := os.ReadFile(p)
		m[rel] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// changes lists what differs between two snapshots, one line per path.
func changes(before, after map[string]string) []string {
	var out []string
	for p, b := range before {
		if a, ok := after[p]; !ok {
			out = append(out, "removed "+p)
		} else if a != b {
			out = append(out, "changed "+p)
		}
	}
	for p := range after {
		if _, ok := before[p]; !ok {
			out = append(out, "added "+p)
		}
	}
	slices.Sort(out)
	return out
}

// TestPairTouchesOnlyTheConf takes the baseline, pairs and unpairs a Kobo
// volume and compares every file on it before and after each step.
func TestPairTouchesOnlyTheConf(t *testing.T) {
	v := realisticKobo(t)
	conf := filepath.ToSlash(filepath.Join(".kobo", "Kobo", "Kobo eReader.conf"))
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	start := snapshot(t, v.Root)

	if bl := TakeBaseline(v, t.TempDir(), now); bl.Error != "" {
		t.Fatal(bl.Error)
	}
	if got := changes(start, snapshot(t, v.Root)); len(got) != 0 {
		t.Fatalf("the read-only baseline changed the Kobo: %v", got)
	}

	if _, err := Pair(v, testEndpoint, t.TempDir(), now); err != nil {
		t.Fatal(err)
	}
	paired := snapshot(t, v.Root)
	backup := conf + ".ebsync-20261208T100000Z"
	if got, want := changes(start, paired), []string{"added " + backup, "changed " + conf}; !slices.Equal(got, want) {
		t.Fatalf("pairing changed %v, want only %v", got, want)
	}
	if paired[backup] != start[conf] {
		t.Fatal("the backup on the Kobo is not the original settings file")
	}
	if want := strings.Replace(start[conf], "api_endpoint=https://storeapi.kobo.com", "api_endpoint="+testEndpoint, 1); paired[conf] != want {
		t.Fatalf("pairing changed more than the api_endpoint line:\n%q", paired[conf])
	}

	from, err := Unpair(v, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if want := "Kobo eReader.conf.ebsync-used-20261208T100000Z"; filepath.Base(from) != want {
		t.Errorf("Unpair restored from %q, want %s", from, want)
	}
	end := snapshot(t, v.Root)
	used, saved := conf+".ebsync-used-20261208T100000Z", conf+".ebsync-unpair-20261208T110000Z"
	if got, want := changes(start, end), []string{"added " + saved, "added " + used}; !slices.Equal(got, want) {
		t.Fatalf("after unpairing, the Kobo differs from the start by %v, want only %v", got, want)
	}
	if end[conf] != start[conf] || end[used] != start[conf] || end[saved] != paired[conf] {
		t.Fatal("unpairing did not restore the settings file byte for byte, or its backups are wrong")
	}
}

// TestPairRefuses checks that pairing refuses a settings file or volume it
// cannot change safely, and a bad endpoint, without writing anything on the
// Kobo or on this computer.
func TestPairRefuses(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	type tc struct {
		setup    func(v *Volume) error
		endpoint string
	}
	writeConf := func(s string) func(v *Volume) error {
		return func(v *Volume) error { return os.WriteFile(v.ConfPath(), []byte(s), 0o644) }
	}
	cases := map[string]tc{
		"empty settings file":      {setup: writeConf("")},
		"binary settings file":     {setup: writeConf("[OneStoreServices]\napi_endpoint=x\n\x00\x01")},
		"no sections":              {setup: writeConf("api_endpoint=https://storeapi.kobo.com\n")},
		"huge settings file":       {setup: writeConf("[A]\n" + strings.Repeat("k=v\n", MaxConfBytes/4))},
		"open double quote":        {setup: writeConf("[A]\nk=\"open\n[OneStoreServices]\napi_endpoint=x\n")},
		"trailing backslash":       {setup: writeConf("[OneStoreServices]\\\napi_endpoint=x\n")},
		"backslash at the end":     {setup: writeConf("[OneStoreServices]\napi_endpoint=x\nk=v\\")},
		"lone carriage returns":    {setup: writeConf("[A]\rk=v\r[OneStoreServices]\rapi_endpoint=x\r")},
		"carriage return mid-line": {setup: writeConf("[OneStoreServices]\r\napi_endpoint=x\rk=v\r\n")},
		"no settings file":         {setup: func(v *Volume) error { return os.Remove(v.ConfPath()) }},
		"settings is a folder": {setup: func(v *Volume) error {
			if err := os.Remove(v.ConfPath()); err != nil {
				return err
			}
			return os.Mkdir(v.ConfPath(), 0o755)
		}},
		"no database":    {setup: func(v *Volume) error { return os.Remove(v.DBPath()) }},
		"empty database": {setup: func(v *Volume) error { return os.WriteFile(v.DBPath(), nil, 0o644) }},
	}
	for _, ep := range []string{
		"http://192.168.1.23:28765/kobo/a,b", "http://192.168.1.23:28765/kobo/a;b", "http://192.168.1.23:28765/kobo/a b",
		`http://192.168.1.23:28765/kobo/a"b`, `http://192.168.1.23:28765/kobo/a\b`, "http://192.168.1.23:28765/kobo/é",
		"http://192.168.1.23:28765/kobo/a\tb", "ftp://192.168.1.23/kobo/a", "http:///kobo/a", "",
	} {
		cases[fmt.Sprintf("endpoint %q", ep)] = tc{endpoint: ep}
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			v := realisticKobo(t)
			if c.setup != nil {
				if err := c.setup(v); err != nil {
					t.Fatal(err)
				}
			}
			ep := c.endpoint
			if c.setup != nil {
				ep = testEndpoint
			}
			before := snapshot(t, v.Root)
			laptop := filepath.Join(t.TempDir(), "backups")
			if _, err := Pair(v, ep, laptop, now); err == nil {
				t.Fatal("Pair did not refuse")
			}
			if got := changes(before, snapshot(t, v.Root)); len(got) != 0 {
				t.Fatalf("a refused pairing changed the Kobo: %v", got)
			}
			if _, err := os.Stat(laptop); c.setup == nil && !os.IsNotExist(err) {
				t.Fatalf("a refused pairing wrote a backup on this computer: %v", err)
			}
		})
	}
}

// TestUnpairRefuses checks that unpairing leaves a settings file it cannot
// change safely as it is.
func TestUnpairRefuses(t *testing.T) {
	v := realisticKobo(t)
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	if _, err := Pair(v, testEndpoint, t.TempDir(), now); err != nil {
		t.Fatal(err)
	}
	cur, _ := os.ReadFile(v.ConfPath())
	if err := os.WriteFile(v.ConfPath(), append(cur, "k=\"open\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, v.Root)
	if _, err := Unpair(v, now.Add(time.Hour)); err == nil {
		t.Fatal("Unpair did not refuse")
	}
	if got := changes(before, snapshot(t, v.Root)); len(got) != 0 {
		t.Fatalf("a refused unpairing changed the Kobo: %v", got)
	}
}

// TestPairWithByteOrderMark pairs a settings file saved by an editor that
// starts files with a UTF-8 byte order mark. Qt 5.2.1 does not skip one, so
// on the Kobo the first line is not a section header: here, the keys under
// it are not in [OneStoreServices]. Pairing adds the section at the end,
// which every version of QSettings reads, and unpairing takes the key out
// again.
func TestPairWithByteOrderMark(t *testing.T) {
	v := realisticKobo(t)
	orig := "\xef\xbb\xbf[OneStoreServices]\r\napi_endpoint=https://storeapi.kobo.com\r\n[PowerOptions]\r\nAutoOffMinutes=60\r\n"
	if err := os.WriteFile(v.ConfPath(), []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	if _, err := Pair(v, testEndpoint, t.TempDir(), now); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(v.ConfPath())
	if want := orig + "[OneStoreServices]\r\napi_endpoint=" + testEndpoint + "\r\n"; string(got) != want {
		t.Fatalf("paired file:\n%q\nwant\n%q", got, want)
	}
	if ep := qtRead(got)[Section+"/api_endpoint"]; ep != testEndpoint {
		t.Fatalf("on the Kobo api_endpoint reads %q", ep)
	}
	if _, err := Unpair(v, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, _ = os.ReadFile(v.ConfPath())
	if want := orig + "[OneStoreServices]\r\n"; string(got) != want {
		t.Fatalf("unpaired file:\n%q\nwant\n%q", got, want)
	}
	if !maps.Equal(qtRead(got), qtRead([]byte(orig))) {
		t.Fatalf("on the Kobo the unpaired file reads %q, the original %q", qtRead(got), qtRead([]byte(orig)))
	}
}

// TestUnpairWithUnreadableBackup falls back to the store's endpoint when
// the oldest backup is not a settings file ebook_sync can read safely.
func TestUnpairWithUnreadableBackup(t *testing.T) {
	v := realisticKobo(t)
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	if _, err := Pair(v, testEndpoint, t.TempDir(), now); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(Backups(v)[0], []byte("[OneStoreServices]\napi_endpoint=\"https://elsewhere\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	from, err := Unpair(v, now.Add(time.Hour))
	if err != nil || from != "" {
		t.Fatalf("Unpair: %q %v", from, err)
	}
	got, _ := os.ReadFile(v.ConfPath())
	if val, n := GetKey(got, Section, "api_endpoint"); val != StoreEndpoint || n != 1 {
		t.Fatalf("api_endpoint %q (%d lines)", val, n)
	}
}

func TestCheckConf(t *testing.T) {
	for conf, ok := range map[string]bool{
		stockConf:                     true,
		"[A]\nk=v":                    true,
		"[A]\nk=v\\\\\n":              true,
		"[A]\nk=\"a;b\"\n":            true,
		"[A]\nk=\"a\\\"b\"\n":         true,
		"[A]\nk=a\\;b\n":              true,
		"[A]\r\nk=v\r\n":              true,
		"[A]\nk%41=v\n":               true,
		"[A]\nk%U0041=v\n":            true,
		"[A]\nk%=v\n":                 true,
		"\xef\xbb\xbf[A]\nk=v\n[B]\n": true,
		"[A]\nOneStoreServices\\api_endpoint=x\n": true,
		"OneStoreServices\\other=x\n[A]\n":        true,
		"[A]\nk=\"open\n":                         false,
		"[A]\nk=\"a\\\"\n":                        false,
		"[A]\nk=v\\\n":                            false,
		"[A]\nk=v\\":                              false,
		"[A]\nk=v\r":                              false,
		"[A]\r\r\nk=v\n":                          false,
		"[A]\nk=v\rx=y\n":                         false,
		"[A]\n;k=v\n":                             false,
		"[A]\nk=v ;note\n":                        false,
		"[A] ;note\nk=v\n":                        false,
		";[A]\nk=v\n":                             false,
		"[A]\nk%zz=v\n":                           false,
		"[A%+41]\nk=v\n":                          false,
		"OneStoreServices\\api_endpoint=x\n[A]\n": false,
		"[A]\n[General]\nOneStoreServices%2Fimage_host=x\n":        false,
		"[general]\nOneStoreServices\\image_url_template=x\n[A]\n": false,
		"\xef\xbb\xbf[A]\nk=v\n":                                   false,
		"k=v\n":                                                    false,
		"":                                                         false,
		"[A]\nk=\x00\n":                                            false,
	} {
		if err := CheckConf([]byte(conf)); (err == nil) != ok {
			t.Errorf("CheckConf(%q) = %v, want ok %v", conf, err, ok)
		}
	}
}

// TestCheckEditCatches makes the edits pairing must never write and checks
// that the last check before writing refuses each of them.
func TestCheckEditCatches(t *testing.T) {
	before := []byte(stockConf)
	ep := testEndpoint
	set := map[string]*string{"api_endpoint": &ep}
	good := SetKeys(before, Section, set)
	if err := checkEdit(before, good, set); err != nil {
		t.Fatal(err)
	}
	other := "http://elsewhere"
	open := `"open`
	bad := map[string][]byte{
		"another key in the section":   bytes.Replace(good, []byte("account_page=https://"), []byte("account_page=http://"), 1),
		"a key in another section":     bytes.Replace(good, []byte("AutoOffMinutes=60"), []byte("AutoOffMinutes=0"), 1),
		"the key in another section":   bytes.Replace(good, []byte("[PowerOptions]\r\n"), []byte("[PowerOptions]\r\napi_endpoint=x\r\n"), 1),
		"a removed line":               bytes.Replace(good, []byte("Language=en\r\n"), nil, 1),
		"a removed blank line":         bytes.Replace(good, []byte("\r\n\r\n"), []byte("\r\n"), 1),
		"a new section":                append(slices.Clone(good), "[New]\r\nk=v\r\n"...),
		"a changed line end":           bytes.Replace(good, []byte("Language=en\r\n"), []byte("Language=en\n"), 1),
		"a renamed section":            bytes.Replace(good, []byte("[PowerOptions]"), []byte("[PowerOption]"), 1),
		"the header made a comment":    bytes.Replace(good, []byte("[OneStoreServices]"), []byte(";[OneStoreServices]"), 1),
		"a second section block":       append(slices.Clone(good), "[OneStoreServices]\r\napi_endpoint=x\r\n"...),
		"another value":                SetKeys(before, Section, map[string]*string{"api_endpoint": &other}),
		"a value QSettings reads on":   SetKeys(before, Section, map[string]*string{"api_endpoint": &open}),
		"the key deleted":              SetKeys(before, Section, map[string]*string{"api_endpoint": nil}),
		"an image key changed as well": SetKeys(good, Section, map[string]*string{"image_host": &other}),
	}
	for name, after := range bad {
		want := set
		if name == "a value QSettings reads on" {
			want = map[string]*string{"api_endpoint": &open}
		}
		if err := checkEdit(before, after, want); err == nil {
			t.Errorf("%s: the check let it through:\n%q", name, after)
		}
	}
}

// TestCheckCatchesReadingChanges makes an edit that leaves the other lines'
// bytes alone but changes how QSettings reads one of them, and checks that
// the last check before writing refuses it: after a comment, QSettings
// does not skip a line's leading spaces.
func TestCheckCatchesReadingChanges(t *testing.T) {
	before := []byte("[OneStoreServices] ;note\napi_endpoint=a\n  k=v\n")
	after := SetKeys(before, Section, map[string]*string{"api_endpoint": nil})
	if err := CheckOnlyKeysChanged(before, after, Section, []string{"api_endpoint"}); err == nil {
		t.Fatalf("the check let through %q", after)
	}
}

func TestOnKobo(t *testing.T) {
	v := fakeKobo(t)
	for p, want := range map[string]string{
		v.Root:                         v.Root,
		filepath.Join(v.Root, "books"): v.Root,
		filepath.Join(v.Root, "books", "new", "x"): v.Root,
		t.TempDir(): "",
	} {
		if got := OnKobo(p); got != want {
			t.Errorf("OnKobo(%s) = %q, want %q", p, got, want)
		}
	}
}
