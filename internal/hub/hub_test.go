package hub

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JonathanJiWu/ebook_sync/internal/kobosim"
	"github.com/JonathanJiWu/ebook_sync/internal/pairing"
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

func TestPairChecksFirmware(t *testing.T) {
	h := testHub(t, "http://127.0.0.1:1")
	v := testVolume(t, "5.2.10000")
	if _, err := h.Pair(v, "192.168.1.20", false); err == nil {
		t.Fatal("paired an unverified firmware without --force")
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
