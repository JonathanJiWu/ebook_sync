package gateway

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/cover"
	"github.com/JonathanJiWu/ebook_sync/internal/library"
)

// countingWriter records the status and body bytes of a response.
type countingWriter struct {
	http.ResponseWriter
	status int
	n      int64
}

func (c *countingWriter) WriteHeader(s int) {
	if c.status == 0 {
		c.status = s
	}
	c.ResponseWriter.WriteHeader(s)
}

func (c *countingWriter) Write(b []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	n, err := c.ResponseWriter.Write(b)
	c.n += int64(n)
	return n, err
}

// download serves GET/HEAD /dl/<book_id>/<content_rev>/<hash16>.<ext>
// (plan section 5.8). URLs are immutable: one URL, one set of bytes.
func (g *Gateway) download(w http.ResponseWriter, r *http.Request, dev *Device, seg []string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"Error": "method not allowed"})
		return
	}
	if len(seg) != 3 {
		writeJSON(w, http.StatusNotFound, map[string]string{"Error": "Not found"})
		return
	}
	bookID := seg[0]
	crev, err := strconv.Atoi(seg[1])
	if err != nil || crev < 1 {
		writeJSON(w, http.StatusNotFound, map[string]string{"Error": "Not found"})
		return
	}
	rec, err := g.L.RevisionByContent(nil, bookID, crev)
	if err != nil || library.DownloadPath(bookID, rec.Artifact, crev) != "/dl/"+strings.Join(seg, "/") {
		writeJSON(w, http.StatusNotFound, map[string]string{"Error": "Not found"})
		return
	}
	sum := rec.Artifact.SHA256
	f, err := g.S.Blobs.Open(sum)
	if err != nil {
		g.log.Error("download: artifact missing", "book", bookID, "sha256", sum, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"Error": "The book file is missing on the computer."})
		return
	}
	defer f.Close()
	if !g.verifyBlob(sum, f) {
		g.quarantine(sum)
		g.L.Event(dev.ID, bookID, "artifact_corrupt", "content_rev %d failed its hash check and was quarantined", crev)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"Error": "The book file is damaged on the computer."})
		return
	}
	h := w.Header()
	h.Set("ETag", `"sha256:`+sum+`"`)
	h.Set("Accept-Ranges", "bytes")
	h.Set("Cache-Control", "private, max-age=31536000, immutable")
	h.Set("Content-Type", "application/epub+zip")
	cw := &countingWriter{ResponseWriter: w}
	http.ServeContent(cw, r, "", time.Time{}, f)
	if r.Method == http.MethodGet {
		g.recordDownload(dev, bookID, crev, rec.Artifact.Size, cw)
	}
}

// verifyBlob checks a blob's hash once per process before serving it, so a
// damaged file is never sent.
func (g *Gateway) verifyBlob(sum string, f *os.File) bool {
	if _, ok := g.verified.Load(sum); ok {
		return true
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return false
	}
	if hex.EncodeToString(h.Sum(nil)) != sum {
		return false
	}
	g.verified.Store(sum, struct{}{})
	return true
}

func (g *Gateway) quarantine(sum string) {
	p := g.S.Blobs.Path(sum)
	_ = os.Rename(p, p+".corrupt")
}

