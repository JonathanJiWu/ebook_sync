package library

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/JonathanJiWu/ebook_sync/internal/cover"
	"github.com/JonathanJiWu/ebook_sync/internal/model"
	"github.com/JonathanJiWu/ebook_sync/internal/pipeline"
)

// MetadataPatch is a user edit; nil fields are unchanged.
type MetadataPatch struct {
	Title       *string   `json:"title,omitempty"`
	Authors     *[]string `json:"authors,omitempty"`
	SeriesName  *string   `json:"series_name,omitempty"`
	SeriesIndex *float64  `json:"series_index,omitempty"`
	CoverImage  []byte    `json:"-"`
}

// apply changes m as the user asked. Unlike the details in a file, the user's
// words are not cut when they are too long: the user hears about it.
func (p MetadataPatch) apply(m *model.Metadata) error {
	line := func(what, s string, limit int) (string, error) {
		s = pipeline.Line(s)
		if n := utf8.RuneCountInString(s); n > limit {
			return "", fmt.Errorf("the %s is too long: it has %d characters, and the limit is %d", what, n, limit)
		}
		return s, nil
	}
	if p.Title != nil {
		t, err := line("title", *p.Title, pipeline.MaxTitle)
		if err != nil {
			return err
		}
		if t == "" {
			return errors.New("the title cannot be empty")
		}
		m.Title, m.SortTitle = t, pipeline.SortTitle(t)
	}
	if p.Authors != nil {
		var people []model.Person
		seen := map[string]bool{}
		for _, a := range *p.Authors {
			a, err := line("name of an author", a, pipeline.MaxName)
			if err != nil {
				return err
			}
			if k := strings.ToLower(a); a != "" && !seen[k] {
				seen[k] = true
				people = append(people, model.Person{Name: a, Role: "author"})
			}
		}
		if len(people) == 0 {
			return errors.New("a book needs at least one author")
		}
		if len(people) > pipeline.MaxAuthors {
			return fmt.Errorf("a book can have at most %d authors", pipeline.MaxAuthors)
		}
		m.Authors = people
	}
	if p.SeriesIndex != nil && !(*p.SeriesIndex >= 0 && *p.SeriesIndex <= pipeline.MaxSeriesIndex) {
		return fmt.Errorf("the number in the series must be between 0 and %d", pipeline.MaxSeriesIndex)
	}
	if p.SeriesName != nil {
		s, err := line("name of the series", *p.SeriesName, pipeline.MaxName)
		if err != nil {
			return err
		}
		m.Series = nil
		if s != "" {
			m.Series = &model.Series{Name: s, Index: p.SeriesIndex}
		}
	} else if p.SeriesIndex != nil && m.Series != nil {
		m.Series = &model.Series{Name: m.Series.Name, Index: p.SeriesIndex}
	}
	return nil
}

