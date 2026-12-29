package library

import (
	"database/sql"
	"errors"
	"io/fs"
	"strings"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/model"
	"github.com/JonathanJiWu/ebook_sync/internal/store"
)

// RecordDays is how long the library keeps records of what happened.
const RecordDays = 30

// CleanUp deletes what the library keeps for a time only: books that the
// Trash no longer gives back, with their files, and old records of what
// happened. Of such a book only the ID stays, so that a Kobo that was away
// is still told to remove it.
//
// Files that no row of the database names are never deleted: the database
// may be new, or an older copy put back.
func (l *Library) CleanUp() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	changed := false
	var failed error
	// A file goes before the rows that name it: if the program stops in
	// between, the next clean-up finds them again. Both are in one
	// transaction, so that no other program (ebsync add) publishes a book
	// with one of the files meanwhile.
	err := l.tx(func(tx *sql.Tx) error {
		now, err := l.certainTime(tx)
		if err != nil {
			return err
		}
		before := model.FormatTime(now.AddDate(0, 0, -RecordDays))
		list, err := l.findOver(tx, now, before)
		if err != nil {
			return err
		}
		if err := spareUsed(tx, list); err != nil {
			return err
		}
		for _, o := range list {
			if err := l.removeFiles(o.files); err != nil {
				failed = errors.Join(failed, err)
				continue
			}
			if err := o.forget(tx); err != nil {
				return err
			}
			changed = true
		}
		return forgetRecords(tx, model.FormatTime(now), before)
	})
	if changed {
		l.Changed()
	}
	return errors.Join(err, failed)
}

// cleanedKey holds when the library was last cleaned up, and when on the day
// before that.
const cleanedKey = "cleaned_up"

// certainTime is the time that a clean-up goes by: that of the last one on an
// earlier day. What was over then is over now, too, unless the computer's
// clock was wrong on both days; one that is wrong for a while deletes nothing.
func (l *Library) certainTime(tx *sql.Tx) (time.Time, error) {
	const day = len(time.DateOnly)
	now := model.FormatTime(l.now())
	last, before, _ := strings.Cut(store.KVGet(tx, cleanedKey), " ")
	if len(last) < day || last[:day] != now[:day] {
		before = last
	}
	before = min(before, now) // the clock was ahead then, or is behind now
	certain, err := model.ParseTime(before)
	if err != nil {
		certain = time.Time{} // the first time
	}
	return certain, store.KVSet(tx, cleanedKey, now+" "+before)
}

// over is something whose time is over: a book, or the record of a file that
// arrived; with the stored files that go with it.
type over struct {
	bookID   string
	intakeID int64
	files    map[string]bool
}

// findOver lists the books whose time in the Trash ended before now, and the
// files that arrived before the given time. A question that waits for an
// answer stays, and so does what is wrong with a file in the Kobo folder.
func (l *Library) findOver(tx *sql.Tx, now time.Time, before string) ([]*over, error) {
	var out []*over
	// See RestorableUntil.
	rows, err := tx.Query(`SELECT b.book_id, r.record_json FROM books b JOIN revisions r ON r.book_id = b.book_id
		WHERE b.status = 'trashed' AND (b.restorable_until < ? OR b.restorable_until > ? AND b.trashed_at < ?) ORDER BY b.book_id`,
		model.FormatTime(now), l.tooLate(), model.FormatTime(now.AddDate(0, 0, -TrashDays)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, record string
		if err := rows.Scan(&id, &record); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].bookID != id {
			out = append(out, &over{bookID: id, files: map[string]bool{}})
		}
		eachSum(record, func(sum string) { out[len(out)-1].files[sum] = true })
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	arrived, err := tx.Query(`SELECT i.id, COALESCE(i.source_sha256, '') FROM intake i WHERE i.at < ? AND i.outcome != ?
		AND NOT (i.outcome IN (?, ?) AND EXISTS (SELECT 1 FROM watched_files w WHERE w.path = i.origin_path AND w.missing_since IS NULL)
			AND NOT EXISTS (SELECT 1 FROM intake later WHERE later.origin_path = i.origin_path AND later.id > i.id))`,
		before, OutcomeNeedsInput, OutcomeRejected, OutcomeFailed)
	if err != nil {
		return nil, err
	}
	defer arrived.Close()
	for arrived.Next() {
		o := &over{files: map[string]bool{}}
		var sum string
		if err := arrived.Scan(&o.intakeID, &sum); err != nil {
			return nil, err
		}
		eachSum(sum, func(sum string) { o.files[sum] = true })
		out = append(out, o)
	}
	return out, arrived.Err()
}

// spareUsed takes off the list the files that a book in the library, or a
// question that waits for an answer, still needs.
func spareUsed(tx *sql.Tx, list []*over) error {
	going := map[string]bool{}     // books
	takers := map[string][]*over{} // of each file
	for _, o := range list {
		if o.bookID != "" {
			going[o.bookID] = true
		}
		for sum := range o.files {
			takers[sum] = append(takers[sum], o)
		}
	}
	if len(takers) == 0 {
		return nil
	}
	rows, err := tx.Query(`SELECT book_id, record_json FROM revisions
		UNION ALL SELECT '', source_sha256 FROM intake WHERE outcome = ? AND source_sha256 IS NOT NULL`, OutcomeNeedsInput)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, record string
		if err := rows.Scan(&id, &record); err != nil {
			return err
		}
		if going[id] {
			continue
		}
		eachSum(record, func(sum string) {
			for _, o := range takers[sum] {
				delete(o.files, sum)
			}
			delete(takers, sum)
		})
	}
	return rows.Err()
}

