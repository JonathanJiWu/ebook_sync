package library

import (
	"crypto/sha256"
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
	question int64  // the row of the question that this answers
	tries    int    // how often another program came first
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
	seen, err := lastChange(l.S.DB)
	if err != nil {
		return nil, err
	}
	// Rule 1: the exact file is already known.
	if req.UpdateOf == "" {
		bookID, status, rev, err := l.sameFile(l.S.DB, srcSHA, req.ForceNew)
		if err != nil {
			return nil, err
		}
		if bookID != "" {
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
		m, err := l.resolveIdentity(l.S.DB, r, req)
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
			if req.TxtEncoding != "" { // the answer to the question before this one
				res.Options = map[string]any{"encoding": req.TxtEncoding}
			}
			return finish()
		case matchUpdate:
			target = m.bookID
		}
	}
	bookID := target
	var stillNew func(*sql.Tx) error
	if target == "" {
		if bookID, err = l.newBookID(srcSHA); err != nil {
			return nil, err
		}
		stillNew = func(tx *sql.Tx) error { return l.stillNew(tx, seen, r, req, srcSHA) }
	}
	pub, err := l.publishBuild(r, req, bookID, target != "", stillNew)
	if errors.Is(err, errOvertaken) && req.renderer == "" && req.tries < maxTries {
		req.tries++
		return l.ingest(req)
	}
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

// maxTries is how often a file is looked at again because another program
// changed the library meanwhile.
const maxTries = 5

// errOvertaken says that another program (ebsync add, while the app runs) has
// changed the library since it was decided what to do with a file.
var errOvertaken = errors.New("the book changed while this version was being built; try again")

// lastChange is the number of the last change to the books of the library.
func lastChange(q store.Queryer) (seq int64, err error) {
	err = q.QueryRow(`SELECT COALESCE(MAX(change_seq), 0) FROM changes`).Scan(&seq)
	return seq, err
}

// sameFile finds the book that has a file as one of its versions, "" if there
// is none. A book in the Trash counts as long as it can be restored, but not
// for a user who wants a separate book.
func (l *Library) sameFile(q store.Queryer, srcSHA string, separate bool) (bookID, status string, rev int, err error) {
	err = q.QueryRow(`SELECT r.book_id, b.status, r.rev FROM revisions r JOIN books b ON b.book_id = r.book_id
		WHERE r.source_sha256 = ? AND NOT (b.status = 'trashed' AND (? OR COALESCE(b.restorable_until, '9') < ?))
		ORDER BY (b.status = 'active') DESC, r.rev DESC LIMIT 1`, srcSHA, separate, model.FormatTime(l.now())).Scan(&bookID, &status, &rev)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return bookID, status, rev, err
}

// newBookID makes the ID of a new book from its file: a library gives the
// same file the same ID. So a book whose record was lost (see store.Recover)
// is still the same one to the Kobos that have it, when its file is added
// again. Only the file of a book that was deleted gets another ID: the Kobos
// are told to remove the old one.
func (l *Library) newBookID(srcSHA string) (string, error) {
	sum := sha256.Sum256([]byte("book:" + l.S.LibraryID() + ":" + srcSHA))
	id, taken := store.UUID(4, [16]byte(sum[:16])), false
	err := l.S.DB.QueryRow(`SELECT EXISTS (SELECT 1 FROM books WHERE book_id = ?)`, id).Scan(&taken)
	if taken {
		id = store.NewUUID()
	}
	return id, err
}

// stillNew makes sure, when a new book is about to be published, that it is
// one: another program may have added the same book since the change that was
// the last one when it was decided.
func (l *Library) stillNew(tx *sql.Tx, seen int64, r *pipeline.Result, req IngestRequest, srcSHA string) error {
	last, err := lastChange(tx)
	if err != nil || last == seen {
		return err
	}
	same, _, _, err := l.sameFile(tx, srcSHA, req.ForceNew)
	if err != nil {
		return err
	}
	if same != "" {
		return errOvertaken
	}
	if req.ForceNew {
		return nil
	}
	m, err := l.resolveIdentity(tx, r, req)
	if err == nil && m.kind != matchNew {
		err = errOvertaken
	}
	return err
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
	var id int64
	err := l.tx(func(tx *sql.Tx) error {
		row := *res
		if res.Outcome == OutcomeNeedsInput {
			// However often a file arrives, there is one question about it.
			err := tx.QueryRow(`UPDATE intake SET at = ?, filename = ?, reason = ?, candidate = NULLIF(?, ''), options = ?, message = ?
				WHERE id = COALESCE(NULLIF(?, 0), (SELECT MAX(id) FROM intake WHERE outcome = ? AND source_sha256 = ?)) RETURNING id`,
				now, req.Filename, res.Reason, res.Candidate, opts, res.Message, req.question, OutcomeNeedsInput, srcSHA).Scan(&id)
			switch {
			case err == nil && req.question != 0: // the answer led to another question
				return nil
			case err == nil:
				row, opts = IngestResult{Outcome: OutcomeDuplicate, Message: "This file is waiting for your decision already."}, ""
			case !errors.Is(err, sql.ErrNoRows):
				return err
			}
		}
		r, err := tx.Exec(`INSERT INTO intake(at, filename, origin_path, source_sha256, created_by, outcome, reason, candidate, options, book_id, rev, message)
			VALUES (?, ?, NULLIF(?, ''), ?, ?, ?, ?, NULLIF(?, ''), ?, NULLIF(?, ''), NULLIF(?, 0), ?)`,
			now, req.Filename, req.OriginPath, srcSHA, req.CreatedBy, row.Outcome, row.Reason, row.Candidate, opts, row.BookID, row.Rev, row.Message)
		if err == nil && id == 0 {
			id, err = r.LastInsertId()
		}
		if err == nil && (res.Outcome == OutcomePublished || res.Outcome == OutcomeDuplicate) {
			err = settle(tx, srcSHA, res)
		}
		return err
	})
	return id, err
}

// placesOf selects the places in the Kobo folder where a file was last seen.
const placesOf = `SELECT i.origin_path FROM intake i WHERE i.source_sha256 = ? AND i.origin_path IS NOT NULL
	AND NOT EXISTS (SELECT 1 FROM intake later WHERE later.origin_path = i.origin_path AND later.id > i.id)`

// settle closes what was asked about a file that is in the library now.
func settle(tx *sql.Tx, srcSHA string, res *IngestResult) error {
	r, err := tx.Exec(`UPDATE intake SET outcome = ?, message = ? WHERE outcome = ? AND source_sha256 = ?`,
		OutcomeResolved, "Resolved: "+res.Message, OutcomeNeedsInput, srcSHA)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n == 0 {
		return err
	}
	_, err = tx.Exec(`UPDATE watched_files SET book_id = ? WHERE path IN (`+placesOf+`)`, res.BookID, srcSHA)
	return err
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

// resolveIdentity applies plan section 5.1 rules 2-6. It runs for every new
// book, so it must not read the record of every other one.
func (l *Library) resolveIdentity(q store.Queryer, r *pipeline.Result, req IngestRequest) (match, error) {
	// find returns active books that a condition is true of.
	find := func(condition string, args ...any) ([]*Book, error) {
		return l.booksWhere(q, `b.status = 'active' AND `+condition, args...)
	}
	// Rule 2: same text as a live book's current revision.
	if r.Text.Chars >= MinFingerprintText {
		same, err := find(`r.text_sha256 = ?`, r.Text.Fingerprint.OverallSHA256)
		if err != nil {
			return match{}, err
		}
		if len(same) > 0 {
			b := same[0]
			return match{kind: matchDuplicate, bookID: b.BookID, rev: b.CurrentRev, title: b.Rec.Metadata.Title}, nil
		}
	}
	var candidates []*Book
	var err error
	// Rule 3: same path in the Kobo folder.
	if req.OriginPath != "" {
		candidates, err = find(`b.origin_path = ?`, req.OriginPath)
	}
	// Rule 4: an embedded identifier (our own first).
	ids := identityKeys(r)
	sort.SliceStable(ids, func(i, j int) bool { return ids[i][0] == "ebsync_book_id" && ids[j][0] != "ebsync_book_id" })
	for _, id := range ids {
		if len(candidates) == 0 && err == nil {
			candidates, err = find(`b.book_id IN (SELECT book_id FROM identifiers WHERE scheme = ? AND value = ?)`, id[0], id[1])
		}
	}
	if err != nil {
		return match{}, err
	}
	if len(candidates) > 0 {
		// Books the user keeps apart can have the same identifier. A new
		// version is one of the book whose text is most like its own.
		b, sim := candidates[0], -1.0
		for _, c := range candidates {
			if s := similarity(q, c, r); s > sim {
				b, sim = c, s
			}
		}
		if sim >= UpdateSimilarity {
			return match{kind: matchUpdate, bookID: b.BookID}, nil
		}
		return match{kind: matchAsk, bookID: b.BookID, reason: ReasonLowSimilarity,
			message: fmt.Sprintf("This file looks like a new version of %q, but its text is very different (%.0f%% similar). Update that book, or add this as a separate book?", b.Rec.Metadata.Title, sim*100)}, nil
	}
	// Rule 5: same title and primary author.
	titles, err := l.activeTitles(q)
	if err != nil {
		return match{}, err
	}
	mine := titleOf(r.Metadata)
	for _, t := range titles {
		if mine.like(t) {
			return match{kind: matchAsk, bookID: t.bookID, reason: ReasonPossibleDup,
				message: fmt.Sprintf("Is this an update of %q, or a separate book?", t.title)}, nil
		}
	}
	return match{kind: matchNew}, nil
}

func similarity(q store.Queryer, b *Book, r *pipeline.Result) float64 {
	var mh string
	var chars int
	_ = q.QueryRow(`SELECT minhash, text_chars FROM revisions WHERE book_id = ? AND rev = ?`, b.BookID, b.CurrentRev).Scan(&mh, &chars)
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
	return strings.Trim(lv, "urn:id-0") == "" || len(lv) < 6
}

// bookTitle is what rule 5 compares: the title and first author of a book.
type bookTitle struct {
	bookID string
	rev    int
	title  string
	plain  titleKey
	series *titleKey // with the book's number in its series; nil if it has none
}

type titleKey struct {
	text    string
	numbers []string
}

func titleOf(m model.Metadata) bookTitle {
	author := ""
	if len(m.Authors) > 0 {
		// Before 1.2.0, the name of the first author could be those of all.
		first := pipeline.People(epub.RawCreator{Name: m.Authors[0].Name})[0]
		if f := strings.Fields(first.Name); len(f) > 0 {
			author = f[len(f)-1]
		}
	}
	key := m.Title + " " + author
	t := bookTitle{title: m.Title, plain: newTitleKey(key)}
	if m.Series != nil && m.Series.Index != nil {
		k := newTitleKey(fmt.Sprintf("%s %g", key, *m.Series.Index))
		t.series = &k
	}
	return t
}

func newTitleKey(s string) titleKey {
	var b strings.Builder
	for _, r := range norm.NFKD.String(strings.ToLower(s)) {
		switch {
		case unicode.Is(unicode.Mn, r):
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		case unicode.IsSpace(r):
			b.WriteByte(' ')
		}
	}
	text := strings.Join(strings.Fields(b.String()), " ")
	return titleKey{text, numbers(text)}
}

// like reports whether two books may be the same one. The number in the
// series counts only when both have one: a copy whose details lack it is more
// likely the same book than another volume.
func (t bookTitle) like(other bookTitle) bool {
	a, b := t.plain, other.plain
	if t.series != nil && other.series != nil {
		a, b = *t.series, *other.series
	}
	// "Volume 1" and "Volume 2" are different books.
	return slices.Equal(a.numbers, b.numbers) && stringSimilarity(a.text, b.text) >= FuzzyTitleMatch
}

// activeTitles returns the titles of the active books, the one that changed
// last first. It keeps them, and reads the record of a book only when the
// book is new or has a new version.
func (l *Library) activeTitles(q store.Queryer) ([]bookTitle, error) {
	rows, err := q.Query(`SELECT book_id, current_rev FROM books WHERE status = 'active' ORDER BY updated_at DESC, book_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []bookTitle
	for rows.Next() {
		var t bookTitle
		if err := rows.Scan(&t.bookID, &t.rev); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	known := make(map[string]bookTitle, len(out))
	for i, t := range out {
		k, ok := l.titles[t.bookID]
		if !ok || k.rev != t.rev {
			rec, err := l.Revision(q, t.bookID, t.rev)
			if err != nil {
				return nil, err
			}
			k = titleOf(rec.Metadata)
			k.bookID, k.rev = t.bookID, t.rev
		}
		known[t.bookID], out[i] = k, k
	}
	l.titles = known
	return out, nil
}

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
	var filename, src, createdBy, outcome, candidate, options string
	err := l.S.DB.QueryRow(`SELECT filename, COALESCE(source_sha256,''), created_by, outcome, COALESCE(candidate,''), options
		FROM intake WHERE id = ?`, id).Scan(&filename, &src, &createdBy, &outcome, &candidate, &options)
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
	req := IngestRequest{Data: data, Filename: filename, CreatedBy: createdBy, question: id}
	err = l.S.DB.QueryRow(placesOf+` ORDER BY i.id DESC LIMIT 1`, src).Scan(&req.OriginPath)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	var answered struct {
		Encoding string `json:"encoding"`
	}
	_ = json.Unmarshal([]byte(options), &answered)
	req.TxtEncoding = answered.Encoding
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
	// If this did not work, the question stays, since another answer may.
	return l.ingest(req)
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
func idempotencyKey(bookID, srcSHA, metaSHA, version, format string) string {
	s, _ := jcs.SHA256([]string{bookID, srcSHA, metaSHA, version, format})
	return s
}