// EditMetadata publishes a metadata-only revision (no artifact rebuild).
func (l *Library) EditMetadata(bookID string, p MetadataPatch) (*model.RevisionRecord, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b, err := l.Book(nil, bookID)
	if err != nil {
		return nil, err
	}
	if b.Status != "active" {
		return nil, fmt.Errorf("the book is not in the library")
	}
	edits, err := l.userEdits(b.Rec)
	if err != nil {
		return nil, err
	}
	var newCover *cover.Image
	rec, err := l.derive(b, func(rec *model.RevisionRecord) error {
		m := &rec.Metadata
		if err := p.apply(m); err != nil {
			return err
		}
		// Only what changed counts as set by the user: the app's form sends
		// every field.
		rec.UserEdits = union(edits, changedDetails(b.Rec.Metadata, *m))
		rec.CreatedBy = "metadata_edit"
		rec.ChangeKinds = []string{"metadata"}
		switch {
		case p.CoverImage != nil:
			c, err := cover.Normalize(p.CoverImage)
			if err != nil {
				return fmt.Errorf("the cover image cannot be read: %w", err)
			}
			newCover = c
			rec.UserEdits = union(rec.UserEdits, []string{model.EditCover})
			rec.CreatedBy = "cover_edit"
			if p.Title == nil && p.Authors == nil && p.SeriesName == nil {
				rec.ChangeKinds = []string{"cover"}
			} else {
				rec.ChangeKinds = []string{"metadata", "cover"}
			}
		case rec.Cover != nil && rec.Cover.Generated && (p.Title != nil || p.Authors != nil):
			c, err := cover.Generate(m.Title, strings.Join(m.AuthorNames(), ", "))
			if err == nil {
				newCover = c
				rec.ChangeKinds = []string{"metadata", "cover"}
			}
		}
		if newCover != nil {
			rec.Cover = &model.Cover{ImageID: CoverImageID(bookID, newCover.SHA256), SHA256: newCover.SHA256,
				Width: newCover.Width, Height: newCover.Height, Generated: newCover.Generated}
		}
		rec.MetadataRev++
		return nil
	})
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{}
	if newCover != nil {
		files[newCover.SHA256] = newCover.JPEG
		// The same picture again repairs a damaged cover.
		if _, err := l.S.Blobs.Put(newCover.JPEG); err != nil {
			return nil, err
		}
	}
	if rec.MetadataSHA256 == b.Rec.MetadataSHA256 && coverSHA(rec.Cover) == coverSHA(b.Rec.Cover) {
		return b.Rec, nil
	}
	if err := l.commitDerived(rec, b.CurrentRev, files); err != nil {
		return nil, err
	}
	l.Event("", bookID, "metadata_edit", "rev %d (%s)", rec.Rev, strings.Join(rec.ChangeKinds, ", "))
	l.Changed()
	return rec, nil
}

