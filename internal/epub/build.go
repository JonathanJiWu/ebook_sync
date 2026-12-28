package epub

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"hash/crc32"
	"path"
	"sort"
	"strings"

	"github.com/pgaskin/kepubify/v4/kepub"

	"github.com/JonathanJiWu/ebook_sync/internal/model"
)

// BookIDElementID is the id of the dc:identifier carrying the hub's book_id.
// The value uses a urn:ebook-sync: scheme rather than urn:uuid: so that it can
// never be mistaken for the identifier Adobe font obfuscation keys on.
const BookIDElementID = "ebsync-book-id"

// BookIDURN returns the embedded identifier value for a book.
func BookIDURN(bookID string) string { return "urn:ebook-sync:book:" + bookID }

// SpanAlgo identifies the kepubify version whose span numbering the hub uses.
const SpanAlgo = "kepubify/4.0.4"

// DefaultModified is written to dcterms:modified when an EPUB 3 book lacks it,
// so that identical inputs always produce identical artifacts.
const DefaultModified = "2000-01-01T00:00:00Z"

// What a book may become as a KEPUB. kepubify wraps every sentence in a
// <span class="koboSpan" id="kobo.1.1">, which makes a chapter of very short
// sentences twenty times as large and takes even more memory.
const (
	spanBytes     = 50
	maxSpans      = DOMRejectNodes // in one chapter
	maxKEPUBBytes = 192 << 20      // all chapters together
)

// PackageOptions controls the final artifact.
type PackageOptions struct {
	BookID   string
	KEPUB    bool
	Title    string // written only if the book has no title
	Language string // written only if the book has no language
}

// Package writes the artifact: the hub's identifier is embedded, KEPUB
// conversion is applied if requested, and the ZIP is written deterministically.
func (b *Book) Package(o PackageOptions) ([]byte, error) {
	p := b.Pkg
	p.SetIdentifier(BookIDElementID, BookIDURN(o.BookID))
	if len(p.DC("title")) == 0 || cleanText(p.DC("title")[0].Text()) == "" {
		p.SetSimpleDC("title", o.Title)
	}
	if len(p.DC("language")) == 0 && o.Language != "" {
		p.SetSimpleDC("language", o.Language)
	}
	if strings.HasPrefix(p.Version, "3") && p.MetaProperty("dcterms:modified") == "" {
		p.SetModified(DefaultModified)
	}
	out := map[string][]byte{}
	for _, name := range b.Files.Order {
		if name == "mimetype" {
			continue
		}
		out[name] = b.Files.Data[name]
	}
	if o.KEPUB {
		// kepubify only gets the chapters. In the package document it marks
		// the cover, which findCover has done, and drops Calibre's notes; it
		// panics if the ID of the cover has a quote or bracket in it.
		p.dropCalibreNotes()
		var chapters []string
		size := 0
		for _, it := range p.Items() {
			if src, ok := out[it.Path]; ok && isContentType(it) {
				n := sentences(src)
				if size += len(src) + n*spanBytes; n > maxSpans || size > maxKEPUBBytes {
					return nil, errors.New("it has too many sentences")
				}
				chapters = append(chapters, it.Path)
			}
		}
		c := kepub.NewConverter()
		for _, name := range chapters {
			var w bytes.Buffer
			if err := c.TransformContent(&w, bytes.NewReader(out[name])); err != nil {
				return nil, fmt.Errorf("kepubify: %s: %w", name, err)
			}
			out[name] = w.Bytes()
		}
	}
	out[p.Path] = p.Doc.Bytes()
	data, err := WriteZip(out)
	if err != nil {
		return nil, err
	}
	b.Measured.TotalUncompressedBytes = 0
	for _, d := range out {
		b.Measured.TotalUncompressedBytes += int64(len(d))
	}
	b.Measured.TotalUncompressedBytes += int64(len("application/epub+zip"))
	for _, it := range p.Items() {
		if isContentType(it) {
			b.Measured.MaxXHTMLBytes = max(b.Measured.MaxXHTMLBytes, int64(len(out[it.Path])))
		}
	}
	return data, nil
}

