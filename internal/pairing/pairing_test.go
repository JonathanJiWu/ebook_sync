package pairing

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// stockConf is a Kobo's settings file with CRLF line ends, as an editor on
// Windows may save it: keeping a file's own line ends is the harder case.
// The Kobo itself writes LF (kobosim.StockConf, which the hub tests use).
const stockConf = "[ApplicationPreferences]\r\nLanguage=en\r\n\r\n[OneStoreServices]\r\naccount_page=https://secure.kobobooks.com/profile\r\n" +
	"api_endpoint=https://storeapi.kobo.com\r\nimage_host=//cdn.kobo.com/book-images/\r\n" +
	"image_url_template=https://cdn.kobo.com/book-images/{ImageId}/{Width}/{Height}/false/image.jpg\r\n\r\n[PowerOptions]\r\nAutoOffMinutes=60\r\n"

func fakeKobo(t *testing.T) *Volume {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".kobo", "Kobo"), 0o755); err != nil {
		t.Fatal(err)
	}
	version := "N418000000042,4.1.15,4.38.21908,4.1.15,4.1.15,00000000-0000-0000-0000-000000000388"
	if err := os.WriteFile(filepath.Join(root, ".kobo", "version"), []byte(version), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".kobo", "Kobo", "Kobo eReader.conf"), []byte(stockConf), 0o644); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(root, ".kobo", "KoboReader.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE content (ContentID TEXT PRIMARY KEY, ContentType TEXT, Title TEXT)`,
		`INSERT INTO content VALUES ('0a1b2c3d-0000-4000-8000-000000000001', '6', 'Store book'),
			('0a1b2c3d-0000-4000-8000-000000000002', '6', 'Store book 2'),
			('file:///mnt/onboard/a.kepub.epub', '6', 'Sideloaded'),
			('0a1b2c3d-0000-4000-8000-000000000001!OEBPS!ch1.xhtml', '9', 'Chapter')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	v, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestOpenVolume(t *testing.T) {
	v := fakeKobo(t)
	if v.Serial != "N418000000042" || v.Firmware != "4.38.21908" || !v.LibraTwo() || v.FirmwareMajor() != 4 {
		t.Fatalf("%+v", v)
	}
}

// TestBaselineReadsAnyMode: a database that was left in write-ahead mode is
// counted too, and a damaged one is no reason to stop. The Kobo stays as it
// was, and the copy that was read is gone.
func TestBaselineReadsAnyMode(t *testing.T) {
	v := fakeKobo(t)
	db, err := sql.Open("sqlite", v.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA journal_mode = WAL`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	temp := t.TempDir()
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, temp)
	}
	if bl := TakeBaseline(v, time.Now()); bl.Error != "" || bl.StoreBooks != 2 || bl.SideloadedBooks != 1 {
		t.Errorf("in write-ahead mode: %+v", bl)
	}
	if err := os.WriteFile(v.DBPath(), []byte("not a database"), 0o644); err != nil {
		t.Fatal(err)
	}
	if bl := TakeBaseline(v, time.Now()); bl.Error == "" {
		t.Errorf("a damaged database: %+v", bl)
	}
	if left, err := os.ReadDir(temp); err != nil || len(left) != 0 {
		t.Errorf("copies left: %v, %v", left, err)
	}
	if left, _ := filepath.Glob(v.DBPath() + "*"); len(left) != 1 {
		t.Errorf("files on the Kobo: %v", left)
	}
}

