package hub

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/gateway"
	"github.com/JonathanJiWu/ebook_sync/internal/pairing"
	"github.com/JonathanJiWu/ebook_sync/internal/store"
)

// An online hub cannot reach a Kobo plugged into the user's computer, so
// the app pairs it from the browser: the browser reads the Kobo's version
// and settings files, the hub checks them and works out the edit with the
// same code that pairs over USB (pairing.PlanPair and PlanUnpair), and the
// browser writes the result, reads it back and confirms it.

// BrowserKobo is a Kobo as the browser reads it: its .kobo/version file,
// its settings file and the size of its database.
type BrowserKobo struct {
	Version string `json:"version"`
	Conf    []byte `json:"conf"`
	DBSize  int64  `json:"db_size"`
}

// read returns which Kobo this is. If its settings were changed by hand, the
// hub learns its serial number only now. A Kobo that has told its ID is known by
// that: the line in these settings may be one that another Kobo got first.
func (h *Hub) read(k BrowserKobo) (*pairing.Volume, error) {
	v, err := pairing.ParseVersion([]byte(k.Version))
	if err != nil {
		return nil, err
	}
	if _, id := h.ConfStatus(k.Conf); id != "" {
		_, err = h.S.DB.Exec(`UPDATE devices SET serial = ?, name = ? WHERE device_id = ? AND serial = '' AND kobo_device_id IS NULL`, v.Serial, koboName(v), id)
	}
	return v, err
}

// errOffline means a browser pairing call reached a hub that is not online.
var errOffline = errors.New("pairing in the browser is for ebook_sync running online")

// pendingKey marks a device paired from the browser whose pairing the
// browser has not confirmed: the app does not list it until the browser
// does, or until the Kobo syncs with it.
func pendingKey(deviceID string) string { return "pending_pair:" + deviceID }

// ManualKey marks a device whose sync address was shown for typing into the
// Kobo's settings by hand.
func ManualKey(deviceID string) string { return "manual_pair:" + deviceID }

// BrowserPairPlan is what the browser writes on the Kobo to pair it.
type BrowserPairPlan struct {
	DeviceID string          `json:"device_id"`
	Volume   *pairing.Volume `json:"volume"`
	// Conf is the settings file to write, and BackupName the name of the
	// copy of the file as it was to keep next to it first (or that name
	// with -02, -03 ... if a file has it).
	Conf       []byte `json:"conf"`
	BackupName string `json:"backup_name"`
	Endpoint   string `json:"endpoint"`          // with the token hidden
	Previous   string `json:"previous_endpoint"` // with any token hidden
	// ServerBackup is the copy of the settings file the hub kept, from
	// its data folder.
	ServerBackup string   `json:"server_backup"`
	Warnings     []string `json:"warnings"`
}

// PlanBrowserPair registers a Kobo the browser read and returns how to
// point it at the hub. Like Pair, it refuses a file that is not a Kobo's
// or an edit that would change anything but api_endpoint, and it keeps a
// copy of the file before anything is written on the Kobo.
func (h *Hub) PlanBrowserPair(k BrowserKobo, force bool) (*BrowserPairPlan, error) {
	if h.Online == nil {
		return nil, errOffline
	}
	v, err := h.read(k)
	if err != nil {
		return nil, err
	}
	if k.DBSize <= 0 {
		return nil, errors.New("this Kobo does not look like one that has been set up (KoboReader.sqlite is missing or empty)")
	}
	out := &BrowserPairPlan{Volume: v, Warnings: []string{}}
	if !v.LibraTwo() {
		out.Warnings = append(out.Warnings, fmt.Sprintf("This Kobo (%s) has not been tested; only the Libra 2 has.", v.Model))
	}
	if v.FirmwareMajor() != 4 && !force {
		return nil, fmt.Errorf("%w: the Kobo's firmware %s has not been tested (only 4.x has)", ErrUnverifiedFirmware, v.Firmware)
	}
	now := time.Now().UTC()
	devID, token, err := gateway.NewDevice(h.S.DB, now, "Kobo "+v.Model)
	if err != nil {
		return nil, err
	}
	forget := func() { _, _ = h.S.DB.Exec(`DELETE FROM devices WHERE device_id = ?`, devID) }
	endpoint := h.Online.Origin + "/kobo/" + token
	updated, previous, err := pairing.PlanPair(k.Conf, endpoint)
	if err != nil {
		forget()
		return nil, err
	}
	saved, err := pairing.SaveBackup(filepath.Join(h.Dir, "backups", v.Serial), k.Conf, now)
	if err != nil {
		forget()
		return nil, fmt.Errorf("back up the settings file on the server: %w", err)
	}
	out.ServerBackup, _ = filepath.Rel(h.Dir, saved)
	out.DeviceID, out.Conf, out.BackupName = devID, updated, pairing.PairBackupName(now)
	out.Endpoint, out.Previous = RedactEndpoint(endpoint), RedactEndpoint(previous)
	_, err = h.S.DB.Exec(`UPDATE devices SET serial = ?, model = ?, firmware = ?, endpoint_url = ?, name = ? WHERE device_id = ?`,
		v.Serial, v.Model, v.Firmware, out.Endpoint, koboName(v), devID)
	if err == nil {
		err = store.KVSet(h.S.DB, pendingKey(devID), now.Format(time.RFC3339))
	}
	if err != nil {
		forget()
		return nil, err
	}
	return out, nil
}

