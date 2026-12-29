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
	// A book that comes back has no file on the Kobo: that went when the book did.
	if _, err := q.Exec(`UPDATE device_books SET downloaded_content_rev = NULL, downloaded_at = NULL, opened_at = NULL, `+noDownload+`
		WHERE device_id = ? AND book_id = ? AND state = 'removed'`, deviceID, e.BookID); err != nil {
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
	if err != nil {
		return err
	}
	return CountDownload(q, deviceID, e.BookID)
}

// CountDownload is for a Kobo that has downloaded a newer version of a book than
// the last one it was sent: it takes the address from the book's details. That
// version need not be sent any more.
func CountDownload(q store.Queryer, deviceID, bookID string) error {
	_, err := q.Exec(`UPDATE device_books SET delivered_content_rev = downloaded_content_rev,
			delivered_rev = (SELECT MIN(rev) FROM revisions r WHERE r.book_id = device_books.book_id AND r.content_rev = downloaded_content_rev)
		WHERE device_id = ? AND book_id = ? AND downloaded_content_rev > delivered_content_rev`, deviceID, bookID)
	return err
}

// AckBatch applies every envelope of an unacknowledged batch, which came from
// this pairing or from an earlier one of the same Kobo. It returns false if the
// batch is unknown, already acknowledged or discarded.
func AckBatch(q store.Queryer, deviceID, from, batchID, at string) (bool, error) {
	var raw string
	err := q.QueryRow(`SELECT envelopes_json FROM sync_batches WHERE batch_id = ? AND device_id = ? AND acked_at IS NULL AND discarded = 0`,
		batchID, from).Scan(&raw)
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
	if err == nil && from != deviceID {
		_, err = q.Exec(announceAgain, deviceID)
	}
	return err == nil, err
}

// noDownload says that no download is under way, and none was broken off.
const noDownload = `download_state = 'none', download_content_rev = NULL, download_ranges = '[]', interrupted_count = 0`

// announceAgain is for a Kobo that was paired again as device ?1. A file that it
// has not downloaded yet has to be announced once more: the address that it knows
// for it is one of an earlier pairing. Version 0 stands for that (see decide).
const announceAgain = `UPDATE device_books SET delivered_content_rev = 0, ` + noDownload + `
	WHERE device_id = ?1 AND state = 'acked' AND downloaded_content_rev IS NOT delivered_content_rev`

