package library

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/JonathanJiWu/ebook_sync/internal/epub"
	"github.com/JonathanJiWu/ebook_sync/internal/jcs"
	"github.com/JonathanJiWu/ebook_sync/internal/model"
	"github.com/JonathanJiWu/ebook_sync/internal/pipeline"
	"github.com/JonathanJiWu/ebook_sync/internal/store"
	"github.com/JonathanJiWu/ebook_sync/internal/txt"
)

// Intake outcomes.
const (
	OutcomePublished  = "published"
	OutcomeDuplicate  = "duplicate"
	OutcomeRejected   = "rejected"
	OutcomeNeedsInput = "needs_input"
	OutcomeResolved   = "resolved"
	OutcomeFailed     = "failed"
)

// Reasons a file waits for the user.
const (
	ReasonTxtEncoding   = "txt_encoding"
	ReasonLowSimilarity = "low_similarity"
	ReasonPossibleDup   = "possible_duplicate"
	ReasonInTrash       = "in_trash"
)

// IngestRequest is a file arriving at the library.
type IngestRequest struct {
	Data        []byte
	Filename    string
	OriginPath  string // absolute path for files from the Kobo folder
	CreatedBy   string // "drop" or "watch_folder"
	TxtEncoding string // the user's encoding choice
	UpdateOf    string // the user chose to update this book
	ForceNew    bool   // the user chose to add a separate book

	renderer string // with UpdateOf: switch the book to this renderer_pref
}

// IngestResult tells the caller what happened.
type IngestResult struct {
	IntakeID  int64          `json:"intake_id"`
	Outcome   string         `json:"outcome"`
	Reason    string         `json:"reason,omitempty"`
	BookID    string         `json:"book_id,omitempty"`
	Rev       int            `json:"rev,omitempty"`
	Candidate string         `json:"candidate,omitempty"`
	Message   string         `json:"message"`
	Options   map[string]any `json:"options,omitempty"`
	Code      string         `json:"code,omitempty"`
}

// problem records why a file did not become a book.
func (r *IngestResult) problem(err error, what string) {
	var rej *model.Reject
	if errors.As(err, &rej) { // it is about the book, and explains itself
		r.Outcome, r.Message, r.Code = OutcomeRejected, rej.Message, rej.Code
		return
	}
	r.Outcome, r.Message = OutcomeFailed, what+": "+store.Why(err)+"."
}

// Ingest runs identity resolution and the pipeline, and publishes.
func (l *Library) Ingest(req IngestRequest) (*IngestResult, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ingest(req)
}

