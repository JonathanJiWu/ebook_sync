package library

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/JonathanJiWu/ebook_sync/internal/epub"
	"github.com/JonathanJiWu/ebook_sync/internal/jcs"
	"github.com/JonathanJiWu/ebook_sync/internal/model"
	"github.com/JonathanJiWu/ebook_sync/internal/pipeline"
	"github.com/JonathanJiWu/ebook_sync/internal/txt"
)

func decodePreview(sample []byte, enc string) (string, error) {
	s, err := txt.Decode(sample, enc)
	if err != nil {
		return "", err
	}
	return strings.ToValidUTF8(s, ""), nil
}

// publishBuild builds the artifact for bookID and publishes it as a new
// revision (rev 1 for a new book), unless check finds a reason not to.
func (l *Library) publishBuild(r *pipeline.Result, req IngestRequest, bookID string, update bool, check func(*sql.Tx) error) (*IngestResult, error) {
	var parent *Book
	edits := []string{}
	var keepCover *model.Cover
	renderer := req.renderer
	if update {
		b, err := l.Book(nil, bookID)
		if err != nil {
			return nil, err
		}
		parent = b
		if edits, err = l.userEdits(parent.Rec); err != nil {
			return nil, err
		}
		keepCover = keepUserEdits(r, parent.Rec, edits)
		if renderer == "" {
			renderer = parent.RendererPref
		}
	}
	art, err := r.Build(bookID, renderer == "epub")
	if err != nil {
		return nil, err
	}
	metaSHA, err := jcs.SHA256(r.Metadata)
	if err != nil {
		return nil, err
	}
	idem := idempotencyKey(bookID, r.Source.SHA256, metaSHA, pipeline.Version, art.Format)
	// Only the current version makes this one a duplicate: an earlier one
	// is a version the user has asked to have back (by switching the
	// renderer, or by choosing "update" for its file).
	if parent != nil && parent.Rec.IdempotencyKey == idem && req.CreatedBy != createdByRepair {
		return &IngestResult{Outcome: OutcomeDuplicate, BookID: bookID, Rev: parent.CurrentRev, Message: "This version is already in your library."}, nil
	}
	// Store the files before the publishing transaction; one that no book
	// names is harmless.
	files := map[string][]byte{}
	put := func(data []byte) (string, error) {
		sum, err := l.S.Blobs.Put(data)
		files[sum] = data
		return sum, err
	}
	artSHA, err := put(art.Data)
	if err != nil {
		return nil, err
	}
	if _, err := put(req.Data); err != nil {
		return nil, err
	}
	for _, b := range r.Text.Blobs {
		if _, err := put(b); err != nil {
			return nil, err
		}
	}
	cover := keepCover
	if cover == nil && r.Cover != nil {
		if _, err := put(r.Cover.JPEG); err != nil {
			return nil, err
		}
		cover = &model.Cover{ImageID: CoverImageID(bookID, r.Cover.SHA256), SHA256: r.Cover.SHA256, Width: r.Cover.Width, Height: r.Cover.Height, Generated: r.Cover.Generated}
	}
	now := model.FormatTime(l.now())
	rec := &model.RevisionRecord{
		SchemaVersion:      model.SchemaVersion,
		BookID:             bookID,
		CreatedAt:          now,
		CreatedBy:          req.CreatedBy,
		IdempotencyKey:     idem,
		Source:             r.Source,
		Metadata:           r.Metadata,
		MetadataSHA256:     metaSHA,
		UserEdits:          edits,
		Artifact:           model.Artifact{Format: art.Format, Renderer: art.Renderer, SHA256: artSHA, Size: int64(len(art.Data))},
		ArtifactRebuilt:    true,
		Cover:              cover,
		ContentFingerprint: r.Text.Fingerprint,
		Pipeline:           model.PipelineInfo{Version: pipeline.Version, SpanAlgo: epub.SpanAlgo, Steps: art.Steps},
		Validation:         art.Validation,
		PushPolicy:         model.PushDeferIfReading,
		State:              model.StatePublished,
		StateChangedAt:     now,
	}
	rec.Source.OriginPathHint = OriginHint(req.OriginPath)
	if parent == nil {
		rec.Rev, rec.ContentRev, rec.MetadataRev = 1, 1, 1
		rec.ChangeKinds = []string{"initial"}
	} else {
		p := parent.Rec
		pr := p.Rev
		rec.Rev, rec.ParentRev = p.Rev+1, &pr
		if parent.PushPolicy != "" {
			rec.PushPolicy = parent.PushPolicy
		}
		contentChanged := p.Artifact.SHA256 != rec.Artifact.SHA256
		metaChanged := p.MetadataSHA256 != rec.MetadataSHA256
		coverChanged := coverSHA(p.Cover) != coverSHA(rec.Cover)
		if !contentChanged && !metaChanged && !coverChanged {
			return &IngestResult{Outcome: OutcomeDuplicate, BookID: bookID, Rev: p.Rev, Message: "Nothing changed: this version matches the current one."}, nil
		}
		rec.ContentRev, rec.MetadataRev = p.ContentRev, p.MetadataRev
		if contentChanged {
			rec.ContentRev++
			sameFormat := p.Artifact.Format == rec.Artifact.Format
			if !sameFormat {
				rec.ChangeKinds = append(rec.ChangeKinds, "renderer")
			}
			if sameFormat && p.Source.SHA256 == rec.Source.SHA256 { // the same book, converted anew
				rec.ChangeKinds = append(rec.ChangeKinds, "pipeline")
			} else {
				rec.ChangeKinds = append(rec.ChangeKinds, "content")
			}
			rec.DiffFromParent = epub.Diff(p.ContentFingerprint, rec.ContentFingerprint, p.ContentRev,
				p.Artifact.Format != rec.Artifact.Format, l.blobGetter())
		}
		if metaChanged || coverChanged {
			rec.MetadataRev++
		}
		if metaChanged {
			rec.ChangeKinds = append(rec.ChangeKinds, "metadata")
		}
		if coverChanged {
			rec.ChangeKinds = append(rec.ChangeKinds, "cover")
		}
		if !contentChanged {
			// Same artifact bytes: the text did not change.
			rec.DiffFromParent = epub.Diff(p.ContentFingerprint, rec.ContentFingerprint, p.ContentRev, false, l.blobGetter())
		}
	}
	rec.RevisionID = fmt.Sprintf("%s@%d", bookID, rec.Rev)
	if err := l.commit(rec, r.Text, req.OriginPath, req.renderer, identityRows(r), files, check); err != nil {
		return nil, err
	}
	msg := "Added to your library."
	if parent != nil {
		msg = fmt.Sprintf("Updated to version %d.", rec.Rev)
	}
	l.Event("", bookID, "published", "rev %d (%s) from %s", rec.Rev, strings.Join(rec.ChangeKinds, ", "), req.Filename)
	return &IngestResult{Outcome: OutcomePublished, BookID: bookID, Rev: rec.Rev, Message: msg}, nil
}