// ImplicitAck records that a new book has arrived: the Kobo asks for its file, or
// tells the place in it, before it has confirmed the page with the book (plan
// 5.6). contentRev is the version of that file, or 0. It can be older than the one
// on the page, if the book came with an earlier page that was not confirmed,
// either. No request proves that an update has arrived: the person may go on with
// the version from before. It counts once it is downloaded.
func ImplicitAck(q store.Queryer, deviceID, bookID string, contentRev int, at string) error {
	var raw string
	err := q.QueryRow(`SELECT value FROM sync_batches, json_each(envelopes_json)
		WHERE device_id = ?1 AND acked_at IS NULL AND discarded = 0 AND value ->> 'book_id' = ?2 AND value ->> 'kind' = 'new'
			AND NOT EXISTS (SELECT 1 FROM device_books WHERE device_id = ?1 AND book_id = ?2 AND state = 'acked')
		ORDER BY seq DESC LIMIT 1`, deviceID, bookID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	var e LedgerEnvelope
	if err == nil {
		err = json.Unmarshal([]byte(raw), &e)
	}
	if err != nil {
		return err
	}
	if contentRev > 0 {
		e.ContentRev = min(e.ContentRev, contentRev)
	}
	return ApplyEnvelope(q, deviceID, e, at)
}

// RemovedOnKobo records that the user removed a book on the device (CR6). The
// device may still acknowledge the batch that the book came with. That says
// nothing about the book any more, not even if the user wants it again by then.
func RemovedOnKobo(q store.Queryer, deviceID, bookID, at string) error {
	if _, err := q.Exec(`INSERT INTO device_books(device_id, book_id, state, removed_at) VALUES (?, ?, 'removed_on_kobo', ?)
		ON CONFLICT(device_id, book_id) DO UPDATE SET state = 'removed_on_kobo', removed_at = excluded.removed_at`, deviceID, bookID, at); err != nil {
		return err
	}
	_, err := q.Exec(`UPDATE sync_batches SET envelopes_json = (SELECT json_group_array(json(value)) FROM json_each(envelopes_json) WHERE value ->> 'book_id' != ?2)
		WHERE device_id = ?1 AND acked_at IS NULL AND discarded = 0`, deviceID, bookID)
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

// sameKobo compares two pairings: they are of the same Kobo if they have its
// serial number. Nobody knows that of a Kobo whose settings were changed by
// hand. There, the ID counts that a Kobo gives itself in its requests. A new
// pairing in the browser, or over USB, does not know that before the Kobo calls:
// then unclear is the answer.
func sameKobo(a, b, unclear string) string {
	return `CASE WHEN ` + a + `.serial != '' AND ` + b + `.serial != '' THEN ` + a + `.serial = ` + b + `.serial
		ELSE COALESCE(` + a + `.kobo_device_id = ` + b + `.kobo_device_id, ` + unclear + `) END`
}

// SameKobo picks, for device ?1, the other pairings of its Kobo.
var SameKobo = `EXISTS (SELECT 1 FROM devices d WHERE d.device_id = ?1 AND d.device_id != devices.device_id AND ` + sameKobo("d", "devices", "0") + `)`

// EndPairings ends the pairings that a condition on ?1 picks: their tokens stop
// working. A Kobo that is paired again goes on where the last one ended (see
// TakeOver), unless CleanUp has deleted it. The time until then counts from now
// and not from when the Kobo last called: it may have been away for months.
func EndPairings(q store.Queryer, which, arg, at string) error {
	_, err := q.Exec(`UPDATE devices SET revoked = 1, last_contact_at = ?2 WHERE revoked = 0 AND `+which, arg, at)
	return err
}

// TakeOver ends the earlier pairings of a device's Kobo, and has the device go
// on where they ended: what is on the Kobo, what the user removed there and what
// is being read do not change with its address. Once the device has synced, or
// knows what is on the Kobo, what the others knew is out of date.
func TakeOver(q store.Queryer, deviceID, at string) error {
	// A line that was typed in is known by the ID of the Kobo that called with it.
	// If it has a serial number then, that is of a Kobo with the line in its
	// settings, and there may be two of them. The one of the ID is what a pairing in
	// the browser, or over USB, has, or a line that got it from one of these before.
	const known = ` FROM devices d WHERE d.kobo_device_id = devices.kobo_device_id AND d.serial != ''
		AND NOT (d.device_id = ?1 AND EXISTS (SELECT 1 FROM kv WHERE key = 'manual_pair:' || ?1)) ORDER BY d.last_sync_at DESC, d.rowid DESC LIMIT 1`
	if _, err := q.Exec(`UPDATE devices SET serial = COALESCE((SELECT d.serial`+known+`), ''), name = COALESCE((SELECT d.name`+known+`), 'Kobo')
		WHERE kobo_device_id IS NOT NULL AND (serial = '' OR EXISTS (SELECT 1 FROM kv WHERE key = 'manual_pair:' || device_id))`, deviceID); err != nil {
		return err
	}
	// One of them knows what is on the Kobo. Newer ones, which it did not call
	// with, may know what the user chose since.
	for {
		var last string
		err := q.QueryRow(`SELECT device_id FROM devices WHERE `+SameKobo+` AND (EXISTS (SELECT 1 FROM device_books b WHERE b.device_id = devices.device_id)
				OR EXISTS (SELECT 1 FROM reading_states r WHERE r.device_id = devices.device_id))
			AND NOT EXISTS (SELECT 1 FROM devices WHERE device_id = ?1 AND last_sync_at IS NOT NULL)
			AND NOT EXISTS (SELECT 1 FROM device_books WHERE device_id = ?1 AND state = 'acked')
			ORDER BY MAX(created_at, COALESCE(last_sync_at, '')) DESC, rowid DESC LIMIT 1`, deviceID).Scan(&last)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return err
		}
		for _, change := range []string{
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
			announceAgain,
		} {
			if _, err := q.Exec(change, deviceID, last); err != nil {
				return err
			}
		}
	}
	for _, table := range []string{"device_books", "reading_states"} {
		if _, err := q.Exec(`DELETE FROM `+table+` WHERE device_id IN (SELECT device_id FROM devices WHERE `+SameKobo+`)`, deviceID); err != nil {
			return err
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
