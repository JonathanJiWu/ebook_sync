// Package pipeline turns a dropped file into a normalized book (Analyze) and
// a deliverable artifact (Build).
package pipeline

import (
	"bytes"
	"errors"
	"log/slog"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/JonathanJiWu/ebook_sync/internal/cover"
	"github.com/JonathanJiWu/ebook_sync/internal/epub"
	"github.com/JonathanJiWu/ebook_sync/internal/mobi"
	"github.com/JonathanJiWu/ebook_sync/internal/model"
	"github.com/JonathanJiWu/ebook_sync/internal/txt"
)

// Version identifies this pipeline in revision records. The same file gives the
// same book with the same version: raise it with every release that converts a
// book differently. Books in a library stay as they are; the app then offers to
// convert them again.
const Version = "0.2.0"

// Options tune the pipeline.
type Options struct {
	TxtEncoding string       // encoding the user confirmed for a TXT file
	Log         *slog.Logger // where a crash in the pipeline is reported (nil: nowhere)
}

// Result is an analyzed book, ready for identity resolution and Build.
type Result struct {
	Source       model.Source
	Metadata     model.Metadata
	Book         *epub.Book
	Text         epub.TextFingerprint
	Cover        *cover.Image
	Findings     []model.Finding
	Steps        []model.Step
	NeedsConfirm string   // non-empty: hold for the user (reason code)
	Encodings    []string // TXT: the detected encoding and alternatives
	log          *slog.Logger
}

// Artifact is a built, linted deliverable.
type Artifact struct {
	Data       []byte
	Format     string
	Renderer   string
	Steps      []model.Step
	Validation model.Validation
}

type stepper struct {
	steps []model.Step
}

func (s *stepper) run(name string, fn func() (string, error)) error {
	start := time.Now()
	status, err := fn()
	if err != nil {
		status = "failed"
	}
	if status == "" {
		status = "ok"
	}
	s.steps = append(s.steps, model.Step{Step: name, Status: status, DurationMS: time.Since(start).Milliseconds()})
	return err
}

// errCrashed refuses a book that the pipeline crashed on.
var errCrashed = model.Rejectf("FMT-006", model.RejectDamaged, "Something in this book made the conversion fail, so it was not added. Your other books are not affected.")

// guarded runs a stage of the pipeline on a book. If the book brings a bug to
// light and the code panics, the stage fails with the error crashed, and the
// program goes on.
func guarded[T any](log *slog.Logger, filename string, crashed error, stage func() (T, error)) (out T, err error) {
	defer func() {
		p := recover()
		if p == nil {
			return
		}
		if log != nil {
			log.Error("a book made the conversion crash; this is a bug in ebook_sync", "file", filename, "panic", p, "stack", string(debug.Stack()))
		}
		var none T
		out, err = none, crashed
	}()
	return withRoom(stage)
}

// room is how much of its stack a stage has in use without needing it. When a
// nil pointer is read, Windows writes the processor's report on the stack of
// the goroutine. Of a processor with large registers it can be longer than what
// Go keeps free there, and then it overwrites other memory of the program
// (https://go.dev/issue/81238). Go gives a goroutine with this much in use a
// stack of twice the size, and leaves it to it while it tidies its memory.
const room = 64 << 10

func withRoom[T any](stage func() (T, error)) (T, error) {
	var held [room]byte
	out, err := stage()
	keep(&held)
	return out, err
}

//go:noinline
func keep(*[room]byte) {}

// bookExtensions name binary book formats. A file named like one that holds
// text is damaged (a download cut short, or a web page saved under the
// book's name), not a TXT book.
var bookExtensions = map[string]bool{".epub": true, ".kepub": true, ".mobi": true, ".azw": true, ".azw3": true, ".prc": true}