func coverSHA(c *model.Cover) string {
	if c == nil {
		return ""
	}
	return c.SHA256
}

func (l *Library) blobGetter() epub.BlobGetter {
	return func(sum string) []byte {
		b, err := l.S.Blobs.Get(sum)
		if err != nil {
			return nil
		}
		return b
	}
}

// identityRows are the identifiers stored for identity resolution.
func identityRows(r *pipeline.Result) [][2]string {
	if r == nil {
		return nil
	}
	return identityKeys(r)
}

// commit is the publish point: one transaction inserts the revision,
// supersedes the previous one, moves books.current_rev and appends a change.
// An empty originPath or renderer leaves the book's as it is. files are the
// files that were stored for the revision, by their sums. check, if there is
// one, has the last word before anything is written.
func (l *Library) commit(rec *model.RevisionRecord, text epub.TextFingerprint, originPath, renderer string, ids [][2]string, files map[string][]byte, check func(*sql.Tx) error) error {
	js, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	now := rec.CreatedAt
	authors := strings.Join(rec.Metadata.AuthorNames(), ", ")
	coverSum, coverID := "", ""
	if rec.Cover != nil {
		coverSum, coverID = rec.Cover.SHA256, rec.Cover.ImageID
	}
	return l.tx(func(tx *sql.Tx) error {
		if check != nil {
			if err := check(tx); err != nil {
				return err
			}
		}
		// A clean-up by another program, which deletes files only in a
		// transaction of its own, may have found one of them unused.
		for sum, data := range files {
			if !l.S.Blobs.Has(sum) {
				if _, err := l.S.Blobs.Put(data); err != nil {
					return err
				}
			}
		}
		if rec.Rev == 1 {
			if _, err := tx.Exec(`INSERT INTO books(book_id, status, current_rev, created_at, updated_at, origin_path, title, sort_title, authors)
				VALUES (?, 'active', 0, ?, ?, NULLIF(?, ''), ?, ?, ?)`, rec.BookID, now, now, originPath, rec.Metadata.Title, rec.Metadata.SortTitle, authors); err != nil {
				return err
			}
		} else {
			var cur int
			var active bool
			if err := tx.QueryRow(`SELECT current_rev, status = 'active' FROM books WHERE book_id = ?`, rec.BookID).Scan(&cur, &active); err != nil {
				return err
			}
			if cur != rec.Rev-1 || !active {
				return errOvertaken
			}
			if err := supersede(tx, rec.BookID, cur, now); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO revisions(book_id, rev, content_rev, metadata_rev, state, source_sha256, artifact_sha256, artifact_size,
			artifact_format, cover_sha256, cover_image_id, text_sha256, text_chars, minhash, idempotency_key, created_at, record_json)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), ?, ?, ?, ?, ?, ?)`,
			rec.BookID, rec.Rev, rec.ContentRev, rec.MetadataRev, rec.State, rec.Source.SHA256, rec.Artifact.SHA256, rec.Artifact.Size,
			rec.Artifact.Format, coverSum, coverID, rec.ContentFingerprint.OverallSHA256, text.Chars, epub.EncodeMinHash(text.MinHash),
			rec.IdempotencyKey, now, string(js)); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE books SET current_rev = ?, updated_at = ?, title = ?, sort_title = ?, authors = ?,
			origin_path = COALESCE(NULLIF(?, ''), origin_path), renderer_pref = COALESCE(NULLIF(?, ''), renderer_pref), metadata_push = 0
			WHERE book_id = ?`,
			rec.Rev, now, rec.Metadata.Title, rec.Metadata.SortTitle, authors, originPath, renderer, rec.BookID); err != nil {
			return err
		}
		if ids != nil {
			if _, err := tx.Exec(`DELETE FROM identifiers WHERE book_id = ?`, rec.BookID); err != nil {
				return err
			}
			for _, id := range ids {
				if _, err := tx.Exec(`INSERT OR IGNORE INTO identifiers(book_id, scheme, value) VALUES (?, ?, ?)`, rec.BookID, id[0], id[1]); err != nil {
					return err
				}
			}
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO identifiers(book_id, scheme, value) VALUES (?, 'ebsync_book_id', ?)`, rec.BookID, rec.BookID); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO changes(book_id, rev, kind, created_at) VALUES (?, ?, 'upsert', ?)`, rec.BookID, rec.Rev, now)
		return err
	})
}