// ingest is Ingest for callers that hold l.mu.
func (l *Library) ingest(req IngestRequest) (*IngestResult, error) {
	if req.CreatedBy == "" {
		req.CreatedBy = "drop"
	}
	req.Filename = pipeline.FileName(req.Filename)
	srcSHA := store.SHA256Hex(req.Data)
	res := &IngestResult{}
	finish := func() (*IngestResult, error) { return l.finish(req, srcSHA, res) }
	// Rule 1: the exact file is already known. A book the Trash no longer
	// gives back does not count.
	if req.UpdateOf == "" && !req.ForceNew {
		var bookID, status string
		var rev int
		err := l.S.DB.QueryRow(`SELECT r.book_id, b.status, r.rev FROM revisions r JOIN books b ON b.book_id = r.book_id
			WHERE r.source_sha256 = ? AND NOT (b.status = 'trashed' AND COALESCE(b.restorable_until, '9') < ?)
			ORDER BY (b.status = 'active') DESC, r.rev DESC LIMIT 1`, srcSHA, model.FormatTime(l.now())).Scan(&bookID, &status, &rev)
		if err == nil {
			res.BookID, res.Rev = bookID, rev
			res.Outcome, res.Message = OutcomeDuplicate, "Already in your library."
			repaired, err := l.mend(bookID, rev, req.Data)
			switch {
			case status == "trashed":
				res.Reason = ReasonInTrash
				res.Message = "This book is in the Trash. Restore it to send it to your Kobo again."
			case err != nil:
				res.problem(err, "The book is in your library, but a stored file of it is damaged and could not be repaired")
			case repaired:
				res.Message = "Already in your library. A stored file of it was damaged and has been repaired."
			}
			return finish()
		}
	}
	r, err := l.analyze(req)
	if err != nil {
		res.problem(err, "The book could not be processed")
		return finish()
	}
	if r.NeedsConfirm != "" {
		if _, err := l.S.Blobs.Put(req.Data); err != nil {
			return nil, err
		}
		res.Outcome, res.Reason = OutcomeNeedsInput, r.NeedsConfirm
		conf := 0.0
		if c := r.Source.FormatDetails.TxtEncodingConfidence; c != nil {
			conf = *c
		}
		res.Message = fmt.Sprintf("We think this text file is %s (%.0f%% sure). Confirm the encoding to continue.", r.Source.FormatDetails.TxtEncoding, conf*100)
		res.Options = map[string]any{"encodings": r.Encodings, "previews": encodingPreviews(req.Data, r.Encodings)}
		return finish()
	}
	target := ""
	switch {
	case req.UpdateOf != "":
		b, err := l.Book(nil, req.UpdateOf)
		if err != nil || b.Status != "active" {
			res.Outcome, res.Message = OutcomeFailed, "The book to update no longer exists."
			return finish()
		}
		target = b.BookID
	case req.ForceNew:
	default:
		m, err := l.resolveIdentity(r, req)
		if err != nil {
			return nil, err
		}
		switch m.kind {
		case matchDuplicate:
			res.Outcome, res.BookID, res.Rev = OutcomeDuplicate, m.bookID, m.rev
			res.Message = "The same text is already in your library (" + m.title + ")."
			return finish()
		case matchAsk:
			if _, err := l.S.Blobs.Put(req.Data); err != nil {
				return nil, err
			}
			res.Outcome, res.Reason, res.Candidate = OutcomeNeedsInput, m.reason, m.bookID
			res.Message = m.message
			return finish()
		case matchUpdate:
			target = m.bookID
		}
	}
	bookID := target
	if bookID == "" {
		bookID = store.NewUUID()
	}
	pub, err := l.publishBuild(r, req, bookID, target != "")
	if err != nil {
		res.problem(err, "The book could not be published")
		return finish()
	}
	*res = *pub
	return finish()
}

// Refuse records a file that could not be read, or need not be, and why. err
// is a *model.Reject if the reason lies in the file itself.
func (l *Library) Refuse(req IngestRequest, err error) (*IngestResult, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	req.Filename = pipeline.FileName(req.Filename)
	res := &IngestResult{}
	res.problem(err, "The file could not be read")
	return l.finish(req, "", res)
}

// finish records what happened to a file.
func (l *Library) finish(req IngestRequest, srcSHA string, res *IngestResult) (*IngestResult, error) {
	id, err := l.recordIntake(req, srcSHA, res)
	res.IntakeID = id
	if err == nil {
		l.Changed()
	}
	return res, err
}

func (l *Library) recordIntake(req IngestRequest, srcSHA string, res *IngestResult) (int64, error) {
	now := model.FormatTime(l.now())
	if req.OriginPath != "" && (res.Outcome == OutcomeRejected || res.Outcome == OutcomeFailed) {
		// A file in the Kobo folder is tried again. The same trouble with it
		// is recorded once.
		var id int64
		err := l.S.DB.QueryRow(`UPDATE intake SET at = ? WHERE id = (SELECT MAX(id) FROM intake WHERE origin_path = ?)
			AND outcome = ? AND source_sha256 = ? AND message = ? RETURNING id`, now, req.OriginPath, res.Outcome, srcSHA, res.Message).Scan(&id)
		if !errors.Is(err, sql.ErrNoRows) {
			return id, err
		}
	}
	opts := ""
	if res.Options != nil {
		b, _ := json.Marshal(res.Options)
		opts = string(b)
	}
	r, err := l.S.DB.Exec(`INSERT INTO intake(at, filename, origin_path, source_sha256, created_by, outcome, reason, candidate, options, book_id, rev, message)
		VALUES (?, ?, NULLIF(?, ''), ?, ?, ?, ?, NULLIF(?, ''), ?, NULLIF(?, ''), NULLIF(?, 0), ?)`,
		now, req.Filename, req.OriginPath, srcSHA, req.CreatedBy, res.Outcome, res.Reason, res.Candidate, opts, res.BookID, res.Rev, res.Message)
	if err != nil {
		return 0, err
	}
	return r.LastInsertId()
}

