package gateway

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/JonathanJiWu/ebook_sync/internal/library"
)

// hubLibrary answers /v1/library/<hub book id>[/...] locally; these never
// reach the store.
func (g *Gateway) hubLibrary(w http.ResponseWriter, r *http.Request, dev *Device, bookID string, rest []string) {
	switch {
	case len(rest) == 0 && r.Method == http.MethodDelete:
		g.removedOnKobo(w, dev, bookID)
	case len(rest) == 1 && rest[0] == "metadata" && r.Method == http.MethodGet:
		b, err := g.L.Book(nil, bookID)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"Error": "Not found"})
			return
		}
		writeJSON(w, http.StatusOK, []koboMetadata{g.metadata(b, dev.Base)})
	case len(rest) == 1 && rest[0] == "state" && r.Method == http.MethodGet:
		g.getState(w, dev, bookID)
	case len(rest) == 1 && rest[0] == "state" && r.Method == http.MethodPut:
		g.putState(w, r, dev, bookID)
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"Error": "Not found"})
	}
}

// removedOnKobo records "Remove from My Books" on the device (CR6). The
// book is never resent automatically; "Send again" clears it.
func (g *Gateway) removedOnKobo(w http.ResponseWriter, dev *Device, bookID string) {
	if err := g.S.Tx(context.Background(), func(tx *sql.Tx) error { return library.RemovedOnKobo(tx, dev.ID, bookID, g.nowString()) }); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"Error": "internal error"})
		return
	}
	g.L.Event(dev.ID, bookID, "removed_on_kobo", "removed from My Books on the Kobo")
	g.L.Changed()
	writeBody(w, http.StatusOK, "", nil) // plan sections 5.5 and 5.9: always 200
}

func (g *Gateway) getState(w http.ResponseWriter, dev *Device, bookID string) {
	var raw string
	err := g.S.DB.QueryRow(`SELECT raw_json FROM reading_states WHERE device_id = ? AND book_id = ?`, dev.ID, bookID).Scan(&raw)
	if err == nil && json.Valid([]byte(raw)) {
		writeBody(w, http.StatusOK, jsonType, []byte("["+raw+"]"))
		return
	}
	b, err := g.L.Book(nil, bookID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"Error": "Not found"})
		return
	}
	writeJSON(w, http.StatusOK, []any{defaultReadingState(b)})
}

// koboState is the part of a Kobo ReadingState the hub reads.
type koboState struct {
	StatusInfo *struct {
		Status string `json:"Status"`
	} `json:"StatusInfo"`
	CurrentBookmark *struct {
		ProgressPercent float64 `json:"ProgressPercent"`
		Location        *struct {
			Value  string `json:"Value"`
			Type   string `json:"Type"`
			Source string `json:"Source"`
		} `json:"Location"`
	} `json:"CurrentBookmark"`
}

// putState mirrors a reading state the device reports (plan section 5.4).
// Partial updates are merged into the stored state, top-level key by key.
func (g *Gateway) putState(w http.ResponseWriter, r *http.Request, dev *Device, bookID string) {
	var body struct {
		ReadingStates []map[string]json.RawMessage `json:"ReadingStates"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil || len(body.ReadingStates) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"Error": "bad request"})
		return
	}
	in := body.ReadingStates[0]
	now := g.nowString()
	var prevStatus string
	var changed bool
	var st library.ReadingState
	err := g.S.Tx(context.Background(), func(tx *sql.Tx) error {
		merged := map[string]json.RawMessage{}
		var prev string
		err := tx.QueryRow(`SELECT raw_json, status FROM reading_states WHERE device_id = ? AND book_id = ?`, dev.ID, bookID).Scan(&prev, &prevStatus)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if prev != "" {
			_ = json.Unmarshal([]byte(prev), &merged)
		}
		for k, v := range in {
			merged[k] = v
		}
		id, _ := json.Marshal(bookID)
		merged["EntitlementId"] = id
		raw, err := json.Marshal(merged)
		if err != nil {
			return err
		}
		var ks koboState
		_ = json.Unmarshal(raw, &ks)
		if ks.StatusInfo != nil {
			st.Status = ks.StatusInfo.Status
		}
		if ks.CurrentBookmark != nil {
			st.Progress = ks.CurrentBookmark.ProgressPercent / 100
			if loc := ks.CurrentBookmark.Location; loc != nil {
				st.LocationSource, st.LocationValue = loc.Source, loc.Value
			}
		}
		if err := library.ImplicitAck(tx, dev.ID, bookID, 0, now); err != nil {
			return err
		}
		changed, err = g.L.RecordReadingState(tx, dev.ID, bookID, st, string(raw))
		if err != nil {
			return err
		}
		if st.Status == "Reading" {
			_, err = tx.Exec(`UPDATE device_books SET opened_at = COALESCE(opened_at, ?) WHERE device_id = ? AND book_id = ?`, now, dev.ID, bookID)
		}
		return err
	})
	if err != nil {
		g.log.Error("state: record", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"Error": "internal error"})
		return
	}
	if changed && st.Status != prevStatus && st.Status != "" {
		g.L.Event(dev.ID, bookID, "reading_status", "%s", st.Status)
	}
	if changed {
		g.L.Changed()
	}
	ok := map[string]string{"Result": "Success"}
	writeJSON(w, http.StatusOK, map[string]any{
		"RequestResult": "Success",
		"UpdateResults": []any{map[string]any{
			"EntitlementId":         bookID,
			"CurrentBookmarkResult": ok,
			"StatisticsResult":      ok,
			"StatusInfoResult":      ok,
		}},
	})
}
