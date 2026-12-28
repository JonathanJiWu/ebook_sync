package gateway

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/JonathanJiWu/ebook_sync/internal/library"
)

// Sync token (plan section 5.6), opaque to Nickel:
//
//	ebs1.<base64url(JSON)>.<base64url(HMAC-SHA256(device key, JSON))>
//
// Presenting the token of response n acknowledges hub batch n.
type syncToken struct {
	V         int     `json:"v"`
	Dev       string  `json:"dev"`
	Sess      string  `json:"sess"`
	Batch     *string `json:"batch"`
	NewInSess int     `json:"new_in_sess"`
	Pages     int     `json:"pages,omitempty"` // hub pages sent in this session
	Store     *string `json:"store"`
	Cont      bool    `json:"cont"` // the response carrying this token said "continue"
}

const tokenPrefix = "ebs1."

type tokenKind int

const (
	tokNone    tokenKind = iota // no token: a new or reset device
	tokForeign                  // not ours: Kobo's raw token, the store part
	tokInvalid                  // ours, but forged, corrupt or for another device
	tokValid
)

var b64 = base64.RawURLEncoding

func encodeToken(key []byte, t syncToken) string {
	payload, _ := json.Marshal(t)
	mac := hmac.New(sha256.New, key)
	mac.Write(payload)
	return tokenPrefix + b64.EncodeToString(payload) + "." + b64.EncodeToString(mac.Sum(nil))
}

func decodeToken(key []byte, deviceID, raw string) (tokenKind, syncToken) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return tokNone, syncToken{}
	}
	rest, ok := strings.CutPrefix(raw, tokenPrefix)
	if !ok {
		return tokForeign, syncToken{}
	}
	p, s, ok := strings.Cut(rest, ".")
	if !ok {
		return tokInvalid, syncToken{}
	}
	payload, err1 := b64.DecodeString(p)
	sig, err2 := b64.DecodeString(s)
	if err1 != nil || err2 != nil {
		return tokInvalid, syncToken{}
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(payload)
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return tokInvalid, syncToken{}
	}
	var t syncToken
	if json.Unmarshal(payload, &t) != nil || t.V != 1 || t.Dev != deviceID || t.Sess == "" {
		return tokInvalid, syncToken{}
	}
	return tokValid, t
}

// earlierToken reads a token that the Kobo got when it was paired before. With
// it, the Kobo still holds what it held then, and the ledger says what that
// is (see library.TakeOver). The batch that it acknowledges is not one of this
// pairing: what was in it is sent again, with addresses that work.
func (g *Gateway) earlierToken(dev *Device, raw string) (tokenKind, syncToken) {
	rows, err := g.S.DB.Query(`SELECT device_id, hmac_key FROM devices WHERE serial != ''
		AND serial = (SELECT serial FROM devices WHERE device_id = ?1) AND device_id != ?1`, dev.ID)
	if err != nil {
		return tokInvalid, syncToken{}
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var key []byte
		if rows.Scan(&id, &key) != nil {
			continue
		}
		if kind, tok := decodeToken(key, id, raw); kind == tokValid {
			return kind, tok
		}
	}
	return tokInvalid, syncToken{}
}