// encodingPreviews decodes a piece of a file in each candidate encoding.
func encodingPreviews(data []byte, encs []string) map[string]string {
	out := map[string]string{}
	sample := txt.Sample(data, 600)
	for _, e := range encs {
		if s, err := decodePreview(sample, e); err == nil {
			out[e] = s
		}
	}
	return out
}

type matchKind int

const (
	matchNew matchKind = iota
	matchDuplicate
	matchUpdate
	matchAsk
)

type match struct {
	kind    matchKind
	bookID  string
	rev     int
	title   string
	reason  string
	message string
}

// resolveIdentity applies plan section 5.1 rules 2-6.
func (l *Library) resolveIdentity(r *pipeline.Result, req IngestRequest) (match, error) {
	books, err := l.Books(nil, "active")
	if err != nil {
		return match{}, err
	}
	// Rule 2: same text as a live book's current revision.
	if r.Text.Chars >= MinFingerprintText {
		for _, b := range books {
			if b.Rec.ContentFingerprint.OverallSHA256 == r.Text.Fingerprint.OverallSHA256 {
				return match{kind: matchDuplicate, bookID: b.BookID, rev: b.CurrentRev, title: b.Rec.Metadata.Title}, nil
			}
		}
	}
	byID := map[string]*Book{}
	for _, b := range books {
		byID[b.BookID] = b
	}
	candidate := ""
	// Rule 3: same path in the Kobo folder.
	if req.OriginPath != "" {
		for _, b := range books {
			if b.OriginPath == req.OriginPath {
				candidate = b.BookID
				break
			}
		}
	}
	// Rule 4: an embedded identifier (our own first).
	if candidate == "" {
		ids := identityKeys(r)
		sort.SliceStable(ids, func(i, j int) bool { return ids[i][0] == "ebsync_book_id" && ids[j][0] != "ebsync_book_id" })
		for _, id := range ids {
			var bookID string
			err := l.S.DB.QueryRow(`SELECT i.book_id FROM identifiers i JOIN books b ON b.book_id = i.book_id
				WHERE i.scheme = ? AND i.value = ? AND b.status = 'active' LIMIT 1`, id[0], id[1]).Scan(&bookID)
			if err == nil {
				candidate = bookID
				break
			}
			if id[0] == "ebsync_book_id" && byID[id[1]] != nil {
				candidate = id[1]
				break
			}
		}
	}
	if candidate != "" {
		b := byID[candidate]
		if b == nil {
			return match{kind: matchNew}, nil
		}
		sim := l.similarity(b, r)
		if sim >= UpdateSimilarity {
			return match{kind: matchUpdate, bookID: candidate}, nil
		}
		return match{kind: matchAsk, bookID: candidate, reason: ReasonLowSimilarity,
			message: fmt.Sprintf("This file looks like a new version of %q, but its text is very different (%.0f%% similar). Update that book, or add this as a separate book?", b.Rec.Metadata.Title, sim*100)}, nil
	}
	// Rule 5: same title and primary author.
	for _, b := range books {
		both := hasIndex(r.Metadata) && hasIndex(b.Rec.Metadata)
		key, other := titleKey(r.Metadata, both), titleKey(b.Rec.Metadata, both)
		if !slices.Equal(numbers(key), numbers(other)) {
			continue // "Volume 1" and "Volume 2" are different books
		}
		if s := stringSimilarity(key, other); s >= FuzzyTitleMatch {
			return match{kind: matchAsk, bookID: b.BookID, reason: ReasonPossibleDup,
				message: fmt.Sprintf("Is this an update of %q, or a separate book?", b.Rec.Metadata.Title)}, nil
		}
	}
	return match{kind: matchNew}, nil
}