var (
	errPDF   = model.Rejectf("FMT-001", model.RejectUnsupported, "PDF files are not supported; the Kobo can open PDFs copied over USB.")
	errComic = model.Rejectf("FMT-001", model.RejectUnsupported, "Comic files (CBZ, CBR) are not supported; the Kobo can open them when they are copied over USB.")
)

// Unsupported refuses, by its name, a file in a format that the Kobo can open
// but ebook_sync does not handle.
func Unsupported(filename string) error {
	switch strings.ToLower(filepath.Ext(filename)) {
	case ".pdf":
		return errPDF
	case ".cbz", ".cbr":
		return errComic
	}
	return nil
}

// Sniff identifies the format of a file by content (then extension).
func Sniff(data []byte, filename string) (string, error) {
	ext := strings.ToLower(filepath.Ext(filename))
	switch {
	case ext == ".cbz", ext == ".cbr":
		return "", errComic
	case document(data, ext) != "" && !bookExtensions[ext]:
		return "", model.Rejectf("FMT-002", model.RejectUnsupported, "This is %s, not an EPUB, MOBI or TXT book. Save or convert it as EPUB, and add that.", document(data, ext))
	case bytes.HasPrefix(data, []byte("PK\x03\x04")):
		return "epub", nil
	case mobi.Recognized(data):
		return "mobi", nil
	case bytes.HasPrefix(data, []byte("%PDF")):
		return "", errPDF
	case ext == ".txt" || ext == ".text":
		return "txt", nil
	case bookExtensions[ext]:
		return "", model.Rejectf("FMT-005", model.RejectDamaged, "The file's name ends in %s, but it is not a book in that format. It may be damaged or a download that did not finish; download it again.", ext)
	case looksLikeText(data):
		return "txt", nil
	}
	return "", model.Rejectf("FMT-002", model.RejectUnsupported, "This file is not an EPUB, MOBI or TXT book.")
}

// document names the format of a file that consists of text or of a ZIP
// archive, and would be taken for a text book or a damaged EPUB.
func document(data []byte, ext string) string {
	start := string(bytes.ToLower(bytes.TrimSpace(bytes.TrimPrefix(data[:min(len(data), 1024)], []byte("\xef\xbb\xbf")))))
	isXML := strings.HasPrefix(start, "<?xml")
	switch {
	case ext == ".docx":
		return "a Word document"
	case ext == ".odt":
		return "an OpenDocument text"
	case strings.HasPrefix(start, `{\rtf`):
		return "an RTF document"
	case isXML && strings.Contains(start, "<fictionbook"):
		return "an FB2 book"
	case isXML && strings.Contains(start, "<html"), strings.HasPrefix(start, "<!doctype html"), strings.HasPrefix(start, "<html"):
		return "a web page"
	}
	return ""
}

func looksLikeText(b []byte) bool {
	sample := b[:min(len(b), 8192)]
	if len(sample) == 0 {
		return false
	}
	if utf8.Valid(sample[:max(0, len(sample)-4)]) {
		ctrl := 0
		for _, c := range sample {
			if c < 0x09 || (c > 0x0D && c < 0x20) {
				ctrl++
			}
		}
		return ctrl == 0
	}
	return false
}

// Analyze runs the format-specific front end and the shared EPUB stages.
func Analyze(data []byte, filename string, opt Options) (*Result, error) {
	filename = FileName(filename)
	return guarded(opt.Log, filename, errCrashed, func() (*Result, error) { return analyze(data, filename, opt) })
}

