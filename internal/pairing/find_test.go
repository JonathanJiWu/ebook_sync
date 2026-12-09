package pairing

import (
	"path/filepath"
	"testing"
	"time"
)

func TestFindIn(t *testing.T) {
	a, b := fakeKobo(t), fakeKobo(t)
	notKobo := t.TempDir()
	got := findIn([]string{notKobo, b.Root, filepath.Join(notKobo, "missing"), a.Root, b.Root}, time.Second)
	if len(got) != 2 || got[0].Root != b.Root || got[1].Root != a.Root {
		t.Fatalf("findIn = %+v; want the two Kobos once each, in the order given", got)
	}
	if got[0].Serial != "N418000000042" || got[0].Model != "Libra 2" || got[0].Firmware != "4.38.21908" {
		t.Errorf("volume = %+v", got[0])
	}
	if got := findIn(nil, time.Second); len(got) != 0 {
		t.Errorf("findIn(nil) = %v", got)
	}
}

func TestCleanRoot(t *testing.T) {
	for _, c := range []struct{ in, goos, want string }{
		{"E", "windows", `E:\`},
		{"e:", "windows", `E:\`},
		{` "E:\" `, "windows", `E:\`},
		{`E:\`, "windows", `E:\`},
		{`"D:\Kobo copy"`, "windows", `D:\Kobo copy`},
		{"/media/me/KOBOeReader ", "linux", "/media/me/KOBOeReader"},
		{"E:", "linux", "E:"},
		{`""`, "windows", ""},
		{"", "windows", ""},
	} {
		if got := cleanRoot(c.in, c.goos); got != c.want {
			t.Errorf("cleanRoot(%q, %s) = %q; want %q", c.in, c.goos, got, c.want)
		}
	}
}

func TestLANAddressesOverride(t *testing.T) {
	t.Setenv("EBSYNC_ADDRESS", " 192.168.7.20, bogus, 10.0.0.5,192.168.7.20, fe80::1")
	got := LANAddresses()
	if len(got) != 2 || got[0] != "192.168.7.20" || got[1] != "10.0.0.5" {
		t.Errorf("LANAddresses() = %v", got)
	}
}