func TestPairAndUnpair(t *testing.T) {
	v := fakeKobo(t)
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	bl := TakeBaseline(v, now)
	if bl.Error != "" || bl.StoreBooks != 2 || bl.SideloadedBooks != 1 {
		t.Fatalf("baseline %+v", bl)
	}
	endpoint := "http://192.168.1.23:28765/kobo/" + strings.Repeat("A", 43)
	res, err := Pair(v, endpoint, t.TempDir(), now)
	if err != nil {
		t.Fatal(err)
	}
	if res.Previous != "https://storeapi.kobo.com" {
		t.Errorf("previous %q", res.Previous)
	}
	got, _ := os.ReadFile(v.ConfPath())
	want := strings.Replace(stockConf, "api_endpoint=https://storeapi.kobo.com", "api_endpoint="+endpoint, 1)
	if string(got) != want {
		t.Fatalf("conf changed more than api_endpoint:\n%q\nwant\n%q", got, want)
	}
	for _, p := range []string{res.DeviceBackup, res.LaptopBackup} {
		if b, err := os.ReadFile(p); err != nil || string(b) != stockConf {
			t.Fatalf("backup %s: %v", p, err)
		}
	}

	// Nickel writes the hub's Resources back into the conf (P10).
	hub := "http://192.168.1.23:28765/kobo/x/img/{ImageId}/{Width}/{Height}/{Quality}/{IsGreyscale}/image.jpg"
	cur, _ := os.ReadFile(v.ConfPath())
	cur = SetKeys(cur, Section, map[string]*string{"image_url_quality_template": &hub})
	if err := os.WriteFile(v.ConfPath(), cur, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Unpair(v, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, _ = os.ReadFile(v.ConfPath())
	if string(got) != stockConf {
		t.Fatalf("unpair did not restore the stock conf:\n%q", got)
	}
}

func TestPairAgainAndUnpair(t *testing.T) {
	v := fakeKobo(t)
	laptop := t.TempDir()
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	ep := func(c string) string { return "http://192.168.1.23:28765/kobo/" + strings.Repeat(c, 43) }
	// Two pairings within one second must not overwrite the first backup.
	if _, err := Pair(v, ep("A"), laptop, now); err != nil {
		t.Fatal(err)
	}
	res, err := Pair(v, ep("B"), laptop, now)
	if err != nil {
		t.Fatal(err)
	}
	if res.Previous != ep("A") || len(Backups(v)) != 2 {
		t.Fatalf("second pairing: previous %q, backups %v", res.Previous, Backups(v))
	}
	if laptops, _ := filepath.Glob(filepath.Join(laptop, "*")); len(laptops) != 2 {
		t.Errorf("laptop backups %v", laptops)
	}
	from, err := Unpair(v, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(v.ConfPath()); string(got) != stockConf {
		t.Fatalf("unpair after two pairings restored from %s:\n%q", from, got)
	}
	if len(Backups(v)) != 0 {
		t.Errorf("used backups still listed: %v", Backups(v))
	}

	// After an unpair, the user points the Kobo somewhere else; pairing and
	// unpairing again returns it there, not to the first original.
	other := "https://books.example.net/api/kobo/abc"
	cur, _ := os.ReadFile(v.ConfPath())
	if err := os.WriteFile(v.ConfPath(), SetKeys(cur, Section, map[string]*string{"api_endpoint": &other}), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Pair(v, ep("C"), laptop, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := Unpair(v, now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(v.ConfPath())
	if val, _ := GetKey(got, Section, "api_endpoint"); val != other {
		t.Errorf("api_endpoint %q, want %q", val, other)
	}

	// With the backups deleted, unpair falls back to the store's endpoint.
	if _, err := Pair(v, ep("D"), laptop, now.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	for _, b := range Backups(v) {
		os.Remove(b)
	}
	if from, err := Unpair(v, now.Add(4*time.Hour)); err != nil || from != "" {
		t.Fatalf("unpair without backups: %q %v", from, err)
	}
	got, _ = os.ReadFile(v.ConfPath())
	if val, n := GetKey(got, Section, "api_endpoint"); val != StoreEndpoint || n != 1 {
		t.Errorf("fallback api_endpoint %q", val)
	}
}

func TestSetKeys(t *testing.T) {
	v := "x"
	// Missing section: appended.
	if got := string(SetKeys([]byte("[A]\nk=1"), "S", map[string]*string{"api_endpoint": &v})); got != "[A]\nk=1\n[S]\napi_endpoint=x\n" {
		t.Errorf("%q", got)
	}
	// Duplicates collapse to one line; missing key goes after the header.
	in := "[S]\nother=1\napi_endpoint=a\napi_endpoint=b\n"
	if got := string(SetKeys([]byte(in), "S", map[string]*string{"api_endpoint": &v, "image_host": &v})); got != "[S]\nimage_host=x\nother=1\napi_endpoint=x\n" {
		t.Errorf("%q", got)
	}
	// Keys outside the section are not touched.
	in = "[T]\napi_endpoint=keep\n[S]\napi_endpoint=old\n"
	if got := string(SetKeys([]byte(in), "S", map[string]*string{"api_endpoint": nil})); got != "[T]\napi_endpoint=keep\n[S]\n" {
		t.Errorf("%q", got)
	}
	if val, n := GetKey([]byte(in), "S", "api_endpoint"); val != "old" || n != 1 {
		t.Errorf("GetKey %q %d", val, n)
	}
}