func analyze(data []byte, filename string, opt Options) (*Result, error) {
	if len(data) == 0 {
		return nil, model.Rejectf("FMT-003", model.RejectDamaged, "The file is empty.")
	}
	if int64(len(data)) > MaxSource() {
		return nil, tooLarge()
	}
	r := &Result{log: opt.Log}
	st := &stepper{}
	r.Source = model.Source{
		SHA256:              sha(data),
		Size:                int64(len(data)),
		OriginalFilename:    filename,
		EmbeddedIdentifiers: []model.EmbeddedID{},
		DRM:                 "none",
	}
	var format string
	err := st.run("sniff", func() (string, error) {
		f, err := Sniff(data, filename)
		format = f
		return "", err
	})
	if err != nil {
		return nil, err
	}
	r.Source.DetectedFormat = format
	var book *epub.Book
	switch format {
	case "epub":
		err = st.run("safety_gate", func() (string, error) {
			b, err := epub.Open(data, epub.DefaultLimits)
			book = b
			return "", err
		})
		if err != nil {
			return nil, err
		}
		st.steps = append(st.steps, model.Step{Step: "drm_check", Status: "ok"})
		v := book.Pkg.Version
		switch {
		case strings.HasPrefix(v, "2"):
			r.Source.FormatDetails.EPUBVersion = "2.0"
		case v == "3.0" || v == "3.1" || v == "3.2" || v == "3.3":
			r.Source.FormatDetails.EPUBVersion = v
		default:
			r.Source.FormatDetails.EPUBVersion = "3.0"
		}
		fl := book.FixedLayout
		r.Source.FormatDetails.FixedLayout = &fl
	case "mobi":
		err = st.run("mobi_extract", func() (string, error) {
			files, variant, f, err := mobi.Convert(data)
			if err != nil {
				return "", err
			}
			r.Source.FormatDetails.MobiVariant = variant
			r.Findings = append(r.Findings, f...)
			book, err = epub.OpenFiles(files)
			return "", err
		})
		if err != nil {
			return nil, err
		}
	case "txt":
		err = st.run("txt_structure", func() (string, error) {
			res, err := txt.Convert(data, filename, opt.TxtEncoding)
			if err != nil {
				return "", err
			}
			conf := res.Confidence
			r.Source.FormatDetails.TxtEncoding = res.Encoding
			r.Source.FormatDetails.TxtEncodingConfidence = &conf
			confirmed := res.Confirmed
			r.Source.FormatDetails.TxtEncodingUserConfirmed = &confirmed
			r.Source.FormatDetails.TxtChapterStrategy = res.Strategy
			reflowed := res.Reflowed
			r.Source.FormatDetails.TxtReflowed = &reflowed
			r.Findings = append(r.Findings, res.Findings...)
			r.Encodings = append([]string{res.Encoding}, res.Candidates...)
			if !res.Confirmed && res.Confidence < txt.ConfidenceThreshold {
				r.NeedsConfirm = "txt_encoding"
			}
			book, err = epub.OpenFiles(res.Files)
			if r.NeedsConfirm != "" {
				return "warned", err
			}
			return "", err
		})
		if err != nil {
			return nil, err
		}
	}
	r.Source.DRM = book.DRM.Status
	err = st.run("epub_normalize", func() (string, error) {
		if err := book.Normalize(); err != nil {
			return "", err
		}
		for _, f := range book.Findings {
			if f.Severity == model.SevWarn {
				return "warned", nil
			}
		}
		return "", nil
	})
	if err != nil {
		return nil, err
	}
	r.Book = book
	r.Findings = append(r.Findings, book.Findings...)
	_ = st.run("metadata_normalize", func() (string, error) {
		raw := book.Pkg.ExtractMetadata()
		m, f := NormalizeMetadata(raw, filename)
		r.Metadata = m
		r.Findings = append(r.Findings, f...)
		r.Source.EmbeddedIdentifiers = EmbeddedIDs(raw.Identifiers)
		return "", nil
	})
	r.Text = epub.Fingerprint(book.SpineTexts())
	_ = st.run("cover_normalize", func() (string, error) {
		if book.CoverPath != "" {
			if c, err := cover.Normalize(book.Files.Get(book.CoverPath)); err == nil {
				r.Cover = c
				return "", nil
			}
			r.Findings = append(r.Findings, model.NewFinding("COV-001", model.SevWarn, book.CoverPath, "The cover image could not be read; a plain cover was drawn instead."))
		}
		c, err := cover.Generate(r.Metadata.Title, strings.Join(r.Metadata.AuthorNames(), ", "))
		if err != nil {
			return "warned", nil
		}
		r.Cover = c
		return "", nil
	})
	r.Steps = st.steps
	return r, nil
}