// Rollback republishes an old revision's artifact and metadata as a new
// revision ("Restore this version"). Revision numbers never go backwards.
func (l *Library) Rollback(bookID string, toRev int) (*model.RevisionRecord, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b, err := l.Book(nil, bookID)
	if err != nil {
		return nil, err
	}
	if b.Status != "active" {
		return nil, fmt.Errorf("the book is not in the library")
	}
	if toRev >= b.CurrentRev || toRev < 1 {
		return nil, fmt.Errorf("choose an earlier version (1-%d)", b.CurrentRev-1)
	}
	old, err := l.Revision(nil, bookID, toRev)
	if err != nil {
		return nil, err
	}
	if l.S.Blobs.Verify(old.Artifact.SHA256) != nil {
		if err := l.tryRepair(old); err != nil {
			return nil, fmt.Errorf("version %d cannot be restored: %w", toRev, err)
		}
	}
	edits, err := l.userEdits(old)
	if err != nil {
		return nil, err
	}
	rec, err := l.derive(b, func(rec *model.RevisionRecord) error {
		rec.CreatedBy = "rollback"
		rec.ChangeKinds = []string{"rollback"}
		r := toRev
		rec.RollbackOfRev = &r
		rec.Source = old.Source
		rec.Metadata = old.Metadata
		rec.UserEdits = edits
		rec.Artifact = old.Artifact
		rec.Cover = old.Cover
		rec.ContentFingerprint = old.ContentFingerprint
		rec.Validation = old.Validation
		rec.Pipeline = old.Pipeline
		rec.Pipeline.Steps = []model.Step{{Step: "publish", Status: "ok"}}
		rec.ContentRev = b.Rec.ContentRev + 1
		rec.MetadataRev = b.Rec.MetadataRev
		if old.MetadataSHA256 != b.Rec.MetadataSHA256 || coverSHA(old.Cover) != coverSHA(b.Rec.Cover) {
			rec.MetadataRev++
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := l.commitDerived(rec, toRev, nil); err != nil {
		return nil, err
	}
	l.Event("", bookID, "rollback", "rev %d restores rev %d", rec.Rev, toRev)
	l.Changed()
	return rec, nil
}

// SetRenderer switches a book between KEPUB ("auto") and EPUB ("epub") and
// rebuilds it from its source.
func (l *Library) SetRenderer(bookID, pref string) (*IngestResult, error) {
	if pref != "auto" && pref != "epub" {
		return nil, fmt.Errorf("unknown renderer %q", pref)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	b, err := l.Book(nil, bookID)
	if err != nil {
		return nil, err
	}
	if b.Status != "active" {
		return nil, fmt.Errorf("the book is not in the library")
	}
	req, err := l.original(b.Rec)
	if err != nil {
		return nil, err
	}
	req.CreatedBy, req.renderer = "renderer_switch", pref
	res, err := l.ingest(req)
	if err != nil {
		return nil, err
	}
	switch res.Outcome {
	case OutcomePublished: // the preference was saved with the new version
		return res, nil
	case OutcomeDuplicate: // already in that format; a fixed-layout book always is EPUB
		_, err := l.S.DB.Exec(`UPDATE books SET renderer_pref = ? WHERE book_id = ?`, pref, bookID)
		return res, err
	}
	return nil, errors.New(res.Message)
}

// Delivery decisions for a held update.
const (
	DecisionUpdateNow    = "update_now"
	DecisionWhenFinished = "when_finished"
	DecisionHold         = "hold"
	DecisionRelease      = "release"
	DecisionPushMetadata = "push_metadata"
)

// Decide records the user's choice about delivering a book's current revision.
func (l *Library) Decide(bookID, decision string) error {
	b, err := l.Book(nil, bookID)
	if err != nil {
		return err
	}
	var q string
	var args []any
	switch decision {
	case DecisionUpdateNow:
		q, args = `UPDATE books SET force_rev = ?, user_hold = NULL WHERE book_id = ?`, []any{b.CurrentRev, bookID}
	case DecisionWhenFinished:
		q, args = `UPDATE books SET user_hold = 'until_finished', force_rev = NULL WHERE book_id = ?`, []any{bookID}
	case DecisionHold:
		q, args = `UPDATE books SET user_hold = 'manual', force_rev = NULL WHERE book_id = ?`, []any{bookID}
	case DecisionRelease:
		q, args = `UPDATE books SET user_hold = NULL WHERE book_id = ?`, []any{bookID}
	case DecisionPushMetadata:
		q, args = `UPDATE books SET metadata_push = 1 WHERE book_id = ?`, []any{bookID}
	default:
		return fmt.Errorf("unknown decision %q", decision)
	}
	if _, err := l.S.DB.Exec(q, args...); err != nil {
		return err
	}
	l.Event("", bookID, "decision", "%s", decision)
	l.Changed()
	return nil
}

// SetPushPolicy sets a book's update policy.
func (l *Library) SetPushPolicy(bookID, policy string) error {
	switch policy {
	case model.PushImmediate, model.PushDeferIfReading, model.PushDeferUntilFinished, model.PushManual:
	default:
		return fmt.Errorf("unknown policy %q", policy)
	}
	r, err := l.S.DB.Exec(`UPDATE books SET push_policy = ? WHERE book_id = ?`, policy, bookID)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	l.Changed()
	return nil
}

// Trash moves a book to the Trash for 30 days (plan section 5.10). If the
// book is being read on a device, confirm must be true (CR7).
func (l *Library) Trash(bookID string, confirm bool) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	b, err := l.Book(nil, bookID)
	if err != nil {
		return err
	}
	if b.Status != "active" {
		return nil
	}
	if !confirm && l.beingRead(bookID) {
		return ErrNeedsConfirm
	}
	now := l.now()
	err = l.tx(func(tx *sql.Tx) error {
		// The computer's clock may be behind: the 30 days begin no earlier
		// than the last change in the library.
		var last string
		if err := tx.QueryRow(`SELECT MAX(created_at) FROM changes`).Scan(&last); err != nil {
			return err
		}
		from := now
		if t, err := model.ParseTime(last); err == nil && t.After(now) {
			from = t
		}
		until := from.AddDate(0, 0, TrashDays)
		if _, err := tx.Exec(`UPDATE books SET status = 'trashed', trashed_at = ?, restorable_until = ?, updated_at = ? WHERE book_id = ?`,
			model.FormatTime(now), model.FormatTime(until), model.FormatTime(now), bookID); err != nil {
			return err
		}
		res, err := tx.Exec(`INSERT INTO changes(book_id, rev, kind, created_at) VALUES (?, ?, 'tombstone', ?)`, bookID, b.CurrentRev, model.FormatTime(now))
		if err != nil {
			return err
		}
		seq, _ := res.LastInsertId()
		_, err = tx.Exec(`INSERT INTO tombstones(book_id, change_seq, deleted_at, reason, last_rev, restorable_until)
			VALUES (?, ?, ?, 'deleted_on_laptop', ?, ?) ON CONFLICT(book_id) DO UPDATE SET change_seq = excluded.change_seq,
			deleted_at = excluded.deleted_at, reason = excluded.reason, last_rev = excluded.last_rev, restorable_until = excluded.restorable_until`,
			bookID, seq, model.FormatTime(now), b.CurrentRev, model.FormatTime(until))
		return err
	})
	if err == nil {
		l.Event("", bookID, "trashed", "%s", b.Rec.Metadata.Title)
		l.Changed()
	}
	return err
}

// RestorableUntil is when the time in the Trash ends for a book that is there.
// CleanUp goes by the same rule: a time that ends later than any can counts from
// a change that was made while the computer's clock was ahead (see Trash). When
// the book was deleted counts then.
func (l *Library) RestorableUntil(b *Row) string {
	if t, err := model.ParseTime(b.TrashedAt); err == nil && b.Restorable > l.tooLate() {
		return model.FormatTime(t.AddDate(0, 0, TrashDays))
	}
	return b.Restorable
}

// tooLate is a time that the Trash cannot promise to a book.
func (l *Library) tooLate() string { return model.FormatTime(l.now().AddDate(0, 0, TrashDays+1)) }

// Expired reports whether a book's time in the Trash is over: CleanUp will
// delete it.
func (l *Library) Expired(b *Row) bool {
	t, err := model.ParseTime(l.RestorableUntil(b))
	return b.Status == "trashed" && err == nil && l.now().After(t)
}

// Restore brings a book back from the Trash.
func (l *Library) Restore(bookID string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	b, err := l.Book(nil, bookID)
	if err != nil {
		return err
	}
	if b.Status != "trashed" {
		return nil
	}
	if l.Expired(&b.Row) {
		return ErrExpired
	}
	now := model.FormatTime(l.now())
	err = l.tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE books SET status = 'active', trashed_at = NULL, restorable_until = NULL, updated_at = ? WHERE book_id = ?`, now, bookID); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM tombstones WHERE book_id = ?`, bookID); err != nil {
			return err
		}
		// Devices that removed the book because it was deleted get it again.
		if _, err := tx.Exec(`UPDATE device_books SET excluded = 0 WHERE book_id = ? AND state = 'removed'`, bookID); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO changes(book_id, rev, kind, created_at) VALUES (?, ?, 'upsert', ?)`, bookID, b.CurrentRev, now)
		return err
	})
	if err == nil {
		l.Event("", bookID, "restored", "%s", b.Rec.Metadata.Title)
		l.Changed()
	}
	return err
}

// RemoveFromDevice keeps a book in the library but takes it off a device.
func (l *Library) RemoveFromDevice(bookID, deviceID string) error {
	_, err := l.S.DB.Exec(`INSERT INTO device_books(device_id, book_id, state, excluded) VALUES (?, ?, 'removed', 1)
		ON CONFLICT(device_id, book_id) DO UPDATE SET excluded = 1`, deviceID, bookID)
	if err == nil {
		l.Event(deviceID, bookID, "remove_from_device", "requested")
		l.Changed()
	}
	return err
}

// SendAgain re-delivers a book the user removed on the device or excluded.
func (l *Library) SendAgain(bookID, deviceID string) error {
	_, err := l.S.DB.Exec(`UPDATE device_books SET excluded = 0, state = CASE WHEN state = 'removed_on_kobo' THEN 'removed' ELSE state END
		WHERE device_id = ? AND book_id = ?`, deviceID, bookID)
	if err == nil {
		l.Event(deviceID, bookID, "send_again", "requested")
		l.Changed()
	}
	return err
}

// beingRead reports whether any device is reading the book (CR7).
func (l *Library) beingRead(bookID string) bool {
	var status, at string
	rows, err := l.S.DB.Query(`SELECT status, received_at FROM reading_states WHERE book_id = ?`, bookID)
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		if rows.Scan(&status, &at) == nil && l.isReading(status, at) {
			return true
		}
	}
	return false
}

func (l *Library) isReading(status, receivedAt string) bool {
	if status != "Reading" {
		return false
	}
	t, err := model.ParseTime(receivedAt)
	if err != nil {
		return false
	}
	return l.now().Sub(t).Hours() < ReadingHoldDays*24
}
