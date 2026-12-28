// Package model holds the data types shared by the pipeline, the library and
// the Kobo gateway. JSON field names follow docs/schemas/*.schema.json.
package model

import (
	"regexp"
	"strings"
	"time"
)

// SchemaVersion of the revision record and manifest documents.
const SchemaVersion = "1.0"

// TimeFormat is the hub's timestamp format: RFC 3339, UTC, whole seconds.
const TimeFormat = "2006-01-02T15:04:05Z"

// FormatTime renders t in TimeFormat.
func FormatTime(t time.Time) string { return t.UTC().Format(TimeFormat) }

// ParseTime parses a TimeFormat (or any RFC 3339) timestamp.
func ParseTime(s string) (time.Time, error) { return time.Parse(time.RFC3339, s) }

// Person is an author or other contributor.
type Person struct {
	Name   string `json:"name"`
	FileAs string `json:"file_as,omitempty"`
	Role   string `json:"role,omitempty"`
}

// Series places a book in a series. Index may be fractional (1.5).
type Series struct {
	Name  string   `json:"name"`
	Index *float64 `json:"index"`
}

// Identifiers are the normalized external identifiers of a book.
type Identifiers struct {
	ISBN13       string `json:"isbn13,omitempty"`
	EPUBUniqueID string `json:"epub_unique_id,omitempty"`
	CalibreUUID  string `json:"calibre_uuid,omitempty"`
	MobiASIN     string `json:"mobi_asin,omitempty"`
}

// Metadata is the normalized, user-visible metadata of a revision.
type Metadata struct {
	Title           string      `json:"title"`
	SortTitle       string      `json:"sort_title,omitempty"`
	Authors         []Person    `json:"authors"`
	Series          *Series     `json:"series"`
	Language        string      `json:"language"`
	Publisher       *string     `json:"publisher"`
	Published       *string     `json:"published"`
	DescriptionHTML *string     `json:"description_html"`
	Tags            []string    `json:"tags"`
	Identifiers     Identifiers `json:"identifiers"`
}

// AuthorNames returns the display names of the authors.
func (m Metadata) AuthorNames() []string {
	out := make([]string, 0, len(m.Authors))
	for _, a := range m.Authors {
		out = append(out, a.Name)
	}
	return out
}

// Cover describes the normalized cover image of a revision.
type Cover struct {
	ImageID   string `json:"image_id"`
	SHA256    string `json:"sha256"`
	Width     int    `json:"width"`
	Height    int    `json:"height"`
	Generated bool   `json:"generated"`
}

// Artifact formats and renderers.
const (
	FormatKEPUB = "kepub"
	FormatEPUB  = "epub"

	RendererKepub = "kepub_webkit"
	RendererAdobe = "adobe_rmsdk"
)

// Artifact describes the exact bytes a device downloads.
type Artifact struct {
	Format   string `json:"format"`
	Renderer string `json:"renderer"`
	SHA256   string `json:"sha256"`
	Size     int64  `json:"size"`
}

// FormatDetails records how the source was interpreted.
type FormatDetails struct {
	EPUBVersion              string   `json:"epub_version,omitempty"`
	FixedLayout              *bool    `json:"fixed_layout,omitempty"`
	MobiVariant              string   `json:"mobi_variant,omitempty"`
	TxtEncoding              string   `json:"txt_encoding,omitempty"`
	TxtEncodingConfidence    *float64 `json:"txt_encoding_confidence,omitempty"`
	TxtEncodingUserConfirmed *bool    `json:"txt_encoding_user_confirmed,omitempty"`
	TxtChapterStrategy       string   `json:"txt_chapter_strategy,omitempty"`
	TxtReflowed              *bool    `json:"txt_reflowed,omitempty"`
}

// EmbeddedID is an identifier found inside the source file.
type EmbeddedID struct {
	Scheme string `json:"scheme"`
	Value  string `json:"value"`
}

// Source describes the file the user dropped.
type Source struct {
	SHA256              string        `json:"sha256"`
	Size                int64         `json:"size"`
	OriginalFilename    string        `json:"original_filename"`
	OriginPathHint      *string       `json:"origin_path_hint"`
	DetectedFormat      string        `json:"detected_format"`
	FormatDetails       FormatDetails `json:"format_details"`
	EmbeddedIdentifiers []EmbeddedID  `json:"embedded_identifiers"`
	DRM                 string        `json:"drm"`
}

// SpineFingerprint is the text fingerprint of one spine item.
type SpineFingerprint struct {
	Href                string `json:"href"`
	TextSHA256          string `json:"text_sha256"`
	Chars               int    `json:"chars"`
	Paragraphs          int    `json:"paragraphs"`
	ParagraphHashesBlob string `json:"paragraph_hashes_blob"`
}

// Fingerprint is the content fingerprint of a revision.
type Fingerprint struct {
	Algorithm     string             `json:"algorithm"`
	OverallSHA256 string             `json:"overall_sha256"`
	Spine         []SpineFingerprint `json:"spine"`
}

// FingerprintAlgorithm identifies the text normalization used for fingerprints.
const FingerprintAlgorithm = "ebsync-text-v1"