func (l *Library) similarity(b *Book, r *pipeline.Result) float64 {
	var mh string
	var chars int
	_ = l.S.DB.QueryRow(`SELECT minhash, text_chars FROM revisions WHERE book_id = ? AND rev = ?`, b.BookID, b.CurrentRev).Scan(&mh, &chars)
	if chars < MinFingerprintText || r.Text.Chars < MinFingerprintText {
		return 0
	}
	return epub.Similarity(epub.DecodeMinHash(mh), r.Text.MinHash)
}

// identityKeys lists (scheme, value) pairs used for identity matching.
func identityKeys(r *pipeline.Result) [][2]string {
	var out [][2]string
	add := func(s, v string) {
		if v != "" {
			out = append(out, [2]string{s, v})
		}
	}
	for _, id := range r.Source.EmbeddedIdentifiers {
		switch id.Scheme {
		case "ebsync_book_id":
			add(id.Scheme, strings.ToLower(id.Value))
		case "epub_unique_id":
			if !weakIdentifier(id.Value) {
				add(id.Scheme, id.Value)
			}
		}
	}
	add("isbn", r.Metadata.Identifiers.ISBN13)
	add("calibre_uuid", r.Metadata.Identifiers.CalibreUUID)
	add("mobi_asin", r.Metadata.Identifiers.MobiASIN)
	return out
}

// weakIdentifier filters placeholder identifiers that tools write into
// unrelated books.
func weakIdentifier(v string) bool {
	lv := strings.ToLower(strings.TrimSpace(v))
	switch lv {
	case "", "bookid", "uuid", "isbn", "unknown", "id", "pub-id", "urn:uuid:", "urn:ebook-sync:generated":
		return true
	}
	return strings.Trim(lv, "urn:uid-0") == "" || len(lv) < 6
}

