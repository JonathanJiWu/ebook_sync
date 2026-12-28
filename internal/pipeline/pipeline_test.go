package pipeline

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"log/slog"
	"strings"
	"testing"

	"golang.org/x/text/encoding/charmap"

	"github.com/JonathanJiWu/ebook_sync/internal/model"
	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
)

const bookID = "0b7e6a52-3c1d-4f8e-9a2b-6c5d4e3f2a10"

func TestSniff(t *testing.T) {
	text := []byte("Chapter One\n\nIt was a quiet morning at the harbour.\n")
	page := []byte("<!DOCTYPE html>\n<html><head><title>403 Forbidden</title></head><body>Forbidden</body></html>\n")
	for _, c := range []struct {
		data     []byte
		name     string
		format   string
		rejected string
	}{
		{[]byte("PK\x03\x04rest"), "a.epub", "epub", ""},
		{[]byte("PK\x03\x04rest"), "a.zip", "epub", ""},
		{text, "notes.txt", "txt", ""},
		{text, "notes.md", "txt", ""},
		{text, "notes", "txt", ""},
		// A text file named like a binary book is a damaged download, not a TXT book.
		{text, "book.epub", "", "FMT-005"},
		{page, "Book.EPUB", "", "FMT-005"},
		{page, "book.kepub", "", "FMT-005"},
		{text, "book.mobi", "", "FMT-005"},
		{text, "book.azw3", "", "FMT-005"},
		{[]byte("%PDF-1.7"), "book.pdf", "", "FMT-001"},
		{[]byte("PK\x03\x04rest"), "comic.CBZ", "", "FMT-001"},
		{[]byte("Rar!\x1a\x07"), "comic.cbr", "", "FMT-001"},
		{[]byte{0, 1, 2, 3, 0xff}, "blob.bin", "", "FMT-002"},
	} {
		f, err := Sniff(c.data, c.name)
		var rej *model.Reject
		switch {
		case c.rejected != "":
			if !errors.As(err, &rej) || rej.Code != c.rejected {
				t.Errorf("%s: %q %v, want rejection %s", c.name, f, err, c.rejected)
			}
		case err != nil || f != c.format:
			t.Errorf("%s: %q %v, want %s", c.name, f, err, c.format)
		}
	}
}

