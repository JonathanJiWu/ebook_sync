// Package pairing points a Kobo at the hub over USB (plan section 2.2,
// steps 3 to 5): it finds the KOBOeReader volume, reads .kobo/version,
// takes a read-only baseline of KoboReader.sqlite, backs up the conf file on
// the device and on the laptop, and sets [OneStoreServices] api_endpoint,
// leaving every other byte of the file untouched.
package pairing

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite" // read-only baseline of the device database
)

// Volume is a mounted Kobo.
type Volume struct {
	Root     string `json:"root"`
	Serial   string `json:"serial"`
	Firmware string `json:"firmware"`
	ModelID  string `json:"model_id"`
	Model    string `json:"model"`
}

// ConfPath is the conf file on a volume.
func (v *Volume) ConfPath() string {
	return filepath.Join(v.Root, ".kobo", "Kobo", "Kobo eReader.conf")
}

// DBPath is the device database on a volume.
func (v *Volume) DBPath() string { return filepath.Join(v.Root, ".kobo", "KoboReader.sqlite") }

// Model IDs from community references; only the Libra 2 is the tested target.
var models = map[string]string{
	"00000000-0000-0000-0000-000000000388": "Libra 2",
}

// LibraTwo reports whether the volume is the supported model.
func (v *Volume) LibraTwo() bool { return v.Model == "Libra 2" }

// FirmwareMajor returns the major firmware version (4 for 4.38.x).
func (v *Volume) FirmwareMajor() int {
	var m int
	fmt.Sscanf(v.Firmware, "%d", &m)
	return m
}

// Open reads a Kobo volume's .kobo/version file.
func Open(root string) (*Volume, error) {
	b, err := os.ReadFile(filepath.Join(root, ".kobo", "version"))
	if err != nil {
		return nil, fmt.Errorf("%s does not look like a Kobo (no .kobo/version): %w", root, err)
	}
	f := strings.Split(strings.TrimSpace(string(b)), ",")
	v := &Volume{Root: root, Serial: strings.TrimSpace(f[0])}
	if len(f) > 2 {
		v.Firmware = strings.TrimSpace(f[2])
	}
	if len(f) > 5 {
		v.ModelID = strings.TrimSpace(f[5])
	}
	v.Model = models[v.ModelID]
	if v.Model == "" {
		v.Model = "unknown model " + v.ModelID
	}
	if v.Serial == "" {
		return nil, errors.New("the Kobo's version file has no serial number")
	}
	return v, nil
}

// FindTimeout bounds how long FindVolumes waits for a drive to answer; a
// drive that is slower (a sleeping disk, a stale network mount) is skipped.
var FindTimeout = 4 * time.Second

// FindVolumes lists mounted Kobos, in drive or mount-point order.
func FindVolumes() []*Volume {
	return findIn(candidateRoots(), FindTimeout)
}

func findIn(roots []string, timeout time.Duration) []*Volume {
	type found struct {
		i int
		v *Volume
	}
	var uniq []string
	seen := map[string]bool{}
	for _, r := range roots {
		if !seen[r] {
			seen[r] = true
			uniq = append(uniq, r)
		}
	}
	// Each drive is read in its own goroutine, so one that hangs cannot
	// hold up the others; a goroutine still blocked at the deadline is left
	// to finish on its own.
	ch := make(chan found, len(uniq))
	for i, r := range uniq {
		go func() {
			v, err := Open(r)
			if err != nil {
				v = nil
			}
			ch <- found{i, v}
		}()
	}
	byIndex := make([]*Volume, len(uniq))
	deadline := time.After(timeout)
wait:
	for range uniq {
		select {
		case f := <-ch:
			byIndex[f.i] = f.v
		case <-deadline:
			break wait
		}
	}
	var out []*Volume
	for _, v := range byIndex {
		if v != nil {
			out = append(out, v)
		}
	}
	return out
}

// CleanRoot tidies a Kobo location typed by a person: it trims spaces and
// the quotes Windows' "Copy as path" adds, and on Windows turns a drive
// letter ("E", "E:") into the drive's root ("E:\"), since "E:" alone means
// the current folder on drive E.
func CleanRoot(s string) string { return cleanRoot(s, runtime.GOOS) }

