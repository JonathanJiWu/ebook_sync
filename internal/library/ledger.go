package library

import (
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/JonathanJiWu/ebook_sync/internal/store"
)

// Envelope kinds of the hub part of a sync batch.
const (
	EnvNew      = "new"      // NewEntitlement
	EnvContent  = "content"  // ChangedEntitlement with a new download URL (U2)
	EnvMetadata = "metadata" // ChangedEntitlement, same URL
	EnvRemove   = "remove"   // ChangedEntitlement with IsRemoved
)

// LedgerEnvelope records one hub change sent to a device in a sync batch.
type LedgerEnvelope struct {
	BookID      string `json:"book_id"`
	Kind        string `json:"kind"`
	Rev         int    `json:"rev,omitempty"`
	ContentRev  int    `json:"content_rev,omitempty"`
	MetadataRev int    `json:"metadata_rev,omitempty"`
}

// ApplyEnvelope advances a device's ledger for one acknowledged envelope.
// The device's own removal (removed_on_kobo) is never overwritten.
func ApplyEnvelope(q store.Queryer, deviceID string, e LedgerEnvelope, at string) error {
	if e.Kind == EnvRemove {
		_, err := q.Exec(`UPDATE device_books SET state = 'removed', removed_at = ? WHERE device_id = ? AND book_id = ? AND state = 'acked'`,
			at, deviceID, e.BookID)
		return err
	}
	_, err := q.Exec(`INSERT INTO device_books(device_id, book_id, state, delivered_rev, delivered_content_rev, delivered_metadata_rev, first_announced_at, acked_at)
		VALUES (?, ?, 'acked', ?, ?, ?, ?, ?)
		ON CONFLICT(device_id, book_id) DO UPDATE SET state = 'acked', delivered_rev = excluded.delivered_rev,
			delivered_content_rev = excluded.delivered_content_rev, delivered_metadata_rev = excluded.delivered_metadata_rev,
			acked_at = excluded.acked_at, removed_at = NULL,
			first_announced_at = COALESCE(device_books.first_announced_at, excluded.first_announced_at)
		WHERE device_books.state != 'removed_on_kobo'`,
		deviceID, e.BookID, e.Rev, e.ContentRev, e.MetadataRev, at, at)
	return err
}

// AckBatch applies every envelope of an unacknowledged batch. It returns
// false if the batch is unknown, already acknowledged or discarded.
func AckBatch(q store.Queryer, deviceID, batchID, at string) (bool, error) {
	var raw string
	err := q.QueryRow(`SELECT envelopes_json FROM sync_batches WHERE batch_id = ? AND device_id = ? AND acked_at IS NULL AND discarded = 0`,
		batchID, deviceID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var envs []LedgerEnvelope
	if err := json.Unmarshal([]byte(raw), &envs); err != nil {
		return false, err
	}
	for _, e := range envs {
		if err := ApplyEnvelope(q, deviceID, e, at); err != nil {
			return false, err
		}
	}
	_, err = q.Exec(`UPDATE sync_batches SET acked_at = ? WHERE batch_id = ?`, at, batchID)
	return err == nil, err
}

// ImplicitAck applies the newest unacknowledged envelope for a book: a
// download or a state PUT proves the device has the entitlement (plan 5.6).
func ImplicitAck(q store.Queryer, deviceID, bookID, at string) (bool, error) {
	rows, err := q.Query(`SELECT envelopes_json FROM sync_batches WHERE device_id = ? AND acked_at IS NULL AND discarded = 0 ORDER BY seq DESC`, deviceID)
	if err != nil {
		return false, err
	}
	var found *LedgerEnvelope
	for rows.Next() && found == nil {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			rows.Close()
			return false, err
		}
		var envs []LedgerEnvelope
		if json.Unmarshal([]byte(raw), &envs) != nil {
			continue
		}
		for i := range envs {
			if envs[i].BookID == bookID && envs[i].Kind != EnvRemove {
				found = &envs[i]
				break
			}
		}
	}
	rows.Close()
	if found == nil {
		return false, nil
	}
	return true, ApplyEnvelope(q, deviceID, *found, at)
}

// RemovedOnKobo records that the user removed a book on the device (CR6).
func RemovedOnKobo(q store.Queryer, deviceID, bookID, at string) error {
	_, err := q.Exec(`INSERT INTO device_books(device_id, book_id, state, removed_at) VALUES (?, ?, 'removed_on_kobo', ?)
		ON CONFLICT(device_id, book_id) DO UPDATE SET state = 'removed_on_kobo', removed_at = excluded.removed_at`, deviceID, bookID, at)
	return err
}