// BrowserPairDone reports a pairing the browser finished.
type BrowserPairDone struct {
	DeviceID string   `json:"device_id"`
	Warnings []string `json:"warnings"`
}

// FinishBrowserPair records that the browser wrote and checked the settings
// file of PlanBrowserPair: it lists the device, retires the tokens of
// earlier pairings of the same Kobo, and adds the welcome book.
func (h *Hub) FinishBrowserPair(deviceID, backupName string) (*BrowserPairDone, error) {
	if h.Online == nil {
		return nil, errOffline
	}
	var serial string
	var revoked int
	err := h.S.DB.QueryRow(`SELECT serial, revoked FROM devices WHERE device_id = ?`, deviceID).Scan(&serial, &revoked)
	if errors.Is(err, sql.ErrNoRows) || err == nil && revoked != 0 {
		return nil, errors.New("this pairing was cancelled or replaced; pair the Kobo again")
	}
	if err != nil {
		return nil, err
	}
	if backupName != "" && !pairing.IsPairBackup(backupName) {
		return nil, fmt.Errorf("%q is not the name of a pairing backup", backupName)
	}
	// Re-pairing the same Kobo replaces its old token.
	if serial != "" {
		if err := h.endPairings(serial, deviceID); err != nil {
			return nil, err
		}
	}
	_, _ = h.S.DB.Exec(`DELETE FROM kv WHERE key = ?`, pendingKey(deviceID))
	var ep string
	_ = h.S.DB.QueryRow(`SELECT endpoint_url FROM devices WHERE device_id = ?`, deviceID).Scan(&ep)
	h.L.Event(deviceID, "", "usb_paired", "endpoint set to %s", ep)
	out := &BrowserPairDone{DeviceID: deviceID, Warnings: []string{}}
	if h.Config().WelcomeBook {
		if err := h.AddWelcomeBook(); err != nil {
			out.Warnings = append(out.Warnings, "Could not add the welcome book: "+err.Error())
		}
	}
	h.L.Changed()
	return out, nil
}

// CancelBrowserPair forgets a pairing the browser could not finish, after
// it put the Kobo's settings file back as it was. A device the Kobo has
// already synced with is kept.
func (h *Hub) CancelBrowserPair(deviceID string) error {
	if h.Online == nil {
		return errOffline
	}
	if store.KVGet(h.S.DB, pendingKey(deviceID)) == "" {
		return nil
	}
	_, err := h.S.DB.Exec(`DELETE FROM devices WHERE device_id = ? AND bound_at IS NULL`, deviceID)
	_, _ = h.S.DB.Exec(`DELETE FROM kv WHERE key = ?`, pendingKey(deviceID))
	return err
}

// ManualPair registers a Kobo whose settings file the user edits by hand,
// for browsers that cannot write to a Kobo, and returns the endpoint to
// type in, token included.
func (h *Hub) ManualPair() (deviceID, endpoint string, err error) {
	if h.Online == nil {
		return "", "", errOffline
	}
	devID, token, err := gateway.NewDevice(h.S.DB, time.Now().UTC(), "Kobo")
	if err != nil {
		return "", "", err
	}
	endpoint = h.Online.Origin + "/kobo/" + token
	_, err = h.S.DB.Exec(`UPDATE devices SET endpoint_url = ? WHERE device_id = ?`, RedactEndpoint(endpoint), devID)
	if err == nil {
		// Marked, so that the app lists only the newest of these that no
		// Kobo has synced with yet. Each still works: the person may have
		// typed any of them.
		err = store.KVSet(h.S.DB, ManualKey(devID), "1")
	}
	if err != nil {
		_, _ = h.S.DB.Exec(`DELETE FROM devices WHERE device_id = ?`, devID)
		return "", "", err
	}
	h.L.Event(devID, "", "manual_pairing", "address shown for editing the Kobo's settings by hand")
	h.L.Changed()
	return devID, endpoint, nil
}

// BackupFile is a pairing backup the browser found next to the settings
// file; Data is nil if it was not sent.
type BackupFile struct {
	Name string `json:"name"`
	Data []byte `json:"data"`
}

