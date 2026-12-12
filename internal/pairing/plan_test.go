package pairing

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestParseVersion(t *testing.T) {
	v, err := ParseVersion([]byte("N418000000042,4.1.15,4.38.21908,4.1.15,4.1.15,00000000-0000-0000-0000-000000000388\n"))
	if err != nil || v.Serial != "N418000000042" || v.Firmware != "4.38.21908" || v.Model != "Libra 2" || !v.LibraTwo() || v.FirmwareMajor() != 4 || v.Root != "" {
		t.Errorf("a Libra 2's version file: %+v %v", v, err)
	}
	if v, err := ParseVersion([]byte("N418000000042")); err != nil || v.Serial != "N418000000042" || v.Firmware != "" || v.LibraTwo() {
		t.Errorf("a serial alone: %+v %v", v, err)
	}
	for _, bad := range []string{
		"", "\n", ",4.1.15,4.38.21908", "../x,4.1.15,4.38.21908", "N41..8,4.1.15", ".hidden,4.1.15", "N41 8,4.1.15",
		"N41/8,4.1.15", `N41\8,4.1.15`, "N418\x00,4.1.15", strings.Repeat("N", 65), strings.Repeat("N,", MaxVersionBytes),
	} {
		if v, err := ParseVersion([]byte(bad)); err == nil {
			t.Errorf("ParseVersion(%q) = %+v", bad, v)
		}
	}
}

func TestBackupNames(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.FixedZone("CET", 3600))
	name := PairBackupName(now)
	if name != "Kobo eReader.conf.ebsync-20261201T110000Z" || !IsPairBackup(name) || !IsPairBackup(name+"-02") {
		t.Errorf("pairing backup %q", name)
	}
	if used := UsedBackupName(name); used != "Kobo eReader.conf.ebsync-used-20261201T110000Z" || IsPairBackup(used) {
		t.Errorf("used backup %q", used)
	}
	if un := UnpairBackupName(now); un != "Kobo eReader.conf.ebsync-unpair-20261201T110000Z" || IsPairBackup(un) {
		t.Errorf("unpair copy %q", un)
	}
	for _, not := range []string{ConfName, "other.conf.ebsync-20261201T110000Z", name + ".txt", name + "-2", ConfName + ".ebsync-tmp", "../" + name} {
		if IsPairBackup(not) {
			t.Errorf("IsPairBackup(%q)", not)
		}
	}
}

func TestPlanPairAndUnpair(t *testing.T) {
	ep := "https://books.example.com/kobo/" + strings.Repeat("a", 43)
	updated, previous, err := PlanPair([]byte(stockConf), ep)
	if err != nil || previous != StoreEndpoint {
		t.Fatalf("PlanPair: %q %v", previous, err)
	}
	if want := strings.Replace(stockConf, "api_endpoint="+StoreEndpoint, "api_endpoint="+ep, 1); string(updated) != want {
		t.Errorf("PlanPair changed more than api_endpoint:\n%q", updated)
	}
	for _, bad := range []string{"javascript:alert(1)", "https://books.example.com/kobo/x\nimage_host=evil", "https://", "books.example.com/kobo/x"} {
		if _, _, err := PlanPair([]byte(stockConf), bad); err == nil {
			t.Errorf("PlanPair took the endpoint %q", bad)
		}
	}
	for _, bad := range []string{"", "hello\n", "[OneStoreServices]\n; a comment\napi_endpoint=x\n"} {
		if _, _, err := PlanPair([]byte(bad), ep); !errors.Is(err, ErrNotKoboConf) {
			t.Errorf("PlanPair of %q: %v", bad, err)
		}
	}

	restored, used, err := PlanUnpair(updated, []byte(stockConf))
	if err != nil || !used || string(restored) != stockConf {
		t.Errorf("PlanUnpair from the backup: %v %v\n%q", used, err, restored)
	}
	for name, oldest := range map[string][]byte{"no backup": nil, "an unreadable backup": []byte("garbage")} {
		restored, used, err := PlanUnpair(updated, oldest)
		if got, _ := GetKey(restored, Section, "api_endpoint"); err != nil || used || got != StoreEndpoint {
			t.Errorf("PlanUnpair with %s: %q %v %v", name, got, used, err)
		}
	}
	if _, _, err := PlanUnpair([]byte("garbage"), []byte(stockConf)); err == nil {
		t.Error("PlanUnpair edited a file that is not a Kobo's")
	}
}

func TestSaveBackup(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "backups", "N418000000042")
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	p1, err := SaveBackup(dir, []byte(stockConf), now)
	if err != nil || filepath.Base(p1) != PairBackupName(now) {
		t.Fatalf("SaveBackup: %q %v", p1, err)
	}
	// A second copy in the same second gets its own name.
	p2, err := SaveBackup(dir, []byte("second"), now)
	if err != nil || filepath.Base(p2) != PairBackupName(now)+"-02" {
		t.Fatalf("second SaveBackup: %q %v", p2, err)
	}
	if b, _ := os.ReadFile(p1); string(b) != stockConf {
		t.Errorf("the first copy changed: %q", b)
	}
	if runtime.GOOS != "windows" {
		for _, p := range []string{dir, p1} {
			fi, err := os.Stat(p)
			if err != nil || fi.Mode().Perm()&0o077 != 0 {
				t.Errorf("%s is readable by others: %v %v", p, fi.Mode(), err)
			}
		}
	}
}
