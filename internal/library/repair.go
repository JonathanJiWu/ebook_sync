package library

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/cover"
	"github.com/JonathanJiWu/ebook_sync/internal/model"
	"github.com/JonathanJiWu/ebook_sync/internal/pipeline"
	"github.com/JonathanJiWu/ebook_sync/internal/store"
)

// ErrReplaced says that the file of a version is gone for good, and that the
// book has a newer version.
var ErrReplaced = errors.New("the file of this version is gone, and the book has a newer version")

// createdByRepair marks a version that a repair made.
const createdByRepair = "pipeline_fix"

// repairPause is the time before a repair that failed is tried again: a Kobo
// can ask for the same file several times in a row.
const repairPause = 10 * time.Minute

// failure is a repair that did not work.
type failure struct {
	at  time.Time
	err error
}

// OpenFile opens the file of a version of a book, for a Kobo or, without a
// deviceID, for the user. A file that is damaged or missing is repaired first.
func (l *Library) OpenFile(rec *model.RevisionRecord, deviceID string) (*os.File, error) {
	f, err := l.S.Blobs.OpenWhole(rec.Artifact.SHA256)
	if err == nil {
		return f, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	f, err = l.S.Blobs.OpenWhole(rec.Artifact.SHA256)
	if err == nil { // repaired for another request
		return f, nil
	}
	if !errors.Is(err, store.ErrDamaged) && !errors.Is(err, fs.ErrNotExist) {
		return nil, err // another program may have it open
	}
	err = l.tryRepair(rec)
	if errors.Is(err, ErrReplaced) && deviceID != "" {
		// The Kobo knows a file that is gone, so it gets the new one at the
		// next Sync, also where updates are held.
		_, dbErr := l.S.DB.Exec(`UPDATE books SET force_rev = current_rev WHERE book_id = ?`, rec.BookID)
		err = errors.Join(err, dbErr)
	}
	if err != nil {
		return nil, err
	}
	return l.S.Blobs.OpenWhole(rec.Artifact.SHA256)
}

// tryRepair is repair, but not right after it failed for the same file. It
// tells the user how it went.
func (l *Library) tryRepair(rec *model.RevisionRecord) error {
	sum := rec.Artifact.SHA256
	if f, ok := l.unrepaired[sum]; ok && l.Now().Sub(f.at) < repairPause {
		return f.err
	}
	delete(l.unrepaired, sum)
	err := l.repair(rec)
	switch {
	case err == nil:
		l.Event("", rec.BookID, "file_repaired", "")
	case errors.Is(err, ErrReplaced):
	default:
		l.Event("", rec.BookID, "file_damaged", "%v", err)
	}
	if err != nil {
		if l.unrepaired == nil {
			l.unrepaired = map[string]failure{}
		}
		l.unrepaired[sum] = failure{l.Now(), err}
	}
	l.Changed()
	return err
}

// repair makes the files of a version again from the book's original, and
// stores those that are damaged or missing. The converter makes the same file
// from the same book every time, so that the Kobos notice nothing. But a file
// that an older ebook_sync made can come out differently now: then it becomes a
// new version, and repair returns ErrReplaced.
func (l *Library) repair(rec *model.RevisionRecord) error {
	if errors.Is(l.S.Blobs.Verify(rec.Artifact.SHA256), store.ErrDamaged) {
		if err := l.S.Blobs.SetAside(rec.Artifact.SHA256); err != nil {
			return err
		}
	}
	made, err := l.madeFor(rec)
	if err != nil {
		return err
	}
	for _, m := range made {
		files, err := l.convertAgain(m)
		if err != nil {
			return err
		}
		if files[rec.Artifact.SHA256] == nil {
			continue
		}
		if rec.Cover != nil && rec.Cover.Generated {
			if c, err := cover.Generate(rec.Metadata.Title, strings.Join(rec.Metadata.AuthorNames(), ", ")); err == nil {
				files[c.SHA256] = c.JPEG
			}
		}
		for _, sum := range filesOf(rec) {
			if files[sum] != nil {
				if _, err := l.S.Blobs.Put(files[sum]); err != nil {
					return err
				}
			}
		}
		return nil
	}

	b, err := l.Book(nil, rec.BookID)
	if err != nil {
		return err
	}
	if b.Rec.Artifact.SHA256 != rec.Artifact.SHA256 {
		return ErrReplaced
	}
	if b.Status != "active" {
		return errors.New("the book is not in the library")
	}
	req, err := l.original(b.Rec)
	if err != nil {
		return err
	}
	req.CreatedBy = createdByRepair
	r, err := l.analyze(req)
	if err != nil {
		return err
	}
	res, err := l.publishBuild(r, req, b.BookID, true, nil)
	if err != nil {
		return err
	}
	if res.Outcome == OutcomeDuplicate { // it is the same after all
		return nil
	}
	l.Event("", b.BookID, "file_repaired", "version %d", res.Rev)
	return ErrReplaced
}

// madeFor returns the versions for which a version's file was made, newest
// first: a change of the title, for example, keeps the file.
func (l *Library) madeFor(rec *model.RevisionRecord) ([]*model.RevisionRecord, error) {
	rows, err := l.S.DB.Query(`SELECT record_json FROM revisions WHERE book_id = ? AND artifact_sha256 = ? ORDER BY rev DESC`,
		rec.BookID, rec.Artifact.SHA256)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.RevisionRecord
	for rows.Next() {
		var js string
		if err := rows.Scan(&js); err != nil {
			return nil, err
		}
		var m model.RevisionRecord
		if err := json.Unmarshal([]byte(js), &m); err != nil {
			return nil, err
		}
		if m.ArtifactRebuilt {
			out = append(out, &m)
		}
	}
	return out, rows.Err()
}

// convertAgain converts the original of a version once more, with the details
// the book had then. It returns the files that come out, by their sums.
func (l *Library) convertAgain(m *model.RevisionRecord) (map[string][]byte, error) {
	req, err := l.original(m)
	if err != nil {
		return nil, err
	}
	r, err := l.analyze(req)
	if err != nil {
		return nil, err
	}
	r.Metadata = m.Metadata
	art, err := r.Build(m.BookID, m.Artifact.Format == model.FormatEPUB)
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{m.Source.SHA256: req.Data, store.SHA256Hex(art.Data): art.Data}
	for _, b := range r.Text.Blobs {
		files[store.SHA256Hex(b)] = b
	}
	if r.Cover != nil {
		files[r.Cover.SHA256] = r.Cover.JPEG
	}
	return files, nil
}

// original returns the request that adds the original file of a version again.
func (l *Library) original(rec *model.RevisionRecord) (IngestRequest, error) {
	data, err := l.S.Blobs.Get(rec.Source.SHA256)
	if errors.Is(err, store.ErrDamaged) || errors.Is(err, fs.ErrNotExist) {
		err = errors.New("the original file of this book is damaged or missing. Add the book again to repair it")
	}
	return IngestRequest{Data: data, Filename: rec.Source.OriginalFilename, UpdateOf: rec.BookID,
		TxtEncoding: rec.Source.FormatDetails.TxtEncoding}, err
}

// analyze is the first half of the conversion of a file.
func (l *Library) analyze(req IngestRequest) (*pipeline.Result, error) {
	opt := l.Opt
	opt.TxtEncoding = req.TxtEncoding
	return pipeline.Analyze(req.Data, req.Filename, opt)
}

// mend repairs the stored files of a version whose original has arrived again.
// It reports whether any was damaged or missing.
func (l *Library) mend(bookID string, rev int, original []byte) (bool, error) {
	rec, err := l.Revision(nil, bookID, rev)
	if err != nil {
		return false, err
	}
	damaged := func() bool {
		return slices.ContainsFunc(filesOf(rec), func(sum string) bool { return l.S.Blobs.Verify(sum) != nil })
	}
	if !damaged() {
		return false, nil
	}
	if _, err := l.S.Blobs.Put(original); err != nil {
		return true, err
	}
	delete(l.unrepaired, rec.Artifact.SHA256)
	if damaged() {
		err = l.tryRepair(rec)
	}
	switch {
	case errors.Is(err, ErrReplaced):
		err = nil
	case err == nil && damaged():
		err = fmt.Errorf("the cover you chose is damaged. Choose the picture again")
	}
	return true, err
}

// filesOf lists the sums of the stored files that a version needs.
func filesOf(rec *model.RevisionRecord) []string {
	out := []string{rec.Source.SHA256, rec.Artifact.SHA256}
	if rec.Cover != nil {
		out = append(out, rec.Cover.SHA256)
	}
	for _, s := range rec.ContentFingerprint.Spine {
		out = append(out, s.ParagraphHashesBlob)
	}
	return out
}