// Rename is a file the browser renames on the Kobo.
type Rename struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// BrowserUnpairPlan is what the browser writes on the Kobo to unpair it.
type BrowserUnpairPlan struct {
	Volume *pairing.Volume `json:"volume"`
	// Conf is the settings file to write. SaveAs is the name of the copy
	// of the file as it is now to keep next to it first (or that name with
	// -02, -03 ...), and Retire the pairing backups to rename once Conf is
	// written, so that the next pairing starts a new chain of backups.
	Conf   []byte   `json:"conf"`
	SaveAs string   `json:"save_as"`
	Retire []Rename `json:"retire"`
	// RestoredFrom is the backup the restored keys come from, by its name
	// once retired, or "" if there was none ebook_sync could use.
	RestoredFrom string `json:"restored_from"`
	Endpoint     string `json:"endpoint"` // api_endpoint once unpaired
	// DeviceID is the pairing that ends with this, if only the settings tell
	// which one it is: the hub does not know the serial number of its Kobo.
	// Warning says so if the settings do not tell that, either.
	DeviceID string `json:"device_id"`
	Warning  string `json:"warning"`
}

// PlanBrowserUnpair works out how to put back the keys pairing changed in
// a Kobo's settings file, from the oldest of its pairing backups, as Unpair
// does over USB.
func (h *Hub) PlanBrowserUnpair(k BrowserKobo, backups []BackupFile) (*BrowserUnpairPlan, error) {
	if h.Online == nil {
		return nil, errOffline
	}
	v, err := h.read(k)
	if err != nil {
		return nil, err
	}
	var found []BackupFile
	for _, b := range backups {
		if pairing.IsPairBackup(b.Name) {
			found = append(found, b)
		}
	}
	slices.SortFunc(found, func(a, b BackupFile) int {
		switch {
		case a.Name < b.Name:
			return -1
		case a.Name > b.Name:
			return 1
		}
		return 0
	})
	var oldest []byte
	if len(found) > 0 {
		oldest = found[0].Data
	}
	restored, used, err := pairing.PlanUnpair(k.Conf, oldest)
	if err != nil {
		return nil, err
	}
	out := &BrowserUnpairPlan{Volume: v, Conf: restored, SaveAs: pairing.UnpairBackupName(time.Now()), Retire: []Rename{}}
	for _, b := range found {
		out.Retire = append(out.Retire, Rename{From: b.Name, To: pairing.UsedBackupName(b.Name)})
	}
	if used {
		out.RestoredFrom = pairing.UsedBackupName(found[0].Name)
	}
	out.Endpoint, _ = pairing.GetKey(restored, pairing.Section, "api_endpoint")
	if _, id := h.ConfStatus(k.Conf); id != "" {
		var known, shared bool
		err = h.S.DB.QueryRow(`SELECT serial != '', EXISTS (SELECT 1 FROM events WHERE device_id = ?1 AND kind = 'foreign_device')
			FROM devices WHERE device_id = ?1`, id).Scan(&known, &shared)
		switch {
		case known:
		case shared: // once a second Kobo was refused there, this one can be either
			out.Warning = "Two Kobos had this line in their settings, and only one of them could sync. If it was this one, end its pairing here too, with “Forget this Kobo”."
		default:
			out.DeviceID = id
		}
	}
	return out, err
}

// FinishBrowserUnpair records that the browser unpaired the Kobo with this
// serial, and ends its pairings: those with the serial, and the one that
// PlanBrowserUnpair named.
func (h *Hub) FinishBrowserUnpair(serial, restoredFrom, deviceID string) error {
	if h.Online == nil {
		return errOffline
	}
	if v, err := pairing.ParseVersion([]byte(serial)); err != nil || v.Serial != serial {
		return fmt.Errorf("%q is not a Kobo serial number", serial)
	}
	if restoredFrom != "" && (len(restoredFrom) > 200 || !strings.HasPrefix(restoredFrom, pairing.ConfName+".ebsync-used-")) {
		return fmt.Errorf("%q is not the name of a used pairing backup", restoredFrom)
	}
	if err := h.endPairings(serial, ""); err != nil {
		return err
	}
	if err := gateway.RevokeDevice(h.S.DB, h.L.Now(), deviceID); err != nil {
		return err
	}
	if restoredFrom == "" {
		h.L.Event("", "", "usb_unpaired", "no backup was on the Kobo; set its endpoint back to %s", pairing.StoreEndpoint)
	} else {
		h.L.Event("", "", "usb_unpaired", "restored the Kobo's settings from %s", filepath.Base(restoredFrom))
	}
	h.L.Changed()
	return nil
}