func TestEPUBPipeline(t *testing.T) {
	data := testbooks.EPUB(testbooks.Spec{
		Title: "The Quiet Harbor", Author: "Writer, Ada", Cover: true, Series: "Harbor", SeriesIdx: "2.5",
		Chapters: []string{testbooks.Chapter("One", testbooks.Paragraphs("one", 10)...)},
	})
	r, err := Analyze(data, "harbor.epub", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Metadata.Title != "The Quiet Harbor" || r.Metadata.SortTitle != "Quiet Harbor, The" {
		t.Fatalf("title: %+v", r.Metadata)
	}
	if a := r.Metadata.Authors[0]; a.Name != "Ada Writer" || a.FileAs != "Writer, Ada" || a.Role != "author" {
		t.Fatalf("author: %+v", a)
	}
	if r.Metadata.Series == nil || *r.Metadata.Series.Index != 2.5 {
		t.Fatalf("series: %+v", r.Metadata.Series)
	}
	if r.Metadata.Identifiers.ISBN13 != "9780000000002" {
		t.Fatalf("isbn: %+v", r.Metadata.Identifiers)
	}
	if r.Cover == nil || r.Cover.Generated || r.Cover.Width != 600 {
		t.Fatalf("cover: %+v", r.Cover)
	}
	a, err := r.Build(bookID, false)
	if err != nil {
		t.Fatal(err)
	}
	if a.Format != model.FormatKEPUB || a.Validation.Status != "pass" {
		t.Fatalf("artifact: %s %+v", a.Format, a.Validation)
	}
}

func TestFixedLayoutStaysEPUB(t *testing.T) {
	data := testbooks.EPUB(testbooks.Spec{Title: "Comic", Author: "A", FixedLayout: true, Chapters: []string{"Panel one."}})
	r, err := Analyze(data, "comic.epub", Options{})
	if err != nil {
		t.Fatal(err)
	}
	a, err := r.Build(bookID, false)
	if err != nil {
		t.Fatal(err)
	}
	if a.Format != model.FormatEPUB {
		t.Fatalf("fixed layout became %s", a.Format)
	}
}

func TestTXT(t *testing.T) {
	var b strings.Builder
	b.WriteString("CHAPTER I\n\n")
	for i := 0; i < 6; i++ {
		b.WriteString("It was a café morning and the harbor was quiet; the lantern swung over the\nwater while the copper bells of the orchard rang across the meadow again.\n\n")
	}
	b.WriteString("CHAPTER II\n\n")
	for i := 0; i < 6; i++ {
		b.WriteString("Winter came early, and the thread of the valley signal ran out like a ribbon\nof marble under a comet that nobody in the garden had ever seen before.\n\n")
	}
	enc, _ := charmap.Windows1252.NewEncoder().String(b.String())
	r, err := Analyze([]byte(enc), "Jane Doe - Harbor Days.txt", Options{})
	if err != nil {
		t.Fatal(err)
	}
	fd := r.Source.FormatDetails
	if fd.TxtChapterStrategy != "headings" || fd.TxtReflowed == nil || !*fd.TxtReflowed {
		t.Fatalf("format details: %+v", fd)
	}
	if r.Metadata.Title != "Harbor Days" || r.Metadata.Authors[0].Name != "Jane Doe" {
		t.Fatalf("metadata: %+v", r.Metadata)
	}
	if !strings.Contains(strings.Join(r.Book.SpineTexts()[0].Paragraphs, " "), "café") {
		t.Fatalf("encoding not decoded (%s): %v", fd.TxtEncoding, r.Book.SpineTexts()[0].Paragraphs[:2])
	}
	if len(r.Book.SpineTexts()) != 2 {
		t.Fatalf("chapters: %d", len(r.Book.SpineTexts()))
	}
	if _, err := r.Build(bookID, false); err != nil {
		t.Fatal(err)
	}
	// The user-confirmed encoding is recorded as such.
	r2, err := Analyze([]byte(enc), "x.txt", Options{TxtEncoding: "windows-1252"})
	if err != nil || r2.NeedsConfirm != "" || !*r2.Source.FormatDetails.TxtEncodingUserConfirmed {
		t.Fatalf("confirmed: %v %+v", err, r2.Source.FormatDetails)
	}
}

func TestMOBI(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 300, 400))
	for i := range img.Pix {
		img.Pix[i] = 200
	}
	var jb bytes.Buffer
	jpeg.Encode(&jb, img, nil)
	body := `<html><head><guide><reference type="toc" title="Contents" filepos=0000000300 /></guide></head><body>` +
		`<h1>Chapter One</h1><p>` + strings.Join(testbooks.Paragraphs("m", 30), "</p><p>") + `</p>` +
		`<p><img recindex="00001" /></p><p><a filepos=0000000900>Jump</a></p><mbp:pagebreak/>` +
		`<h1>Chapter Two</h1><p>` + strings.Join(testbooks.Paragraphs("n", 30), "</p><p>") + `</p></body></html>`
	data := testbooks.MOBI(testbooks.MOBISpec{Title: "Mobi Book", Author: "Mo Author", HTML: body, Images: [][]byte{jb.Bytes()}, CoverIdx: 1, ASIN: "B000000001"})
	r, err := Analyze(data, "book.mobi", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Metadata.Title != "Mobi Book" || r.Metadata.Authors[0].Name != "Mo Author" || r.Metadata.Identifiers.MobiASIN != "B000000001" {
		t.Fatalf("metadata: %+v", r.Metadata)
	}
	if r.Source.FormatDetails.MobiVariant != "mobi6" {
		t.Fatalf("variant: %+v", r.Source.FormatDetails)
	}
	sp := r.Book.SpineTexts()
	if len(sp) != 2 || !strings.HasPrefix(sp[1].Paragraphs[0], "Chapter Two") {
		t.Fatalf("spine: %d %v", len(sp), sp)
	}
	if r.Cover == nil || r.Cover.Generated || r.Cover.Width != 300 {
		t.Fatalf("cover: %+v", r.Cover)
	}
	if _, err := r.Build(bookID, false); err != nil {
		t.Fatal(err)
	}
	enc := testbooks.MOBI(testbooks.MOBISpec{Title: "Locked", HTML: "<p>x</p>", Encrypt: true})
	var rej *model.Reject
	if _, err := Analyze(enc, "locked.azw", Options{}); !errors.As(err, &rej) || rej.Reason != model.RejectDRM {
		t.Fatalf("encrypted mobi: %v", err)
	}
}