// Build packages the analyzed book for a book_id. KEPUB is used unless the
// book is fixed-layout, the user chose EPUB, or kepubify fails.
func (r *Result) Build(bookID string, preferEPUB bool) (*Artifact, error) {
	return guarded(r.log, r.Source.OriginalFilename, errCrashed, func() (*Artifact, error) { return r.build(bookID, preferEPUB) })
}

func (r *Result) build(bookID string, preferEPUB bool) (*Artifact, error) {
	for _, d := range r.Book.Docs {
		d.Paragraphs = nil // as large as the book, and only analyze needs them
	}
	st := &stepper{}
	a := &Artifact{}
	var findings []model.Finding
	wantKEPUB := !preferEPUB && !r.Book.FixedLayout
	opts := epub.PackageOptions{BookID: bookID, Title: r.Metadata.Title, Language: r.Metadata.Language}
	var data []byte
	if wantKEPUB {
		err := st.run("kepubify", func() (string, error) {
			opts.KEPUB = true
			d, err := guarded(r.log, r.Source.OriginalFilename, errors.New("the converter crashed"), func() ([]byte, error) { return r.Book.Package(opts) })
			data = d
			return "", err
		})
		if err != nil {
			findings = append(findings, model.NewFinding("KEP-001", model.SevWarn, "", "Kobo-format conversion failed (%v); the book is delivered as a standard EPUB instead.", err))
			data = nil
		}
	} else {
		st.steps = append(st.steps, model.Step{Step: "kepubify", Status: "skipped"})
	}
	if data == nil {
		opts.KEPUB = false
		if err := st.run("package", func() (string, error) {
			d, err := r.Book.Package(opts)
			data = d
			return "", err
		}); err != nil {
			return nil, err
		}
		a.Format, a.Renderer = model.FormatEPUB, model.RendererAdobe
	} else {
		st.steps = append(st.steps, model.Step{Step: "package", Status: "ok"})
		a.Format, a.Renderer = model.FormatKEPUB, model.RendererKepub
	}
	if len(data) > 200<<20 {
		return nil, model.Rejectf("PKG-001", model.RejectTooLarge, "The converted book is larger than 200 MB.")
	}
	_ = st.run("lint", func() (string, error) {
		lf := epub.Lint(data, r.Book.Pkg.Path)
		findings = append(findings, lf...)
		if len(lf) > 0 {
			return "failed", nil
		}
		return "", nil
	})
	for _, f := range findings {
		if f.Severity == model.SevError {
			return nil, model.Rejectf("PKG-002", model.RejectDamaged, "The converted book failed its final check, so it was not added. %s (%s)", f.Message, f.Code)
		}
	}
	a.Data = data
	all := append(append([]model.Finding{}, r.Findings...), findings...)
	a.Validation = model.Validation{Status: "pass", Findings: capFindings(all), Measured: r.Book.Measured}
	for _, f := range all {
		if f.Severity == model.SevWarn {
			a.Validation.Status = "pass_with_warnings"
		}
	}
	a.Steps = append(append([]model.Step{}, r.Steps...), st.steps...)
	return a, nil
}

// capFindings keeps the record bounded and messages within schema limits.
func capFindings(in []model.Finding) []model.Finding {
	out := make([]model.Finding, 0, min(len(in), 200))
	for _, f := range in {
		if len(out) >= 200 {
			break
		}
		f.Message = epub.Shorten(f.Message, 1024)
		if f.Path != nil {
			p := epub.Shorten(*f.Path, 1024)
			f.Path = &p
		}
		out = append(out, f)
	}
	return out
}