// Spine change kinds.
const (
	ChangeUnchanged   = "unchanged"
	ChangeMarkupOnly  = "markup_only"
	ChangeTextChanged = "text_changed"
	ChangeAdded       = "added"
	ChangeRemoved     = "removed"
	ChangePathPinned  = "path_pinned"
)

// SpineChange is one entry of a revision diff.
type SpineChange struct {
	Href                  string  `json:"href"`
	Change                string  `json:"change"`
	PreviousHref          *string `json:"previous_href"`
	FirstChangedParagraph *int    `json:"first_changed_paragraph"`
}

// Diff compares a revision's text with the revision it replaces.
type Diff struct {
	ComparedToContentRev int           `json:"compared_to_content_rev"`
	TextChangeRatio      float64       `json:"text_change_ratio"`
	RendererChanged      bool          `json:"renderer_changed"`
	AnchorRisk           string        `json:"anchor_risk"`
	SpineChanges         []SpineChange `json:"spine_changes"`
}

// Step is one pipeline stage outcome.
type Step struct {
	Step        string `json:"step"`
	Status      string `json:"status"`
	DurationMS  int64  `json:"duration_ms"`
	ToolVersion string `json:"tool_version,omitempty"`
}

// PipelineInfo identifies the converter versions used for a revision.
type PipelineInfo struct {
	Version  string `json:"version"`
	SpanAlgo string `json:"span_algo"`
	Steps    []Step `json:"steps"`
}

// Finding is a coded validation message.
type Finding struct {
	Code     string  `json:"code"`
	Severity string  `json:"severity"`
	Message  string  `json:"message"`
	Path     *string `json:"path"`
}

// Measured holds artifact complexity measurements.
type Measured struct {
	MaxXHTMLBytes          int64 `json:"max_xhtml_bytes"`
	MaxDOMNodes            int64 `json:"max_dom_nodes"`
	MaxDOMDepth            int64 `json:"max_dom_depth"`
	MaxImagePixels         int64 `json:"max_image_pixels"`
	TotalUncompressedBytes int64 `json:"total_uncompressed_bytes"`
}

// Validation is the lint outcome of a revision.
type Validation struct {
	Status   string    `json:"status"`
	Findings []Finding `json:"findings"`
	Measured Measured  `json:"measured"`
}

// Revision states.
const (
	StatePublished  = "published"
	StateSuperseded = "superseded"
	StateWithdrawn  = "withdrawn"
)

// Push policies.
const (
	PushImmediate          = "immediate"
	PushDeferIfReading     = "defer_if_reading"
	PushDeferUntilFinished = "defer_until_finished"
	PushManual             = "manual"
)

// Details of a book the user can set. RevisionRecord.UserEdits names the
// ones they did set, which stay when a new version of the file arrives.
const (
	EditTitle       = "title"
	EditAuthors     = "authors"
	EditSeries      = "series"
	EditDescription = "description"
	EditTags        = "tags"
	EditLanguage    = "language"
	EditCover       = "cover"
)

// RevisionRecord is the immutable record of one revision of one book
// (docs/schemas/book-revision.schema.json).
type RevisionRecord struct {
	SchemaVersion      string       `json:"schema_version"`
	BookID             string       `json:"book_id"`
	Rev                int          `json:"rev"`
	RevisionID         string       `json:"revision_id"`
	ParentRev          *int         `json:"parent_rev"`
	ContentRev         int          `json:"content_rev"`
	MetadataRev        int          `json:"metadata_rev"`
	CreatedAt          string       `json:"created_at"`
	CreatedBy          string       `json:"created_by"`
	ChangeKinds        []string     `json:"change_kinds"`
	RollbackOfRev      *int         `json:"rollback_of_rev"`
	IdempotencyKey     string       `json:"idempotency_key"`
	Source             Source       `json:"source"`
	Metadata           Metadata     `json:"metadata"`
	MetadataSHA256     string       `json:"metadata_sha256"`
	UserEdits          []string     `json:"user_edits,omitzero"` // nil: written before 1.2, which did not record them
	Artifact           Artifact     `json:"artifact"`
	ArtifactRebuilt    bool         `json:"artifact_rebuilt"`
	Cover              *Cover       `json:"cover"`
	ContentFingerprint Fingerprint  `json:"content_fingerprint"`
	DiffFromParent     *Diff        `json:"diff_from_parent"`
	Pipeline           PipelineInfo `json:"pipeline"`
	Validation         Validation   `json:"validation"`
	PushPolicy         string       `json:"push_policy"`
	State              string       `json:"state"`
	StateChangedAt     string       `json:"state_changed_at"`
}

var uuidV4RE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// IsBookID reports whether s has the shape of a book_id (lower-case UUIDv4).
func IsBookID(s string) bool { return uuidV4RE.MatchString(s) }

// PrimaryLanguage returns the primary subtag of a BCP 47 tag ("en-GB" -> "en").
func PrimaryLanguage(tag string) string {
	tag = strings.ToLower(strings.TrimSpace(tag))
	if i := strings.IndexAny(tag, "-_"); i >= 0 {
		tag = tag[:i]
	}
	if tag == "" || tag == "und" {
		return "en"
	}
	return tag
}
