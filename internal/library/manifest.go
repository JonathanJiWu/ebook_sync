package library

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/JonathanJiWu/ebook_sync/internal/epub"
	"github.com/JonathanJiWu/ebook_sync/internal/model"
	"github.com/JonathanJiWu/ebook_sync/internal/store"
)

// Delivery policies (library-manifest.schema.json).
const (
	PolicyDeliver     = "deliver"
	PolicyHoldCap     = "hold_new_book_cap"
	PolicyHoldReading = "hold_reading"
	PolicyHoldUser    = "hold_user"
	PolicyHoldUnsafe  = "hold_unsafe"
)

// Ledger is what one device is known to hold of one book.
type Ledger struct {
	State                string
	DeliveredRev         int
	DeliveredContentRev  int
	DeliveredMetadataRev int
	Excluded             bool
	DownloadState        string
	DownloadedContentRev int
	Interrupted          int // downloads that broke off since the last whole one
	AckedAt              string
	DownloadedAt         string
	OpenedAt             string
	RemovedAt            string
}

// ReadingState is the hub's mirror of a device's reading state for a book.
type ReadingState struct {
	Status         string
	Progress       float64
	LocationSource string
	LocationValue  string
	ReceivedAt     string
}

// Entry is one book in a device's desired state.
type Entry struct {
	Book       *Row
	ChangeSeq  int64
	Ledger     *Ledger // nil if never delivered
	Reading    *ReadingState
	Policy     string
	HoldReason string
	PlaceSafe  bool // CR2 applied
	// What the device needs.
	NeedsNew      bool // never delivered (or delivered and removed): NewEntitlement
	NeedsContent  bool // content update pending: ChangedEntitlement with a new URL
	NeedsMetadata bool // metadata-only update that may be sent now
	MetadataWaits bool // metadata-only update waiting for the next content update (H5)
}

// Removal is a book the device holds but should not.
type Removal struct {
	BookID    string
	Ledger    *Ledger
	Book      *Row // nil if the book no longer exists
	ChangeSeq int64
}

// DeviceState is the desired state of a device compared with its ledger.
type DeviceState struct {
	Entries  []*Entry
	Removals []*Removal
	Ledger   map[string]*Ledger // by book, also of those it should not have
}

// Catalog is what the desired states of all devices have in common: every
// book, with the number of its last change.
type Catalog struct {
	Books []*Row
	seqs  map[string]int64
}