func TestGeneratedCover(t *testing.T) {
	data := testbooks.EPUB(testbooks.Spec{Title: "No Cover Here", Author: "Someone", Chapters: []string{"Text."}, CoverColor: color.RGBA{}})
	r, err := Analyze(data, "x.epub", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Cover == nil || !r.Cover.Generated || r.Cover.Width != 1264 {
		t.Fatalf("cover: %+v", r.Cover)
	}
}

func TestISBN(t *testing.T) {
	cases := map[string]string{"0-306-40615-2": "9780306406157", "978-0-306-40615-7": "9780306406157", "urn:isbn:9780306406150": "", "123": ""}
	for in, want := range cases {
		if got := NormalizeISBN(in); got != want {
			t.Errorf("%s: %q want %q", in, got, want)
		}
	}
}

// A bug that a strange book brings to light must not stop the program: that
// one book is refused, or delivered in the other format, and the log says why.
func TestPanicStaysWithTheBook(t *testing.T) {
	var log bytes.Buffer
	opt := Options{Log: slog.New(slog.NewTextHandler(&log, nil))}
	refused := func(what string, err error) {
		t.Helper()
		var rej *model.Reject
		if !errors.As(err, &rej) || rej.Code != "FMT-006" {
			t.Errorf("%s: %v, want rejection FMT-006", what, err)
		}
		if s := log.String(); !strings.Contains(s, "pipeline_test.go") && !strings.Contains(s, "pipeline.go") {
			t.Errorf("%s: the log does not say where it happened: %q", what, s)
		}
		log.Reset()
	}
	r, err := guarded(opt.Log, "book.epub", errCrashed, func() (*Result, error) { panic("boom") })
	refused("a stage", err)
	if r != nil {
		t.Error("a result came with the error")
	}
	_, err = (&Result{log: opt.Log}).Build(bookID, false)
	refused("Build", err)

	// kepubify expects every chapter to have a body.
	data := testbooks.EPUB(testbooks.Spec{Title: "Frames", Author: "A", Cover: true, Chapters: []string{"<p>One.</p>"}})
	r, err = Analyze(data, "frames.epub", opt)
	if err != nil {
		t.Fatal(err)
	}
	r.Book.Files.Put("OEBPS/text/ch1.xhtml", []byte("<html><head></head><frameset></frameset></html>"))
	a, err := r.Build(bookID, false)
	if err != nil {
		t.Fatal(err)
	}
	if a.Format != model.FormatEPUB || !hasFinding(a.Validation.Findings, "KEP-001") {
		t.Errorf("%s with %+v, want an EPUB and a note", a.Format, a.Validation)
	}
	if !strings.Contains(log.String(), "transform.go") {
		t.Errorf("the log does not say where it happened: %q", log.String())
	}
}

func hasFinding(fs []model.Finding, code string) bool {
	for _, f := range fs {
		if f.Code == code {
			return true
		}
	}
	return false
}