// titleKey normalizes title and first author for fuzzy matching. With
// withIndex, the series number is part of the key; match uses it only when
// both books have one, since a copy whose metadata lacks the number is
// more likely the same book than another volume.
func titleKey(m model.Metadata, withIndex bool) string {
	author := ""
	if len(m.Authors) > 0 {
		f := strings.Fields(m.Authors[0].Name)
		if len(f) > 0 {
			author = f[len(f)-1]
		}
	}
	key := m.Title + " " + author
	if withIndex && hasIndex(m) {
		key += fmt.Sprintf(" %g", *m.Series.Index)
	}
	var b strings.Builder
	for _, r := range norm.NFKD.String(strings.ToLower(key)) {
		switch {
		case unicode.Is(unicode.Mn, r):
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		case unicode.IsSpace(r):
			b.WriteByte(' ')
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func hasIndex(m model.Metadata) bool { return m.Series != nil && m.Series.Index != nil }

// numbers lists the numbers in a title key, without leading zeros.
func numbers(key string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(key, func(r rune) bool { return !unicode.IsDigit(r) }) {
		if n := strings.TrimLeft(f, "0"); n != "" {
			out = append(out, n)
		} else {
			out = append(out, "0")
		}
	}
	return out
}

// stringSimilarity is 1 - normalized Levenshtein distance.
func stringSimilarity(a, b string) float64 {
	ra, rb := []rune(a), []rune(b)
	if len(ra) == 0 && len(rb) == 0 {
		return 1
	}
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return 1 - float64(prev[len(rb)])/float64(max(len(ra), len(rb)))
}

// ResolveIntake applies the user's decision to a file waiting for input.
// decision is "new", "update" (of the candidate) or "encoding:<name>".
func (l *Library) ResolveIntake(id int64, decision string) (*IngestResult, error) {
	// The lock covers the check and the answer, so that a double click
	// answers once.
	l.mu.Lock()
	defer l.mu.Unlock()
	var filename, origin, src, createdBy, outcome, candidate string
	err := l.S.DB.QueryRow(`SELECT filename, COALESCE(origin_path,''), COALESCE(source_sha256,''), created_by, outcome, COALESCE(candidate,'')
		FROM intake WHERE id = ?`, id).Scan(&filename, &origin, &src, &createdBy, &outcome, &candidate)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if outcome != OutcomeNeedsInput {
		return nil, fmt.Errorf("this file is not waiting for a decision")
	}
	data, err := l.S.Blobs.Get(src)
	if err != nil {
		return nil, fmt.Errorf("the file is no longer available: %w", err)
	}
	req := IngestRequest{Data: data, Filename: filename, OriginPath: origin, CreatedBy: createdBy}
	switch {
	case decision == "new":
		req.ForceNew = true
	case decision == "update":
		req.UpdateOf = candidate
	case strings.HasPrefix(decision, "encoding:"):
		req.TxtEncoding = strings.TrimPrefix(decision, "encoding:")
	case decision == "dismiss":
		_, err := l.S.DB.Exec(`UPDATE intake SET outcome = ?, message = 'Dismissed.' WHERE id = ?`, OutcomeResolved, id)
		l.Changed()
		return &IngestResult{IntakeID: id, Outcome: OutcomeResolved, Message: "Dismissed."}, err
	default:
		return nil, fmt.Errorf("unknown decision %q", decision)
	}
	res, err := l.ingest(req)
	if err != nil {
		return nil, err
	}
	if res.Outcome == OutcomeRejected || res.Outcome == OutcomeFailed {
		return res, nil // the question stays, since another answer may work
	}
	_, _ = l.S.DB.Exec(`UPDATE intake SET outcome = ?, message = ? WHERE id = ?`, OutcomeResolved, "Resolved: "+res.Message, id)
	_, _ = l.S.DB.Exec(`UPDATE watched_files SET book_id = ? WHERE path = ?`, res.BookID, origin)
	l.Changed()
	return res, nil
}

// IntakeRow is one entry of the intake log.
type IntakeRow struct {
	ID        int64          `json:"id"`
	At        string         `json:"at"`
	Filename  string         `json:"filename"`
	Outcome   string         `json:"outcome"`
	Reason    string         `json:"reason"`
	Candidate string         `json:"candidate"`
	BookID    string         `json:"book_id"`
	Rev       int            `json:"rev"`
	Message   string         `json:"message"`
	Options   map[string]any `json:"options,omitempty"`
}

// Intake lists recent intake entries (pending ones first).
func (l *Library) Intake(limit int) ([]IntakeRow, error) {
	rows, err := l.S.DB.Query(`SELECT id, at, filename, outcome, reason, COALESCE(candidate,''), COALESCE(book_id,''), COALESCE(rev,0), message, options
		FROM intake ORDER BY (outcome = 'needs_input') DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []IntakeRow
	for rows.Next() {
		var r IntakeRow
		var opts string
		if err := rows.Scan(&r.ID, &r.At, &r.Filename, &r.Outcome, &r.Reason, &r.Candidate, &r.BookID, &r.Rev, &r.Message, &opts); err != nil {
			return nil, err
		}
		if opts != "" {
			_ = json.Unmarshal([]byte(opts), &r.Options)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// idempotencyKey hashes (book_id, source.sha256, metadata_sha256, pipeline.version, artifact.format).
func idempotencyKey(bookID, srcSHA, metaSHA, format string) string {
	s, _ := jcs.SHA256([]string{bookID, srcSHA, metaSHA, pipeline.Version, format})
	return s
}