// eachSum calls found for every SHA-256 sum in a text.
func eachSum(s string, found func(sum string)) {
	run := 0
	for i := 0; i <= len(s); i++ {
		if i < len(s) && (s[i]-'0' < 10 || s[i]-'a' < 6) {
			run++
			continue
		}
		if run == 64 {
			found(s[i-64 : i])
		}
		run = 0
	}
}

func (l *Library) removeFiles(files map[string]bool) error {
	for sum := range files {
		if err := l.S.Blobs.Remove(sum); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// forget deletes what the database knows about it.
func (o *over) forget(tx *sql.Tx) error {
	if o.bookID == "" {
		_, err := tx.Exec(`DELETE FROM intake WHERE id = ?`, o.intakeID)
		return err
	}
	for _, q := range []string{
		`DELETE FROM revisions WHERE book_id = ?`,
		`DELETE FROM identifiers WHERE book_id = ?`,
		`DELETE FROM events WHERE book_id = ?`,
		`DELETE FROM intake WHERE book_id = ?`,
		// A file that is still in the Kobo folder stays known, or it would
		// be added again.
		`DELETE FROM watched_files WHERE book_id = ? AND missing_since IS NOT NULL`,
		`UPDATE books SET title = '', sort_title = '', authors = '', origin_path = NULL, push_policy = NULL, user_hold = NULL WHERE book_id = ?`,
	} {
		if _, err := tx.Exec(q, o.bookID); err != nil {
			return err
		}
	}
	return nil
}

// forgetRecords deletes records from before the given time, and the pairings
// that were over by then.
func forgetRecords(tx *sql.Tx, now, before string) error {
	for _, q := range []string{
		// That a second Kobo was refused is needed as long as the pairing (see
		// hub.PlanBrowserUnpair).
		`DELETE FROM events WHERE at < ?1 AND NOT (kind = 'foreign_device' AND device_id IN (SELECT device_id FROM devices)
			AND id = (SELECT MAX(o.id) FROM events o WHERE o.device_id = events.device_id AND o.kind = 'foreign_device'))`,
		// The last batch of a Kobo stays, and one it has not confirmed.
		`DELETE FROM sync_batches WHERE created_at < ?1 AND (acked_at IS NOT NULL OR discarded = 1)
			AND seq < (SELECT MAX(o.seq) FROM sync_batches o WHERE o.device_id = sync_batches.device_id)`,
	} {
		if _, err := tx.Exec(q, before); err != nil {
			return err
		}
	}
	over, err := endedPairings(tx, now, before)
	if err != nil {
		return err
	}
	for _, id := range over {
		for _, q := range []string{
			`DELETE FROM sync_batches WHERE device_id = ?1`,
			`DELETE FROM device_books WHERE device_id = ?1`,
			`DELETE FROM reading_states WHERE device_id = ?1`,
			`DELETE FROM kv WHERE key IN ('pending_pair:' || ?1, 'manual_pair:' || ?1)`,
			`DELETE FROM devices WHERE device_id = ?1`,
		} {
			if _, err := tx.Exec(q, id); err != nil {
				return err
			}
		}
	}
	// Of books that are gone, a Kobo keeps only what it must still remove.
	for _, q := range []string{
		`DELETE FROM device_books WHERE state != 'acked' AND book_id NOT IN (SELECT book_id FROM revisions)`,
		`DELETE FROM reading_states WHERE book_id NOT IN (SELECT book_id FROM revisions)`,
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	return nil
}

// endedPairings lists the pairings that ended before the given time, and those
// that could not be used any more by then and that no Kobo has used: lines shown
// for typing in, and pairings in the browser, or over USB.
//
// What a Kobo was paired with before stays until it has synced with its new
// pairing, or that one is over as well: only the earlier one knows what is on the
// Kobo, or which ID it has, and the Kobo still shows the token that it got there.
// As long as nobody can tell whose the earlier pairing was, it stays, too. A Sync
// whose answer was lost does not count: the Kobo showed the old token with it (see
// gateway.sync), and will do so again.
func endedPairings(tx *sql.Tx, now, before string) ([]string, error) {
	rows, err := tx.Query(`SELECT device_id FROM devices d WHERE
		CASE WHEN revoked = 1 THEN COALESCE(last_contact_at, created_at) < ?2 AND NOT EXISTS (SELECT 1 FROM devices n
			WHERE n.device_id != d.device_id AND COALESCE(n.last_sync_at, '') <= COALESCE(d.last_contact_at, d.created_at) AND (n.revoked = 0 OR n.last_contact_at >= ?2)
			AND NOT (n.serial = '' AND n.bound_at IS NULL AND COALESCE(n.bind_deadline, n.created_at) < ?1) AND `+sameKobo("n", "d", "n.last_sync_at IS NULL")+`)
		ELSE bound_at IS NULL AND COALESCE(bind_deadline, created_at) < ?2
			AND (serial = '' OR EXISTS (SELECT 1 FROM kv WHERE key = 'pending_pair:' || device_id)
				OR NOT EXISTS (SELECT 1 FROM device_books b WHERE b.device_id = d.device_id)
					AND NOT EXISTS (SELECT 1 FROM devices o WHERE o.revoked = 1 AND o.last_sync_at IS NOT NULL AND `+sameKobo("d", "o", "1")+`))
		END`, now, before)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