func randomID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return b64.EncodeToString(b[:])
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// sync handles GET /v1/library/sync. A page carries either one hub batch
// or one store page, never both: hub pages are served without waiting for
// the store, and the store is asked on the page where the hub has nothing
// to send, so a slow or unreachable store delays one page per session.
func (g *Gateway) sync(w http.ResponseWriter, r *http.Request, dev *Device) {
	mu := g.deviceLock(dev.ID)
	mu.Lock()
	defer mu.Unlock()
	now := g.nowString()
	raw := r.Header.Get("X-Kobo-Synctoken")
	kind, tok := decodeToken(dev.HMACKey, dev.ID, raw)
	if kind == tokInvalid {
		kind, tok = g.earlierToken(dev, raw)
	}

	storeTok := ""
	sess, newIn, pages, newSession := "", 0, 0, true
	var events [][2]string
	err := g.S.Tx(r.Context(), func(tx *sql.Tx) error {
		switch kind {
		case tokValid:
			if tok.Store != nil {
				storeTok = *tok.Store
			}
			if tok.Batch != nil {
				ok, err := library.AckBatch(tx, dev.ID, *tok.Batch, now)
				if err != nil {
					return err
				}
				if ok {
					events = append(events, [2]string{"batch_acked", *tok.Batch})
				}
			}
			// Batches sent after the one acknowledged never arrived: their
			// contents are recomputed below.
			res, err := tx.Exec(`UPDATE sync_batches SET discarded = 1 WHERE device_id = ? AND acked_at IS NULL AND discarded = 0`, dev.ID)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				events = append(events, [2]string{"batch_lost", "a response did not reach the Kobo; resending"})
			}
			if tok.Cont {
				sess, newIn, pages, newSession = tok.Sess, tok.NewInSess, tok.Pages, false
			}
		case tokForeign, tokNone:
			if kind == tokForeign {
				storeTok = raw
			}
			if !library.LedgerEmpty(tx, dev.ID) {
				events = append(events, [2]string{"device_reset", "the Kobo no longer knows the hub's books; delivering them again"})
				return library.ResetLedger(tx, dev.ID)
			}
			_, err := tx.Exec(`UPDATE sync_batches SET discarded = 1 WHERE device_id = ? AND acked_at IS NULL`, dev.ID)
			return err
		case tokInvalid:
			events = append(events, [2]string{"bad_token", "unreadable sync token; full reconcile"})
			return library.ResetLedger(tx, dev.ID)
		}
		return nil
	})
	if err != nil {
		g.log.Error("sync: acknowledge", "device", dev.ID, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"Error": "internal error"})
		return
	}
	for _, e := range events {
		g.L.Event(dev.ID, "", e[0], "%s", e[1])
	}
	if newSession {
		sess, newIn = randomID(), 0
	}
	_, _ = g.S.DB.Exec(`UPDATE devices SET last_sync_at = ? WHERE device_id = ?`, now, dev.ID)

	st, err := g.L.DeviceState(nil, dev.ID)
	if err != nil {
		g.log.Error("sync: device state", "device", dev.ID, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"Error": "internal error"})
		return
	}
	picks, newCount := g.pick(st, newIn)
	if len(picks) > 0 && pages >= g.cfg.MaxHubPages {
		// A safety stop: one Sync never runs on past MaxHubPages hub pages,
		// whatever the hub has to send, so the Kobo is never kept syncing.
		// The rest goes with the next Sync.
		if pages == g.cfg.MaxHubPages {
			g.L.Event(dev.ID, "", "sync_paused", "sent %d pages in one Sync; the rest comes with the next Sync", pages)
			pages++ // noted once per session
		}
		picks, newCount = nil, 0
	}
	if len(picks) > 0 {
		envs, ledger := g.envelopes(picks, dev)
		batchID := randomID()
		lj, _ := json.Marshal(ledger)
		ej, _ := json.Marshal(envs)
		_, err := g.S.DB.Exec(`INSERT INTO sync_batches(batch_id, device_id, session_id, seq, envelopes_json, created_at)
			VALUES (?, ?, ?, (SELECT COALESCE(MAX(seq), 0) + 1 FROM sync_batches WHERE device_id = ?), ?, ?)`,
			batchID, dev.ID, sess, dev.ID, string(lj), now)
		if err != nil {
			g.log.Error("sync: record batch", "device", dev.ID, "err", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"Error": "internal error"})
			return
		}
		nt := syncToken{V: 1, Dev: dev.ID, Sess: sess, Batch: &batchID, NewInSess: newIn + newCount, Pages: pages + 1, Store: strPtr(storeTok), Cont: true}
		h := w.Header()
		h.Set("X-Kobo-Synctoken", encodeToken(dev.HMACKey, nt))
		h.Set("X-Kobo-Sync", "continue")
		writeBody(w, http.StatusOK, jsonType, ej)
		g.L.Event(dev.ID, "", "batch_sent", "%d change(s)", len(picks))
		return
	}

	// The hub has nothing to send: this page belongs to the store.
	page, status := g.storeSync(r, storeTok)
	if status == http.StatusUnauthorized {
		// Pass the 401 through so Nickel refreshes its store credentials and
		// retries with the same token.
		writeJSON(w, http.StatusUnauthorized, map[string]string{"Error": "Unauthorized"})
		return
	}
	body := []byte("[]")
	more := false
	if page != nil {
		body, more = page.Body, page.More
		if page.Token != "" {
			storeTok = page.Token
		}
		for k, v := range page.Headers {
			w.Header()[k] = v
		}
	}
	nt := syncToken{V: 1, Dev: dev.ID, Sess: sess, NewInSess: newIn, Pages: pages, Store: strPtr(storeTok), Cont: more}
	h := w.Header()
	h.Set("X-Kobo-Synctoken", encodeToken(dev.HMACKey, nt))
	if more {
		h.Set("X-Kobo-Sync", "continue")
	}
	writeBody(w, http.StatusOK, jsonType, body)
}

type pickItem struct {
	kind string
	seq  int64
	id   string
	row  *library.Row  // nil for a removal of a book that no longer exists
	book *library.Book // read once the item is chosen
}