// LoadLedger reads a device's ledger.
func LoadLedger(q store.Queryer, deviceID string) (map[string]*Ledger, error) {
	rows, err := q.Query(`SELECT book_id, state, COALESCE(delivered_rev,0), COALESCE(delivered_content_rev,0), COALESCE(delivered_metadata_rev,0),
		excluded, download_state, COALESCE(downloaded_content_rev,0), interrupted_count, COALESCE(acked_at,''), COALESCE(downloaded_at,''), COALESCE(opened_at,''), COALESCE(removed_at,'')
		FROM device_books WHERE device_id = ?`, deviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*Ledger{}
	for rows.Next() {
		var id string
		var l Ledger
		var ex int
		if err := rows.Scan(&id, &l.State, &l.DeliveredRev, &l.DeliveredContentRev, &l.DeliveredMetadataRev, &ex, &l.DownloadState,
			&l.DownloadedContentRev, &l.Interrupted, &l.AckedAt, &l.DownloadedAt, &l.OpenedAt, &l.RemovedAt); err != nil {
			return nil, err
		}
		l.Excluded = ex != 0
		out[id] = &l
	}
	return out, rows.Err()
}

// LoadReading reads a device's reading-state mirror.
func LoadReading(q store.Queryer, deviceID string) (map[string]*ReadingState, error) {
	rows, err := q.Query(`SELECT book_id, status, COALESCE(progress,0), COALESCE(location_source,''), COALESCE(location_value,''), received_at
		FROM reading_states WHERE device_id = ?`, deviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*ReadingState{}
	for rows.Next() {
		var id string
		var r ReadingState
		if err := rows.Scan(&id, &r.Status, &r.Progress, &r.LocationSource, &r.LocationValue, &r.ReceivedAt); err != nil {
			return nil, err
		}
		out[id] = &r
	}
	return out, rows.Err()
}

// Catalog reads every book.
func (l *Library) Catalog(q store.Queryer) (*Catalog, error) {
	if q == nil {
		q = l.S.DB
	}
	books, err := l.Rows(q)
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(`SELECT book_id, MAX(change_seq) FROM changes GROUP BY book_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	c := &Catalog{Books: books, seqs: map[string]int64{}}
	for rows.Next() {
		var id string
		var seq int64
		if err := rows.Scan(&id, &seq); err != nil {
			return nil, err
		}
		c.seqs[id] = seq
	}
	return c, rows.Err()
}

// DeviceState computes what a device should have, with the delivery policy
// of every pending change (plan sections 5.4 and 5.6).
func (l *Library) DeviceState(q store.Queryer, deviceID string) (*DeviceState, error) {
	return l.DeviceStateOf(q, nil, deviceID)
}

// DeviceStateOf is DeviceState for those who look at several devices: they
// read the books once, and hand them over.
func (l *Library) DeviceStateOf(q store.Queryer, c *Catalog, deviceID string) (*DeviceState, error) {
	if q == nil {
		q = l.S.DB
	}
	ledger, err := LoadLedger(q, deviceID)
	if err != nil {
		return nil, err
	}
	reading, err := LoadReading(q, deviceID)
	if err != nil {
		return nil, err
	}
	if c == nil {
		if c, err = l.Catalog(q); err != nil {
			return nil, err
		}
	}
	st := &DeviceState{Ledger: ledger}
	wanted := map[string]bool{}
	byID := map[string]*Row{}
	for _, b := range c.Books {
		byID[b.BookID] = b
		if b.Status != "active" {
			continue
		}
		led := ledger[b.BookID]
		if led != nil && (led.Excluded || led.State == "removed_on_kobo") {
			continue // CR6: the device's removal wins; "Send again" clears it
		}
		wanted[b.BookID] = true
		e := &Entry{Book: b, ChangeSeq: c.seqs[b.BookID], Ledger: led, Reading: reading[b.BookID], Policy: PolicyDeliver}
		l.decide(q, e)
		st.Entries = append(st.Entries, e)
	}
	for id, led := range ledger {
		if led.State != "acked" || wanted[id] {
			continue
		}
		st.Removals = append(st.Removals, &Removal{BookID: id, Ledger: led, Book: byID[id], ChangeSeq: c.seqs[id]})
	}
	return st, nil
}

// decide applies the conflict rules to one entry.
func (l *Library) decide(q store.Queryer, e *Entry) {
	b, led, rs := e.Book, e.Ledger, e.Reading
	if led == nil || led.State != "acked" {
		e.NeedsNew = true
		if b.UserHold == "manual" {
			e.Policy, e.HoldReason = PolicyHoldUser, "You chose to hold this book."
		}
		return
	}
	if led.DeliveredContentRev >= b.ContentRev {
		if led.DeliveredMetadataRev < b.MetadataRev {
			if b.MetadataPush {
				e.NeedsMetadata = true
			} else {
				e.MetadataWaits = true
			}
		}
		return
	}
	// A content update is pending.
	e.NeedsContent = true
	reading := rs != nil && l.isReading(rs.Status, rs.ReceivedAt)
	finished := rs != nil && rs.Status == "Finished"
	switch {
	case led.DeliveredContentRev == 0:
		return // the Kobo lists the book, but the address that it has for the file is dead
	case b.ForceRev == b.CurrentRev:
		return // "Update now"
	case b.UserHold == "manual":
		e.Policy, e.HoldReason = PolicyHoldUser, "You chose to hold this update."
		return
	case b.UserHold == "until_finished" && !finished:
		e.Policy, e.HoldReason = PolicyHoldReading, "Waiting until you finish the book."
		return
	case !reading:
		return // CR1
	}
	policy := b.PushPolicy
	if policy == "" {
		policy = model.PushDeferIfReading
	}
	switch policy {
	case model.PushImmediate:
		return
	case model.PushManual:
		e.Policy, e.HoldReason = PolicyHoldUser, "Updates for this book are sent only when you choose."
		return
	case model.PushDeferUntilFinished:
		e.Policy, e.HoldReason = PolicyHoldReading, "Waiting until you finish the book."
		return
	}
	diff := l.waitingDiff(q, e)
	if diff != nil && diff.RendererChanged {
		e.Policy, e.HoldReason = PolicyHoldReading, "You're reading this book, and switching renderer resets your place." // CR10
		return
	}
	ch := epub.ChapterChange(diff, rs.LocationSource)
	switch ch {
	case model.ChangeUnchanged:
		e.PlaceSafe = true // CR2
		return
	case "":
		e.Policy, e.HoldReason = PolicyHoldReading, "You're reading this book, and ebook_sync can't tell which chapter you're on." // CR3
	default:
		e.Policy, e.HoldReason = PolicyHoldReading, "You're reading a chapter this update changes." // CR3
	}
}

// waitingDiff compares the version on the Kobo with the one that waits to be
// sent; nil if it cannot. It reads every paragraph of both, so it is only for
// a book that is being read.
func (l *Library) waitingDiff(q store.Queryer, e *Entry) *model.Diff {
	cur, err := l.Read(q, e.Book)
	if err != nil {
		return nil
	}
	old, err := l.RevisionByContent(q, e.Book.BookID, e.Ledger.DeliveredContentRev)
	if err != nil {
		return nil
	}
	return epub.Diff(old.ContentFingerprint, cur.Rec.ContentFingerprint, old.ContentRev, old.Artifact.Format != cur.Rec.Artifact.Format, l.blobGetter())
}

// ManifestEntry is a book in a manifest (library-manifest.schema.json).
type ManifestEntry struct {
	Entry        string          `json:"entry"`
	BookID       string          `json:"book_id"`
	ChangeSeq    int64           `json:"change_seq"`
	Rev          int             `json:"rev"`
	ContentRev   int             `json:"content_rev"`
	MetadataRev  int             `json:"metadata_rev"`
	Metadata     model.Metadata  `json:"metadata"`
	MetadataSHA  string          `json:"metadata_sha256"`
	Artifact     model.Artifact  `json:"artifact"`
	DownloadPath string          `json:"download_path"`
	SideloadPath *string         `json:"sideload_path"`
	Cover        *model.Cover    `json:"cover"`
	Delivery     ManifestDeliver `json:"delivery"`
}

// ManifestDeliver is the delivery block of a manifest entry.
type ManifestDeliver struct {
	Policy           string  `json:"policy"`
	HoldReason       *string `json:"hold_reason"`
	UpdateMode       string  `json:"update_mode"`
	DeviceContentRev *int    `json:"device_content_rev"`
	AnchorRisk       string  `json:"anchor_risk"`
}

// Manifest is the full desired state of one device.
type Manifest struct {
	SchemaVersion       string  `json:"schema_version"`
	LibraryID           string  `json:"library_id"`
	DeviceID            string  `json:"device_id"`
	Kind                string  `json:"kind"`
	SinceSeq            int64   `json:"since_seq"`
	ManifestSeq         int64   `json:"manifest_seq"`
	TombstoneHorizonSeq int64   `json:"tombstone_horizon_seq"`
	GeneratedAt         string  `json:"generated_at"`
	Entries             []any   `json:"entries"`
	HasMore             bool    `json:"has_more"`
	NextCursor          *string `json:"next_cursor"`
}

// DownloadPath is the immutable artifact path relative to the device base URL.
func DownloadPath(bookID string, a model.Artifact, contentRev int) string {
	ext := "kepub.epub"
	if a.Format == model.FormatEPUB {
		ext = "epub"
	}
	return fmt.Sprintf("/dl/%s/%d/%s.%s", bookID, contentRev, a.SHA256[:16], ext)
}

// FullManifest renders a device's desired state as a kind=full manifest.
func (l *Library) FullManifest(deviceID string) (*Manifest, error) {
	st, err := l.DeviceState(nil, deviceID)
	if err != nil {
		return nil, err
	}
	m := &Manifest{SchemaVersion: model.SchemaVersion, LibraryID: l.S.LibraryID(), DeviceID: deviceID, Kind: "full",
		GeneratedAt: model.FormatTime(l.now()), Entries: []any{}}
	_ = l.S.DB.QueryRow(`SELECT COALESCE(MAX(change_seq), 0) FROM changes`).Scan(&m.ManifestSeq)
	for _, e := range st.Entries {
		b, err := l.Read(nil, e.Book)
		if err != nil {
			return nil, err
		}
		r := b.Rec
		d := ManifestDeliver{Policy: e.Policy, UpdateMode: "none", AnchorRisk: "none"}
		if e.NeedsContent {
			d.UpdateMode, d.AnchorRisk = "manual_redownload", "unknown"
			if diff := l.waitingDiff(nil, e); diff != nil {
				d.AnchorRisk = diff.AnchorRisk
			}
		}
		if e.Policy != PolicyDeliver {
			h := e.HoldReason
			d.HoldReason = &h
		}
		if e.Ledger != nil && e.Ledger.State == "acked" && e.Ledger.DeliveredContentRev > 0 {
			v := e.Ledger.DeliveredContentRev
			d.DeviceContentRev = &v
		}
		seq := e.ChangeSeq
		if seq < 1 {
			seq = 1
		}
		m.Entries = append(m.Entries, ManifestEntry{Entry: "book", BookID: r.BookID, ChangeSeq: seq, Rev: r.Rev, ContentRev: r.ContentRev,
			MetadataRev: r.MetadataRev, Metadata: r.Metadata, MetadataSHA: r.MetadataSHA256, Artifact: r.Artifact,
			DownloadPath: DownloadPath(r.BookID, r.Artifact, r.ContentRev), Cover: r.Cover, Delivery: d})
	}
	return m, nil
}

// RecordReadingState stores a device's reading state for a hub book. It
// returns false if the payload is identical to the stored one.
func (l *Library) RecordReadingState(q store.Queryer, deviceID, bookID string, rs ReadingState, raw string) (bool, error) {
	var prev string
	err := q.QueryRow(`SELECT raw_json FROM reading_states WHERE device_id = ? AND book_id = ?`, deviceID, bookID).Scan(&prev)
	if err == nil && prev == raw {
		return false, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	var seq int64
	_ = q.QueryRow(`SELECT COALESCE(MAX(received_seq), 0) + 1 FROM reading_states`).Scan(&seq)
	_, err = q.Exec(`INSERT INTO reading_states(device_id, book_id, status, progress, location_source, location_value, location_type, device_last_modified, received_seq, received_at, raw_json)
		VALUES (?, ?, ?, ?, ?, ?, '', '', ?, ?, ?)
		ON CONFLICT(device_id, book_id) DO UPDATE SET status = excluded.status, progress = excluded.progress, location_source = excluded.location_source,
		location_value = excluded.location_value, received_seq = excluded.received_seq, received_at = excluded.received_at, raw_json = excluded.raw_json`,
		deviceID, bookID, rs.Status, rs.Progress, rs.LocationSource, rs.LocationValue, seq, model.FormatTime(l.now()), raw)
	return err == nil, err
}
