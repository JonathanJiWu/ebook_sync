// Package pairing points a Kobo at the hub over USB (plan section 2.2,
// steps 3 to 5): it finds the KOBOeReader volume, reads .kobo/version,
// takes a read-only baseline of KoboReader.sqlite, backs up the conf file on
// the device and on the laptop, and sets [OneStoreServices] api_endpoint,
// leaving every other byte of the file untouched.
//
// That conf file is the only file on the Kobo this package changes. Besides
// it, it only adds backups of it next to it, in .kobo/Kobo. It never writes
// the device database, the firmware or the files the firmware installs
// itself (such as .kobo/KoboRoot.tgz), and it refuses to edit a conf file
// that does not look like a Kobo's.
package pairing

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/store"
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

// Model IDs from community references. ebook_sync is made for the Libra 2.
var models = map[string]string{
	"00000000-0000-0000-0000-000000000388": "Libra 2",
}

// LibraTwo reports whether the volume is the model that ebook_sync is made for.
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
	v, err := ParseVersion(b)
	if err != nil {
		return nil, err
	}
	v.Root = root
	return v, nil
}

// MaxVersionBytes bounds a .kobo/version file; a Kobo's is one short line.
const MaxVersionBytes = 4096

// ParseVersion reads the contents of a Kobo's .kobo/version file: its
// serial number, firmware version and model, separated by commas. The
// volume it returns has no Root.
func ParseVersion(b []byte) (*Volume, error) {
	if len(b) > MaxVersionBytes || bytes.IndexByte(b, 0) >= 0 {
		return nil, errors.New("the Kobo's version file does not look like one")
	}
	f := strings.Split(strings.TrimSpace(string(b)), ",")
	v := &Volume{Serial: strings.TrimSpace(f[0])}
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
	// The serial names the folder its backups are kept in.
	if !serialRE.MatchString(v.Serial) || strings.Contains(v.Serial, "..") {
		return nil, fmt.Errorf("the Kobo's serial number %q is not one ebook_sync can use", v.Serial)
	}
	return v, nil
}

var serialRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// OnKobo returns the root of the Kobo that holds path, or "" if path is not
// on a Kobo (no folder from it up to its drive holds .kobo/version). The
// folder itself need not exist yet.
func OnKobo(path string) string {
	p, err := filepath.Abs(path)
	if err != nil {
		return ""
	}
	for {
		if fi, err := os.Stat(filepath.Join(p, ".kobo", "version")); err == nil && fi.Mode().IsRegular() {
			return p
		}
		up := filepath.Dir(p)
		if up == p {
			return ""
		}
		p = up
	}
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

// TakeBaseline counts the books in KoboReader.sqlite. It reads a copy, and
// deletes it: the file also tells what its owner reads and writes, and holds
// the keys to the Kobo account.
func TakeBaseline(v *Volume, now time.Time) Baseline {
	bl := Baseline{TakenAt: now.UTC().Format(time.RFC3339)}
	dir, err := os.MkdirTemp("", "ebsync-kobo-")
	if err != nil {
		bl.Error = err.Error()
		return bl
	}
	defer os.RemoveAll(dir)
	cp := filepath.Join(dir, "KoboReader.sqlite")
	if err := copyFile(v.DBPath(), cp); err != nil {
		bl.Error = "could not copy the device database: " + err.Error()
		return bl
	}
	db, err := sql.Open("sqlite", store.FileURI(cp)+"?mode=ro&immutable=1")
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

// sameAs reads path back and fails unless it holds exactly want.
func sameAs(path string, want []byte) error {
	got, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !bytes.Equal(got, want) {
		return fmt.Errorf("%s did not read back as written", filepath.Base(path))
	}
	return nil
}

// MaxConfBytes is the largest settings file pairing edits. A Kobo's is a
// few kilobytes; a much larger file is not one pairing should touch.
const MaxConfBytes = 1 << 20

// ErrNotKoboConf means the settings file does not look like a Kobo's, so
// ebook_sync leaves it alone.
var ErrNotKoboConf = errors.New("the Kobo's settings file does not look like one ebook_sync can safely change")

// CheckConf fails for a settings file that pairing must not edit: empty,
// too large, binary, or without any [section]; with a line that QSettings,
// which reads the file on the Kobo, would not read as one line, or that it
// may read otherwise than parseLines does; with a comment; or setting one of
// the keys pairing changes outside its section, where which of the two
// QSettings uses depends on the order the Kobo reads its settings in. The
// Kobo never writes such a file itself: QSettings writes no comments, and
// writes each key once, in its section.
func CheckConf(conf []byte) error {
	switch {
	case len(conf) == 0:
		return fmt.Errorf("%w: it is empty", ErrNotKoboConf)
	case len(conf) > MaxConfBytes:
		return fmt.Errorf("%w: it is %d bytes, much larger than a Kobo's", ErrNotKoboConf, len(conf))
	case bytes.IndexByte(conf, 0) >= 0:
		return fmt.Errorf("%w: it holds binary data", ErrNotKoboConf)
	}
	headers := false
	general := true // the keys before the first header are [General]'s
	for i, ln := range parseLines(conf) {
		if cr := bytes.Count(ln.raw, []byte("\r")); cr > 1 || cr == 1 && !bytes.HasSuffix(ln.raw, []byte("\r\n")) {
			return fmt.Errorf("%w: line %d has a carriage return that does not end it", ErrNotKoboConf, i+1)
		}
		if ln.more {
			return fmt.Errorf("%w: line %d runs on into the next one (it leaves a double quote open or ends in a backslash)", ErrNotKoboConf, i+1)
		}
		if ln.comment {
			return fmt.Errorf("%w: line %d has a comment (a ; outside double quotes), which the Kobo never writes", ErrNotKoboConf, i+1)
		}
		if ln.odd {
			return fmt.Errorf("%w: line %d has a name with a %% that is not followed by a character code", ErrNotKoboConf, i+1)
		}
		if ln.header {
			general = ln.general
			headers = true
		}
		if k, ok := strings.CutPrefix(ln.key, Section+"/"); ok && general && ln.hasKey && slices.Contains(RestoreKeys, k) {
			return fmt.Errorf("%w: line %d sets %s outside its [%s] section", ErrNotKoboConf, i+1, k, Section)
		}
	}
	if !headers {
		return fmt.Errorf("%w: it has no [sections]", ErrNotKoboConf)
	}
	return nil
}

// checkEndpoint fails unless endpoint is an http(s) URL that QSettings
// reads back as the same text: plain ASCII without spaces, and without the
// characters its INI format gives a meaning (; , " and \).
func checkEndpoint(endpoint string) error {
	u, err := url.Parse(endpoint)
	special := func(r rune) bool { return r <= ' ' || r >= 0x7f || strings.ContainsRune(`;,"\`, r) }
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || strings.ContainsFunc(endpoint, special) {
		return fmt.Errorf("bad endpoint %q", endpoint)
	}
	return nil
}

// checkEdit is the last check before ebook_sync writes a Kobo's settings
// file: before and after must both pass CheckConf (so that they read here as
// they read on the Kobo), and after must differ from before only in the
// keys of set and hold each of them as set.
func checkEdit(before, after []byte, set map[string]*string) error {
	keys := slices.Sorted(maps.Keys(set))
	err := CheckConf(before)
	if err == nil {
		err = CheckOnlyKeysChanged(before, after, Section, keys)
	}
	if err == nil {
		err = CheckConf(after)
	}
	for _, k := range keys {
		if err != nil {
			break
		}
		if v, n := GetKey(after, Section, k); set[k] == nil && n != 0 || set[k] != nil && (n != 1 || v != *set[k]) {
			err = fmt.Errorf("the edit would not set %s as intended", k)
		}
	}
	if err != nil {
		return fmt.Errorf("ebook_sync stopped before changing anything on the Kobo: %w", err)
	}
	return nil
}

// checkVolume fails unless the volume has what every Kobo that has been set
// up has: its settings file and its database.
func checkVolume(v *Volume) error {
	for _, p := range []string{v.ConfPath(), v.DBPath()} {
		fi, err := os.Stat(p)
		if err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 {
			return fmt.Errorf("%s does not look like a Kobo that has been set up (%s is missing or empty)", v.Root, filepath.Base(p))
		}
	}
	return nil
}

// PairResult describes a completed pairing write.
type PairResult struct {
	DeviceBackup string `json:"device_backup"`
	LaptopBackup string `json:"laptop_backup"`
	Previous     string `json:"previous_endpoint"`
}

// ConfName is the name of the Kobo's settings file, in .kobo/Kobo.
const ConfName = "Kobo eReader.conf"

// PairBackupName is the name of the backup Pair keeps of the settings file,
// next to it on the Kobo and in the backup folder.
func PairBackupName(now time.Time) string { return ConfName + ".ebsync-" + backupStamp(now) }

// UnpairBackupName is the name of the copy Unpair keeps of the paired file.
func UnpairBackupName(now time.Time) string { return ConfName + ".ebsync-unpair-" + backupStamp(now) }

// IsPairBackup reports whether name is that of a backup Pair wrote that
// Unpair has not used yet.
func IsPairBackup(name string) bool {
	return strings.HasPrefix(name, ConfName+".") && pairingBackup.MatchString(name)
}

// UsedBackupName is what Unpair renames a pairing backup it has used to.
func UsedBackupName(name string) string { return strings.Replace(name, ".ebsync-", ".ebsync-used-", 1) }

// PlanPair checks a Kobo's settings file and returns it with api_endpoint
// set to endpoint, and the endpoint it had. Pair writes what it returns; a
// pairing done in the browser writes it too, so both pass the same checks:
// the file is a Kobo's, and the edit changes that one line and nothing else.
func PlanPair(orig []byte, endpoint string) (updated []byte, previous string, err error) {
	if err := checkEndpoint(endpoint); err != nil {
		return nil, "", err
	}
	if err := CheckConf(orig); err != nil {
		return nil, "", err
	}
	set := map[string]*string{"api_endpoint": &endpoint}
	updated = SetKeys(orig, Section, set)
	if err := checkEdit(orig, updated, set); err != nil {
		return nil, "", err
	}
	previous, _ = GetKey(orig, Section, "api_endpoint")
	return updated, previous, nil
}

// SaveBackup keeps a copy of a Kobo's settings file in dir, under a name
// no other backup has, and checks that it reads back as written. It
// returns the copy's path.
func SaveBackup(dir string, orig []byte, now time.Time) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	p, err := writeBackup(filepath.Join(dir, PairBackupName(now)), orig, 0o600)
	if err == nil {
		err = sameAs(p, orig)
	}
	return p, err
}

// Pair backs up the conf (in backupDir and on the device) and points
// api_endpoint at endpoint. Before writing anything on the Kobo it checks
// that the file is a Kobo's and that the edit changes only that one line;
// it verifies the backup and the edited file byte for byte, and on any
// failure it puts the original file back.
func Pair(v *Volume, endpoint, backupDir string, now time.Time) (*PairResult, error) {
	if err := checkEndpoint(endpoint); err != nil {
		return nil, err
	}
	if err := checkVolume(v); err != nil {
		return nil, err
	}
	conf := v.ConfPath()
	orig, err := os.ReadFile(conf)
	if err != nil {
		return nil, fmt.Errorf("read the Kobo's settings file: %w", err)
	}
	updated, previous, err := PlanPair(orig, endpoint)
	if err != nil {
		return nil, err
	}
	res := &PairResult{Previous: previous}
	// The backup on this computer comes first: if it fails, nothing has
	// been written on the Kobo.
	if res.LaptopBackup, err = SaveBackup(backupDir, orig, now); err != nil {
		return nil, fmt.Errorf("back up the settings file on this computer: %w", err)
	}
	if res.DeviceBackup, err = writeBackup(filepath.Join(filepath.Dir(conf), PairBackupName(now)), orig, 0o644); err == nil {
		if err = sameAs(res.DeviceBackup, orig); err != nil {
			os.Remove(res.DeviceBackup)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("back up the settings file on the Kobo: %w", err)
	}
	if err := replaceFile(conf, updated); err != nil {
		return nil, restore(conf, orig, res.DeviceBackup, fmt.Errorf("write the Kobo's settings file: %w", err))
	}
	if err := sameAs(conf, updated); err != nil {
		return nil, restore(conf, orig, res.DeviceBackup, err)
	}
	return res, nil
}

// restore puts the original settings file back after a failed edit and
// says whether that worked.
func restore(conf string, orig []byte, backup string, cause error) error {
	if err := replaceFile(conf, orig); err == nil && sameAs(conf, orig) == nil {
		return fmt.Errorf("%w; the Kobo's settings file was put back as it was", cause)
	}
	return fmt.Errorf("%w; putting the Kobo's settings file back also failed: copy %s over %s", cause, filepath.Base(backup), filepath.Base(conf))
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
// and retires the backups it has used. With no usable backup on the device
// (it was deleted, or is not a settings file ebook_sync can read safely), it
// sets api_endpoint back to StoreEndpoint and leaves the image keys for the
// store's next Initialization to rewrite. It returns the backup it restored
// from, by the name it has once retired, or "".
func Unpair(v *Volume, now time.Time) (string, error) {
	cur, err := os.ReadFile(v.ConfPath())
	if err != nil {
		return "", err
	}
	if err := CheckConf(cur); err != nil {
		return "", err
	}
	backups := Backups(v)
	var oldest []byte
	if len(backups) > 0 {
		if oldest, err = os.ReadFile(backups[0]); err != nil {
			return "", err
		}
	}
	restored, used, err := PlanUnpair(cur, oldest)
	if err != nil {
		return "", err
	}
	from := ""
	if used {
		from = backups[0]
	}
	saved, err := writeBackup(filepath.Join(filepath.Dir(v.ConfPath()), UnpairBackupName(now)), cur, 0o644)
	if err == nil {
		if err = sameAs(saved, cur); err != nil {
			os.Remove(saved)
		}
	}
	if err != nil {
		return "", fmt.Errorf("back up the settings file on the Kobo: %w", err)
	}
	if err := replaceFile(v.ConfPath(), restored); err != nil {
		return "", restore(v.ConfPath(), cur, saved, fmt.Errorf("write the Kobo's settings file: %w", err))
	}
	if err := sameAs(v.ConfPath(), restored); err != nil {
		return "", restore(v.ConfPath(), cur, saved, err)
	}
	// The next pairing starts a new chain of backups.
	for _, b := range backups {
		dir, name := filepath.Split(b)
		used := filepath.Join(dir, UsedBackupName(name))
		if os.Rename(b, used) == nil && b == from {
			from = used
		}
	}
	return from, nil
}

// PlanUnpair checks a Kobo's settings file and returns it with the keys
// pairing changed set back as oldest has them: oldest is the oldest pairing
// backup (the file before the hub was first paired), or nil if there is
// none. If oldest is not a settings file ebook_sync can read safely, it
// sets api_endpoint back to StoreEndpoint and leaves the image keys for the
// store's next Initialization to rewrite. used tells whether oldest was.
// Unpair writes what it returns; an unpairing done in the browser writes it
// too.
func PlanUnpair(cur, oldest []byte) (restored []byte, used bool, err error) {
	if err := CheckConf(cur); err != nil {
		return nil, false, err
	}
	set := map[string]*string{}
	if oldest != nil && CheckConf(oldest) == nil {
		used = true
		for _, k := range RestoreKeys {
			if val, n := GetKey(oldest, Section, k); n > 0 {
				set[k] = &val
			} else {
				set[k] = nil
			}
		}
	}
	if !used {
		ep := StoreEndpoint
		set["api_endpoint"] = &ep
	}
	restored = SetKeys(cur, Section, set)
	if err := checkEdit(cur, restored, set); err != nil {
		return nil, false, err
	}
	return restored, used, nil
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