// sentences returns how many spans kepubify puts into a chapter, roughly: one
// for every piece of text between two tags, and one more after each ".", "!"
// or "?" that a space follows.
func sentences(chapter []byte) int {
	n := 0
	tag, text, stop := false, false, false
	for _, c := range chapter {
		switch {
		case c == '<':
			tag, text, stop = true, false, false
		case c == '>':
			tag = false
		case tag:
		case c == ' ' || c == '\n' || c == '\t' || c == '\r':
			if stop {
				text, stop = false, false
			}
		default:
			if !text {
				n++
				text = true
			}
			if c == '.' || c == '!' || c == '?' {
				stop = true
			} else if c != '"' && c != '\'' && c < 0x80 {
				stop = false
			}
		}
	}
	return n
}

// dosEpoch is 1980-01-01 00:00 in MS-DOS date format.
const dosEpoch = (0 << 9) | (1 << 5) | 1

// entry is the header of a file in the container. The date is set in its old
// form: Modified would add an extra field, which the mimetype must not have.
func entry(name string, method uint16) *zip.FileHeader {
	//lint:ignore SA1019 see above
	return &zip.FileHeader{Name: name, Method: method, ModifiedDate: dosEpoch}
}

// WriteZip writes an EPUB container deterministically: mimetype first and
// stored without extra fields or data descriptor, then every other file in
// byte order with a fixed timestamp.
func WriteZip(files map[string][]byte) ([]byte, error) {
	var buf bytes.Buffer
	size := 0
	for name, content := range files {
		size += len(content) + 2*len(name) + 200
	}
	buf.Grow(size) // pictures hardly pack; growing step by step takes twice the memory
	zw := zip.NewWriter(&buf)
	mt := []byte("application/epub+zip")
	hdr := entry("mimetype", zip.Store)
	hdr.CRC32 = crc32.ChecksumIEEE(mt)
	hdr.CompressedSize64, hdr.UncompressedSize64 = uint64(len(mt)), uint64(len(mt))
	w, err := zw.CreateRaw(hdr)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(mt); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(files))
	for n := range files {
		if n != "mimetype" {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	for _, n := range names {
		w, err := zw.CreateHeader(entry(n, zip.Deflate))
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(files[n]); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Lint re-opens a finished artifact and checks it the way a reader would.
// opf is the path of its package document.
func Lint(data []byte, opf string) []model.Finding {
	var out []model.Finding
	fail := func(code, format string, args ...any) {
		out = append(out, model.NewFinding(code, model.SevError, "", format, args...))
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		fail("LINT-001", "The finished book is not a readable ZIP archive (%v).", err)
		return out
	}
	if len(zr.File) == 0 || zr.File[0].Name != "mimetype" || zr.File[0].Method != zip.Store || len(zr.File[0].Extra) != 0 {
		fail("LINT-002", "The finished book does not start with an uncompressed mimetype entry.")
	}
	files, err := readZip(data, DefaultLimits, func(name string) bool { return name == opf || name == "META-INF/container.xml" })
	if err != nil {
		fail("LINT-003", "The finished book fails the safety gate (%v).", err)
		return out
	}
	pkg, _, err := FindPackage(files)
	if err != nil {
		fail("LINT-004", "The finished book's package document cannot be read (%v).", err)
		return out
	}
	spine := pkg.SpineItems()
	if len(spine) == 0 {
		fail("LINT-005", "The finished book has no chapters in its reading order.")
	}
	for _, it := range spine {
		if !files.Has(it.Path) {
			fail("LINT-006", "The chapter %s is missing from the finished book.", it.Path)
		}
	}
	found := false
	for _, id := range pkg.DC("identifier") {
		if id.Get("id") == BookIDElementID {
			found = true
		}
	}
	if !found {
		fail("LINT-007", "The finished book does not carry its ebook_sync identifier.")
	}
	chapters := map[string]bool{}
	for _, it := range pkg.Items() {
		if isContentType(it) {
			chapters[it.Path] = true
		}
	}
	for _, f := range zr.File {
		switch strings.ToLower(path.Ext(f.Name)) {
		case ".opf", ".ncx", ".xml", ".svg":
		default:
			if f.Name != opf && !chapters[f.Name] {
				continue
			}
		}
		r, err := f.Open()
		if err == nil {
			err = CheckXML(r)
			r.Close()
		}
		switch {
		case err == nil:
		case chapters[f.Name]:
			out = append(out, model.NewFinding("LINT-009", model.SevWarn, f.Name, "The Kobo may not show all of %s: it is not valid XML (%v).", f.Name, err))
		default:
			fail("LINT-008", "%s in the finished book is not valid XML (%v).", f.Name, err)
		}
	}
	return out
}
