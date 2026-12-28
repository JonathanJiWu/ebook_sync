package epub

import (
	"archive/zip"
	"bytes"
	"fmt"
	"hash/crc32"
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
		c := kepub.NewConverter()
		for _, it := range p.Items() {
			if !isContentType(it) {
				continue
			}
			src, ok := out[it.Path]
			if !ok {
				continue
			}
			var w bytes.Buffer
			if err := c.TransformContent(&w, bytes.NewReader(src)); err != nil {
				return nil, fmt.Errorf("kepubify: %s: %w", it.Path, err)
			}
			out[it.Path] = w.Bytes()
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

// dosEpoch is 1980-01-01 00:00 in MS-DOS date format.
const dosEpoch = (0 << 9) | (1 << 5) | 1

// WriteZip writes an EPUB container deterministically: mimetype first and
// stored without extra fields or data descriptor, then every other file in
// byte order with a fixed timestamp.
func WriteZip(files map[string][]byte) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	mt := []byte("application/epub+zip")
	hdr := &zip.FileHeader{
		Name:               "mimetype",
		Method:             zip.Store,
		CRC32:              crc32.ChecksumIEEE(mt),
		CompressedSize64:   uint64(len(mt)),
		UncompressedSize64: uint64(len(mt)),
		ModifiedDate:       dosEpoch,
	}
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
		w, err := zw.CreateHeader(&zip.FileHeader{Name: n, Method: zip.Deflate, ModifiedDate: dosEpoch})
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
func Lint(data []byte) []model.Finding {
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
	files, _, err := ReadZip(data, DefaultLimits)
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
	return out
}