// pick chooses the next hub batch: removals, then content updates, then
// metadata updates, then new books, oldest change first, at most
// MaxEnvelopes, with new books limited per session. A book whose record
// cannot be read is passed over: the others need not wait for it.
func (g *Gateway) pick(st *library.DeviceState, newIn int) ([]pickItem, int) {
	var rem, con, met, nw []pickItem
	for _, r := range st.Removals {
		rem = append(rem, pickItem{kind: library.EnvRemove, seq: r.ChangeSeq, id: r.BookID, row: r.Book})
	}
	for _, e := range st.Entries {
		if e.Policy != library.PolicyDeliver {
			continue
		}
		switch {
		case e.NeedsNew:
			nw = append(nw, pickItem{kind: library.EnvNew, seq: e.ChangeSeq, id: e.Book.BookID, row: e.Book})
		case e.NeedsContent:
			con = append(con, pickItem{kind: library.EnvContent, seq: e.ChangeSeq, id: e.Book.BookID, row: e.Book})
		case e.NeedsMetadata:
			met = append(met, pickItem{kind: library.EnvMetadata, seq: e.ChangeSeq, id: e.Book.BookID, row: e.Book})
		}
	}
	var out []pickItem
	newCount := 0
	for _, list := range [][]pickItem{rem, con, met, nw} {
		sort.SliceStable(list, func(i, j int) bool {
			if list[i].seq != list[j].seq {
				return list[i].seq < list[j].seq
			}
			return list[i].id < list[j].id
		})
		for _, it := range list {
			if len(out) >= g.cfg.MaxEnvelopes {
				return out, newCount
			}
			if it.kind == library.EnvNew && newIn+newCount >= g.NewBookCap() {
				break
			}
			if it.row != nil {
				b, err := g.L.Read(nil, it.row)
				if err != nil {
					g.log.Error("sync: a book cannot be read", "book", it.id, "err", err)
				}
				it.book = b
			}
			switch {
			case it.book != nil:
			case it.kind == library.EnvRemove:
				it.book = deletedBook(it.id, g.nowString())
			default:
				continue
			}
			if it.kind == library.EnvNew {
				newCount++
			}
			out = append(out, it)
		}
	}
	return out, newCount
}

// envelopes renders a batch as Kobo sync envelopes, and as the ledger
// changes its acknowledgment will apply.
func (g *Gateway) envelopes(picks []pickItem, dev *Device) ([]any, []library.LedgerEnvelope) {
	envs := make([]any, 0, len(picks))
	led := make([]library.LedgerEnvelope, 0, len(picks))
	for _, p := range picks {
		b := p.book
		if p.kind == library.EnvRemove {
			led = append(led, library.LedgerEnvelope{BookID: b.BookID, Kind: library.EnvRemove})
			envs = append(envs, changedEntitlement{koboBook{BookEntitlement: entitlement(b, true), BookMetadata: g.metadata(b, dev.Base)}})
			continue
		}
		kb := koboBook{BookEntitlement: entitlement(b, false), BookMetadata: g.metadata(b, dev.Base)}
		if p.kind == library.EnvNew {
			envs = append(envs, newEntitlement{kb})
		} else {
			envs = append(envs, changedEntitlement{kb})
		}
		led = append(led, library.LedgerEnvelope{BookID: b.BookID, Kind: p.kind, Rev: b.CurrentRev,
			ContentRev: b.Rec.ContentRev, MetadataRev: b.Rec.MetadataRev})
	}
	return envs, led
}

// storePage is one page of the store's own sync.
type storePage struct {
	Body    []byte
	Token   string
	More    bool
	Headers http.Header // other x-kobo-* headers to pass through
}

// storeSync asks the Kobo store for its next sync page. It returns nil on
// any failure, so the hub's part still works when the store is down.
func (g *Gateway) storeSync(r *http.Request, storeTok string) (*storePage, int) {
	if r.Header.Get("Authorization") == "" {
		return nil, 0
	}
	ctx, cancel := context.WithTimeout(r.Context(), g.cfg.UpstreamTimeout)
	defer cancel()
	req := g.upstreamRequest(ctx, r, http.MethodGet, "/v1/library/sync", nil)
	req.Header.Del("X-Kobo-Synctoken")
	if storeTok != "" {
		req.Header.Set("X-Kobo-Synctoken", storeTok)
	}
	resp, err := g.client.Do(req)
	if err != nil {
		g.log.Warn("store sync failed", "err", err)
		return nil, 0
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, http.StatusUnauthorized
	}
	if resp.StatusCode != http.StatusOK {
		g.log.Warn("store sync failed", "status", resp.StatusCode)
		return nil, resp.StatusCode
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, 0
	}
	var arr []json.RawMessage
	if json.Unmarshal(body, &arr) != nil {
		g.log.Warn("store sync returned something other than a JSON array")
		return nil, 0
	}
	if bytes.TrimSpace(body)[0] != '[' {
		return nil, 0
	}
	p := &storePage{Body: body, Token: resp.Header.Get("X-Kobo-Synctoken"), More: resp.Header.Get("X-Kobo-Sync") == "continue",
		Headers: http.Header{}}
	for k, v := range resp.Header {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "x-kobo-") && lk != "x-kobo-synctoken" && lk != "x-kobo-sync" {
			p.Headers[k] = v
		}
	}
	return p, http.StatusOK
}