// supersede marks the previous current revision superseded (its record too).
func supersede(tx *sql.Tx, bookID string, rev int, now string) error {
	var js string
	if err := tx.QueryRow(`SELECT record_json FROM revisions WHERE book_id = ? AND rev = ?`, bookID, rev).Scan(&js); err != nil {
		return err
	}
	var r model.RevisionRecord
	if err := json.Unmarshal([]byte(js), &r); err != nil {
		return err
	}
	if r.State != model.StatePublished {
		return nil
	}
	r.State, r.StateChangedAt = model.StateSuperseded, now
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE revisions SET state = ?, record_json = ? WHERE book_id = ? AND rev = ?`, r.State, string(b), bookID, rev)
	return err
}

// derive creates a revision from the current one without rebuilding the
// artifact (metadata edits, cover edits, rollbacks).
func (l *Library) derive(b *Book, mutate func(rec *model.RevisionRecord) error) (*model.RevisionRecord, error) {
	p := b.Rec
	raw, _ := json.Marshal(p)
	var rec model.RevisionRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, err
	}
	now := model.FormatTime(l.now())
	pr := p.Rev
	rec.Rev, rec.ParentRev = p.Rev+1, &pr
	rec.RevisionID = fmt.Sprintf("%s@%d", b.BookID, rec.Rev)
	rec.CreatedAt, rec.StateChangedAt = now, now
	rec.State = model.StatePublished
	rec.ArtifactRebuilt = false
	rec.DiffFromParent = nil
	rec.RollbackOfRev = nil
	rec.ChangeKinds = nil
	rec.Pipeline.Steps = []model.Step{{Step: "metadata_normalize", Status: "ok"}, {Step: "publish", Status: "ok"}}
	if err := mutate(&rec); err != nil {
		return nil, err
	}
	sha, err := jcs.SHA256(rec.Metadata)
	if err != nil {
		return nil, err
	}
	rec.MetadataSHA256 = sha
	rec.IdempotencyKey = idempotencyKey(b.BookID, rec.Source.SHA256, sha, rec.Pipeline.Version, rec.Artifact.Format)
	return &rec, nil
}

// commitDerived publishes a derived revision, carrying over text data.
func (l *Library) commitDerived(rec *model.RevisionRecord, fromRev int, files map[string][]byte) error {
	var mh string
	var chars int
	_ = l.S.DB.QueryRow(`SELECT minhash, text_chars FROM revisions WHERE book_id = ? AND rev = ?`, rec.BookID, fromRev).Scan(&mh, &chars)
	tf := epub.TextFingerprint{Fingerprint: rec.ContentFingerprint, MinHash: epub.DecodeMinHash(mh), Chars: chars}
	if tf.MinHash == nil {
		tf.MinHash = make([]uint64, epub.MinHashSize)
	}
	return l.commit(rec, tf, "", "", nil, files, nil)
}
