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
// is delivered again. The user's own removals and exclusions are kept.
func ResetLedger(q store.Queryer, deviceID string) error {
	if _, err := q.Exec(`DELETE FROM device_books WHERE device_id = ? AND state != 'removed_on_kobo' AND excluded = 0`, deviceID); err != nil {
		return err
	}
	if _, err := q.Exec(`UPDATE device_books SET state = 'removed' WHERE device_id = ? AND excluded = 1 AND state = 'acked'`, deviceID); err != nil {
		return err
	}
	_, err := q.Exec(`UPDATE sync_batches SET discarded = 1 WHERE device_id = ? AND acked_at IS NULL`, deviceID)
	return err
}

// LedgerEmpty reports whether a device holds nothing from the hub.
func LedgerEmpty(q store.Queryer, deviceID string) bool {
	var n int
	_ = q.QueryRow(`SELECT COUNT(*) FROM device_books WHERE device_id = ? AND state = 'acked'`, deviceID).Scan(&n)
	return n == 0
}