// recordDownload tracks which byte ranges of an artifact a device fetched:
// all bytes served means the book is on the Kobo.
func (g *Gateway) recordDownload(dev *Device, bookID string, crev int, size int64, cw *countingWriter) {
	var start int64
	switch cw.status {
	case http.StatusOK:
	case http.StatusPartialContent:
		cr := cw.Header().Get("Content-Range")
		if _, err := fmt.Sscanf(cr, "bytes %d-", &start); err != nil {
			return // multipart range response: not tracked
		}
	default:
		return
	}
	want, _ := strconv.ParseInt(cw.Header().Get("Content-Length"), 10, 64)
	now := g.nowString()
	complete := false
	err := g.S.Tx(context.Background(), func(tx *sql.Tx) error {
		if _, err := library.ImplicitAck(tx, dev.ID, bookID, now); err != nil {
			return err
		}
		var rangesJSON string
		var dlRev sql.NullInt64
		err := tx.QueryRow(`SELECT download_ranges, download_content_rev FROM device_books WHERE device_id = ? AND book_id = ?`,
			dev.ID, bookID).Scan(&rangesJSON, &dlRev)
		if err != nil {
			return nil // never announced to this device: nothing to track
		}
		var ranges [][2]int64
		if dlRev.Valid && int(dlRev.Int64) == crev {
			_ = json.Unmarshal([]byte(rangesJSON), &ranges)
		}
		if cw.n > 0 {
			ranges = mergeRanges(append(ranges, [2]int64{start, start + cw.n}))
		}
		complete = len(ranges) == 1 && ranges[0][0] == 0 && ranges[0][1] >= size
		interrupted := cw.n < want
		rj, _ := json.Marshal(ranges)
		state := "partial"
		switch {
		case complete:
			state = "complete"
		case interrupted:
			state = "interrupted"
		}
		_, err = tx.Exec(`UPDATE device_books SET download_content_rev = ?, download_ranges = ?, download_state = ?,
			downloaded_content_rev = CASE WHEN ? THEN ? ELSE downloaded_content_rev END,
			downloaded_at = CASE WHEN ? THEN ? ELSE downloaded_at END,
			interrupted_count = interrupted_count + ?
			WHERE device_id = ? AND book_id = ?`,
			crev, string(rj), state, complete, crev, complete, now, boolInt(interrupted && !complete), dev.ID, bookID)
		return err
	})
	if err != nil {
		g.log.Error("download: record progress", "err", err)
		return
	}
	if complete {
		g.L.Event(dev.ID, bookID, "downloaded", "content_rev %d is on the Kobo", crev)
	} else if cw.n < want {
		g.L.Event(dev.ID, bookID, "download_interrupted", "%d of %d bytes", cw.n, want)
	}
	g.L.Changed()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func mergeRanges(r [][2]int64) [][2]int64 {
	sort.Slice(r, func(i, j int) bool { return r[i][0] < r[j][0] })
	var out [][2]int64
	for _, x := range r {
		if n := len(out); n > 0 && x[0] <= out[n-1][1] {
			out[n-1][1] = max(out[n-1][1], x[1])
			continue
		}
		out = append(out, x)
	}
	return out
}

// coverCache keeps recently resized covers.
type coverCache struct {
	mu    sync.Mutex
	max   int
	order []string
	data  map[string][]byte
}

func (c *coverCache) get(key string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	b, ok := c.data[key]
	return b, ok
}

func (c *coverCache) put(key string, b []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.data == nil {
		c.data = map[string][]byte{}
	}
	if _, ok := c.data[key]; ok {
		return
	}
	if len(c.order) >= c.max {
		delete(c.data, c.order[0])
		c.order = c.order[1:]
	}
	c.order = append(c.order, key)
	c.data[key] = b
}

// cover serves /img/<ImageId>/<w>/<h>/<quality>/<greyscale>/image.jpg and
// /img/<ImageId>/<w>/<h>/false/image.jpg: hub covers from the library,
// store covers by redirect to the store's image CDN [H7].
func (g *Gateway) cover(w http.ResponseWriter, r *http.Request, seg []string) {
	if (len(seg) != 5 && len(seg) != 6) || seg[len(seg)-1] != "image.jpg" {
		writeJSON(w, http.StatusNotFound, map[string]string{"Error": "Not found"})
		return
	}
	id := seg[0]
	wd, err1 := strconv.Atoi(seg[1])
	ht, err2 := strconv.Atoi(seg[2])
	if err1 != nil || err2 != nil || wd < 0 || ht < 0 || wd > 4000 || ht > 4000 {
		writeJSON(w, http.StatusNotFound, map[string]string{"Error": "Not found"})
		return
	}
	_, coverSHA, err := g.L.BookIDForCover(id)
	if err != nil {
		tmpl := g.imageTemplate(len(seg) == 6)
		rep := []string{"{ImageId}", id, "{Width}", seg[1], "{Height}", seg[2]}
		if len(seg) == 6 {
			rep = append(rep, "{Quality}", seg[3], "{IsGreyscale}", seg[4])
		}
		http.Redirect(w, r, strings.NewReplacer(rep...).Replace(tmpl), http.StatusFound)
		return
	}
	key := fmt.Sprintf("%s/%d/%d", coverSHA, wd, ht)
	data, ok := g.covers.get(key)
	if !ok {
		orig, err := g.S.Blobs.Get(coverSHA)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"Error": "Not found"})
			return
		}
		if data, err = cover.Resize(orig, wd, ht); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"Error": "cover"})
			return
		}
		g.covers.put(key, data)
	}
	h := w.Header()
	h.Set("Content-Type", "image/jpeg")
	h.Set("Cache-Control", "private, max-age=31536000, immutable")
	h.Set("Content-Length", strconv.Itoa(len(data)))
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}