// ResetLedger forgets what a reset or signed-out device held, so every book
// is delivered again. The user's own removals and exclusions are kept, and so
// are the books that have to leave the device: it may hold them after all.
func ResetLedger(q store.Queryer, deviceID string) error {
	if _, err := q.Exec(`DELETE FROM device_books WHERE device_id = ? AND state != 'removed_on_kobo' AND excluded = 0
		AND book_id IN (SELECT book_id FROM books WHERE status = 'active')`, deviceID); err != nil {
		return err
	}
	_, err := q.Exec(`UPDATE sync_batches SET discarded = 1 WHERE device_id = ? AND acked_at IS NULL`, deviceID)
	return err
}

// SameKobo picks, for device ?1, the other pairings of its Kobo: those with
// its serial number. Nobody knows that of a Kobo whose settings were changed by
// hand. There, the ID counts that a Kobo gives itself in its requests.
const SameKobo = `EXISTS (SELECT 1 FROM devices d WHERE d.device_id = ?1 AND d.device_id != devices.device_id
	AND CASE WHEN d.serial != '' AND devices.serial != '' THEN d.serial = devices.serial
		ELSE d.kobo_device_id = devices.kobo_device_id END)`

// EndPairings ends the pairings that a condition on ?1 picks: their tokens stop
// working. A Kobo that is paired again goes on where the last one ended (see
// TakeOver), unless CleanUp has deleted it. The time until then counts from now
// and not from when the Kobo last called: it may have been away for months.
func EndPairings(q store.Queryer, which, arg, at string) error {
	_, err := q.Exec(`UPDATE devices SET revoked = 1, last_contact_at = ?2 WHERE revoked = 0 AND `+which, arg, at)
	return err
}

// TakeOver ends the earlier pairings of a device's Kobo, and has the device go
// on where the last of them ended: what is on the Kobo, what the user removed
// there and what is being read do not change with its address. Once the device
// has synced, or knows what is on the Kobo, it only ends the others.
func TakeOver(q store.Queryer, deviceID, at string) error {
	const records = `EXISTS (SELECT 1 FROM device_books b WHERE b.device_id = devices.device_id)`
	var last string
	err := q.QueryRow(`SELECT device_id FROM devices WHERE `+SameKobo+` AND (last_sync_at IS NOT NULL OR `+records+`)
		AND NOT EXISTS (SELECT 1 FROM devices WHERE device_id = ?1 AND last_sync_at IS NOT NULL)
		AND NOT EXISTS (SELECT 1 FROM device_books WHERE device_id = ?1 AND state = 'acked')
		ORDER BY `+records+` DESC, MAX(created_at, COALESCE(bound_at, ''), COALESCE(last_sync_at, '')) DESC, rowid DESC LIMIT 1`, deviceID).Scan(&last)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if last != "" {
		for _, change := range []string{
			`UPDATE devices SET (serial, name) = (SELECT serial, name FROM devices WHERE device_id = ?2) WHERE device_id = ?1 AND serial = ''`,
			// What the user, or the Kobo, has done with a book since it has the
			// new address counts. But a book that is on the Kobo is still there
			// when the user has only chosen what to do with it.
			`UPDATE device_books SET excluded = n.excluded FROM device_books n WHERE n.device_id = ?1 AND n.state = 'removed'
				AND n.book_id = device_books.book_id AND device_books.device_id = ?2 AND device_books.state = 'acked'`,
			`DELETE FROM device_books WHERE device_id = ?1 AND state = 'removed'
				AND book_id IN (SELECT book_id FROM device_books WHERE device_id = ?2 AND state = 'acked')`,
			`DELETE FROM device_books WHERE device_id = ?2 AND book_id IN (SELECT book_id FROM device_books WHERE device_id = ?1)`,
			`UPDATE device_books SET device_id = ?1 WHERE device_id = ?2`,
			`DELETE FROM reading_states WHERE device_id = ?2 AND book_id IN (SELECT book_id FROM reading_states WHERE device_id = ?1)`,
			`UPDATE reading_states SET device_id = ?1 WHERE device_id = ?2`,
			// A file that the Kobo has not downloaded yet has to be announced
			// again: the address that it knows for it is one of the old pairing.
			`UPDATE device_books SET delivered_content_rev = COALESCE(downloaded_content_rev, 0),
				download_state = 'none', download_content_rev = NULL, download_ranges = '[]', interrupted_count = 0
				WHERE device_id = ?1 AND state = 'acked' AND downloaded_content_rev IS NOT delivered_content_rev`,
		} {
			if _, err := q.Exec(change, deviceID, last); err != nil {
				return err
			}
		}
	}
	return EndPairings(q, SameKobo, deviceID, at)
}

// LedgerEmpty reports whether a device holds nothing from the hub.
func LedgerEmpty(q store.Queryer, deviceID string) bool {
	var n int
	_ = q.QueryRow(`SELECT COUNT(*) FROM device_books WHERE device_id = ? AND state = 'acked'`, deviceID).Scan(&n)
	return n == 0
}