func cleanRoot(s, goos string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	if goos == "windows" {
		letter := len(s) >= 1 && (s[0]|0x20) >= 'a' && (s[0]|0x20) <= 'z'
		if letter && (len(s) == 1 || (len(s) == 2 && s[1] == ':')) {
			return strings.ToUpper(s[:1]) + `:\`
		}
	}
	return s
}

// Baseline counts the books on the device from a read-only copy of its
// database (plan section 2.2 step 4). The device file is never written.
type Baseline struct {
	TakenAt         string `json:"taken_at"`
	StoreBooks      int    `json:"store_books"`
	SideloadedBooks int    `json:"sideloaded_books"`
	Error           string `json:"error,omitempty"`
}

// TakeBaseline copies KoboReader.sqlite into dir and counts its books.
func TakeBaseline(v *Volume, dir string, now time.Time) Baseline {
	bl := Baseline{TakenAt: now.UTC().Format(time.RFC3339)}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		bl.Error = err.Error()
		return bl
	}
	cp := filepath.Join(dir, "KoboReader-"+now.UTC().Format("20060102T150405Z")+".sqlite")
	if err := copyFile(v.DBPath(), cp); err != nil {
		bl.Error = "could not copy the device database: " + err.Error()
		return bl
	}
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(cp)+"?mode=ro")
	if err != nil {
		bl.Error = err.Error()
		return bl
	}
	defer db.Close()
	var total, side int
	if err := db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(ContentID LIKE 'file://%'), 0) FROM content WHERE ContentType = 6`).Scan(&total, &side); err != nil {
		bl.Error = "could not read the device database: " + err.Error()
		return bl
	}
	bl.StoreBooks, bl.SideloadedBooks = total-side, side
	return bl
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func writeSynced(path string, data []byte, perm os.FileMode) error {
	return writeFlags(path, data, perm, os.O_CREATE|os.O_WRONLY|os.O_TRUNC)
}

func writeFlags(path string, data []byte, perm os.FileMode, flags int) error {
	f, err := os.OpenFile(path, flags, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(path)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(path)
		return err
	}
	return f.Close()
}

// writeBackup writes data to base, or to base-2, base-3 ... if that name is
// taken: a backup is never overwritten. It returns the name used.
func writeBackup(base string, data []byte, perm os.FileMode) (string, error) {
	for i := 1; i < 100; i++ {
		p := base
		if i > 1 {
			p = fmt.Sprintf("%s-%02d", base, i)
		}
		err := writeFlags(p, data, perm, os.O_CREATE|os.O_WRONLY|os.O_EXCL)
		if !errors.Is(err, os.ErrExist) {
			return p, err
		}
	}
	return "", fmt.Errorf("too many backups named %s", filepath.Base(base))
}

// backupStamp names backups so that names sort by time.
func backupStamp(now time.Time) string { return now.UTC().Format("20060102T150405Z") }

// pairingBackup matches the backups Pair writes; Unpair renames the ones it
// has used to ".ebsync-used-..." and saves the paired file as
// ".ebsync-unpair-...", neither of which match.
var pairingBackup = regexp.MustCompile(`\.ebsync-[0-9]{8}T[0-9]{6}Z(-[0-9]{2})?$`)

// replaceFile writes data over path through a temporary file in the same
// directory, so a failed write never leaves a half-written conf.
func replaceFile(path string, data []byte) error {
	tmp := path + ".ebsync-tmp"
	if err := writeSynced(tmp, data, 0o644); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// PairResult describes a completed pairing write.
type PairResult struct {
	DeviceBackup string `json:"device_backup"`
	LaptopBackup string `json:"laptop_backup"`
	Previous     string `json:"previous_endpoint"`
}

// Pair backs up the conf (on the device and in backupDir) and points
// api_endpoint at endpoint. On any failure the original file is restored.
func Pair(v *Volume, endpoint, backupDir string, now time.Time) (*PairResult, error) {
	if u, err := url.Parse(endpoint); err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("bad endpoint %q", endpoint)
	}
	conf := v.ConfPath()
	orig, err := os.ReadFile(conf)
	if err != nil {
		return nil, fmt.Errorf("read the Kobo's settings file: %w", err)
	}
	stamp := backupStamp(now)
	res := &PairResult{}
	res.Previous, _ = GetKey(orig, Section, "api_endpoint")
	if res.DeviceBackup, err = writeBackup(conf+".ebsync-"+stamp, orig, 0o644); err != nil {
		return nil, fmt.Errorf("back up the settings file on the Kobo: %w", err)
	}
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		return nil, err
	}
	if res.LaptopBackup, err = writeBackup(filepath.Join(backupDir, "Kobo eReader.conf.ebsync-"+stamp), orig, 0o600); err != nil {
		return nil, fmt.Errorf("back up the settings file on this computer: %w", err)
	}
	updated := SetKeys(orig, Section, map[string]*string{"api_endpoint": &endpoint})
	if err := replaceFile(conf, updated); err != nil {
		_ = replaceFile(conf, orig)
		return nil, fmt.Errorf("write the Kobo's settings file: %w", err)
	}
	back, err := os.ReadFile(conf)
	if val, n := GetKey(back, Section, "api_endpoint"); err != nil || n != 1 || val != endpoint {
		_ = replaceFile(conf, orig)
		return nil, errors.New("the Kobo's settings file did not read back correctly; it was restored")
	}
	return res, nil
}

// Backups lists the pairing backups on the device taken since the last
// unpair, oldest first. The oldest is the state before the hub was paired;
// later ones are from pairing again.
func Backups(v *Volume) []string {
	m, _ := filepath.Glob(v.ConfPath() + ".ebsync-*")
	var out []string
	for _, p := range m {
		if pairingBackup.MatchString(p) {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// StoreEndpoint is the api_endpoint of stock firmware.
const StoreEndpoint = "https://storeapi.kobo.com"

// Unpair restores the keys the hub changed from the oldest backup (the
// state before the first pairing), leaving the rest of the file as it is,
// and retires the backups it has used. With no backup on the device (it was
// deleted), it sets api_endpoint back to StoreEndpoint and leaves the image
// keys for the store's next Initialization to rewrite. It returns the backup
// it restored from, or "".
func Unpair(v *Volume, now time.Time) (string, error) {
	cur, err := os.ReadFile(v.ConfPath())
	if err != nil {
		return "", err
	}
	backups := Backups(v)
	set := map[string]*string{}
	from := ""
	if len(backups) == 0 {
		ep := StoreEndpoint
		set["api_endpoint"] = &ep
	} else {
		from = backups[0]
		orig, err := os.ReadFile(from)
		if err != nil {
			return "", err
		}
		for _, k := range RestoreKeys {
			if val, n := GetKey(orig, Section, k); n > 0 {
				set[k] = &val
			} else {
				set[k] = nil
			}
		}
	}
	if _, err := writeBackup(v.ConfPath()+".ebsync-unpair-"+backupStamp(now), cur, 0o644); err != nil {
		return "", err
	}
	if err := replaceFile(v.ConfPath(), SetKeys(cur, Section, set)); err != nil {
		_ = replaceFile(v.ConfPath(), cur)
		return "", err
	}
	// The next pairing starts a new chain of backups.
	for _, b := range backups {
		dir, name := filepath.Split(b)
		_ = os.Rename(b, filepath.Join(dir, strings.Replace(name, ".ebsync-", ".ebsync-used-", 1)))
	}
	return from, nil
}

// LANAddresses lists this computer's private IPv4 addresses, the one with
// the default route first. EBSYNC_ADDRESS (IPv4 addresses separated by
// commas) replaces the detected list, for networks where detection picks
// the wrong one or finds none.
func LANAddresses() []string {
	var out []string
	if env := os.Getenv("EBSYNC_ADDRESS"); env != "" {
		for _, s := range strings.Split(env, ",") {
			if ip := net.ParseIP(strings.TrimSpace(s)); ip != nil && ip.To4() != nil && !contains(out, ip.String()) {
				out = append(out, ip.String())
			}
		}
		return out
	}
	if c, err := net.Dial("udp4", "192.0.2.1:9"); err == nil { // no packet is sent
		if a, ok := c.LocalAddr().(*net.UDPAddr); ok && a.IP.IsPrivate() {
			out = append(out, a.IP.String())
		}
		c.Close()
	}
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok || n.IP.To4() == nil || !n.IP.IsPrivate() {
				continue
			}
			s := n.IP.String()
			if !contains(out, s) {
				out = append(out, s)
			}
		}
	}
	return out
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}
