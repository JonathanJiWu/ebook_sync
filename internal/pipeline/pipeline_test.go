package pipeline

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"log/slog"
	"path"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/text/encoding/charmap"

	"github.com/JonathanJiWu/ebook_sync/internal/epub"
	"github.com/JonathanJiWu/ebook_sync/internal/imaging"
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

// TestOtherKindleFiles: a Kindle file that cannot be read is called what it is,
// not a damaged download. Kindle's program for Windows saves protected books as
// .azw files.
func TestOtherKindleFiles(t *testing.T) {
	palm := append(make([]byte, 60), "TEXtREAd"...)
	for _, c := range []struct {
		name, data, code, says string
	}{
		{"B00EXAMPLE_EBOK.azw", "\xeaDRMION\xee" + strings.Repeat("\x01\x9c", 500), "DRM-010", "copy-protected"},
		{"Harbor.azw3", "CONT\x02\x00" + strings.Repeat("\x00\x01", 500), "MOBI-013", "KFX"},
		{"Harbor.kfx", "CONT\x01\x00" + strings.Repeat("\x00\x01", 500), "MOBI-013", "KFX"},
		{"Harbor.azw1", "TPZ0" + strings.Repeat("\x00\x01", 500), "MOBI-002", "Topaz"},
		{"Harbor.prc", string(palm) + strings.Repeat("\x00\x01", 500), "MOBI-004", "PalmDOC"},
		{"Harbor.pdb", string(palm) + strings.Repeat("\x00\x01", 500), "MOBI-004", "PalmDOC"},
	} {
		_, err := Analyze([]byte(c.data), c.name, Options{})
		var rej *model.Reject
		if !errors.As(err, &rej) || rej.Code != c.code || !strings.Contains(rej.Message, c.says) {
			t.Errorf("%s: %v, want %s", c.name, err, c.code)
		}
	}
	if f, err := Sniff([]byte("CONTENTS\n\nChapter One\n"), "book.txt"); err != nil || f != "txt" {
		t.Errorf("a text that begins with its contents: %q %v", f, err)
	}
}

// TestOtherDocuments: a document in another format is refused, not added as a
// text book full of its codes, whatever it is called.
func TestOtherDocuments(t *testing.T) {
	const (
		html  = "<!DOCTYPE html>\n<html><head><title>My story</title></head><body><p>It was a dark &amp; stormy night.</p></body></html>\n"
		xhtml = "\xef\xbb\xbf<?xml version=\"1.0\" encoding=\"utf-8\"?>\n<!-- made by hand -->\n<html xmlns=\"http://www.w3.org/1999/xhtml\"><body><p>It was a dark night.</p></body></html>"
		fb2   = "<?xml version=\"1.0\" encoding=\"windows-1251\"?>\n<FictionBook xmlns=\"http://www.gribuser.ru/xml/fictionbook/2.0\"><body><section><p>\xc3\xeb\xe0\xe2\xe0</p></section></body></FictionBook>"
		rtf   = "{\\rtf1\\ansi\\deff0{\\fonttbl{\\f0 Times New Roman;}}\\f0\\fs24 It was a dark and stormy night.\\par}"
	)
	for _, c := range []struct{ name, data, says string }{
		{"story.html", html, "a web page"},
		{"story.txt", html, "a web page"},
		{"story", "\r\n  <HTML><BODY>It was a dark night.</BODY></HTML>", "a web page"},
		{"story.xhtml", xhtml, "a web page"},
		{"story.fb2", fb2, "an FB2 book"},
		{"story.txt", fb2, "an FB2 book"},
		{"story.rtf", rtf, "an RTF document"},
		{"story.txt", rtf, "an RTF document"},
		{"story.docx", "PK\x03\x04rest", "a Word document"},
		{"story.odt", "PK\x03\x04rest", "an OpenDocument text"},
	} {
		_, err := Analyze([]byte(c.data), c.name, Options{})
		var rej *model.Reject
		if !errors.As(err, &rej) || rej.Code != "FMT-002" || !strings.Contains(rej.Message, c.says) || !strings.Contains(rej.Message, "EPUB") {
			t.Errorf("%s: %v, want it to be called %s", c.name, err, c.says)
		}
	}
	for _, text := range []string{
		"<< The Lighthouse >>\n\nIt was a dark night.\n",
		"<p> is how a web page marks a paragraph, and <html> is how it begins.\n",
		"Chapter 1\n\n<!DOCTYPE html>\n<html>\n\nis how a web page begins.\n",
		"{ 1 }\n\nIt was a dark night.\n",
	} {
		if _, err := Analyze([]byte(text), "book.txt", Options{}); err != nil {
			t.Errorf("%q: %v", text, err)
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

// TestKF8 is AT-06 for KF8, the format of today's Kindle files: chapters in
// pieces, pictures, a stylesheet with a font, links and a list of contents.
func TestKF8(t *testing.T) {
	const chapters = 12
	var picture bytes.Buffer
	if err := jpeg.Encode(&picture, image.NewGray(image.Rect(0, 0, 300, 400)), nil); err != nil {
		t.Fatal(err)
	}
	font := goregular.TTF
	css := `@font-face { font-family: "Own"; src: url(` + testbooks.KindleEmbed(2) + `); }` + "\n" + `h1 { font-family: "Own"; }`
	drawing := `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" viewBox="0 0 300 400" width="100%" height="100%">` +
		`<image width="300" height="400" xlink:href="` + testbooks.KindleEmbed(1) + `?mime=image/jpeg"/></svg>`
	head := `<link rel="stylesheet" type="text/css" href="` + testbooks.KindleFlow(1, "text/css") + `"/>`
	spec := testbooks.KF8Spec{Title: "Kindle Book", Author: "Kay Author", ASIN: "B000000008", CoverIdx: 1,
		Flows: []string{css, drawing}, Resources: [][]byte{picture.Bytes(), testbooks.KindleFont(font)},
		Pages: []testbooks.KF8Page{{Frame: testbooks.KF8Frame("Cover", head),
			Fragments: []string{`<div aid="1"><img alt="Cover" src="` + testbooks.KindleFlow(2, "image/svg+xml") + `"/></div>`}}}}
	for i := 1; i <= chapters; i++ {
		first := 2*i - 1 // the number of the chapter's first fragment
		spec.TOC = append(spec.TOC, testbooks.KindleEntry{Label: fmt.Sprintf("Chapter %d", i), Fragment: first})
		next := `<p aid="N">The end.</p>`
		if i < chapters {
			next = `<p aid="N"><a href="` + testbooks.KindlePos(first+2, 0) + `">Go on</a></p>`
		}
		spec.Pages = append(spec.Pages, testbooks.KF8Page{Frame: testbooks.KF8Frame(fmt.Sprintf("Part %d", i), head), Fragments: []string{
			fmt.Sprintf(`<h1 aid="H%d">Chapter %d</h1><p>`, i, i) + strings.Join(testbooks.Paragraphs(fmt.Sprintf("a%d", i), 20), "</p><p>") + `</p>`,
			`<p><img alt="A lamp" src="` + testbooks.KindleEmbed(1) + `?mime=image/jpg"/></p><p>` + strings.Join(testbooks.Paragraphs(fmt.Sprintf("b%d", i), 20), "</p><p>") + `</p>` + next,
		}})
	}
	r, err := Analyze(testbooks.KF8(spec), "book.mobi", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if m := r.Metadata; m.Title != "Kindle Book" || m.Authors[0].Name != "Kay Author" || m.Identifiers.MobiASIN != "B000000008" || m.Language != "en" {
		t.Errorf("details: %+v", m)
	}
	if v := r.Source.FormatDetails.MobiVariant; v != "kf8" {
		t.Errorf("variant %q", v)
	}
	if r.Cover == nil || r.Cover.Generated || r.Cover.Width != 300 {
		t.Errorf("cover: %+v", r.Cover)
	}
	pages := r.Book.SpineTexts()
	if len(pages) != chapters+1 {
		t.Fatalf("%d pages, want %d", len(pages), chapters+1)
	}
	for i := 1; i <= chapters; i++ {
		p := pages[i].Paragraphs
		if len(p) != 42 || p[0] != fmt.Sprintf("Chapter %d", i) || p[1] != testbooks.Paragraphs(fmt.Sprintf("a%d", i), 20)[0] || p[40] != testbooks.Paragraphs(fmt.Sprintf("b%d", i), 20)[19] {
			t.Errorf("page %d has %d paragraphs, the first %q", i, len(p), p[0])
		}
	}

	a, err := r.Build(bookID, false)
	if err != nil {
		t.Fatal(err)
	}
	if a.Format != model.FormatKEPUB {
		t.Errorf("format %s with %+v", a.Format, a.Validation)
	}
	files, err := epub.ReadZip(a.Data, epub.DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files.Order {
		if data := files.Get(name); bytes.Contains(data, []byte("kindle:")) || bytes.Contains(data, []byte(" aid=")) {
			t.Errorf("%s still has marks of a Kindle file", name)
		}
	}
	// follow returns the file at the end of a link, and its text from there on,
	// without spaces.
	follow := func(from, link string) (string, string) {
		name, start := epub.Resolve(path.Dir(from), link), "<body"
		if _, id, linked := strings.Cut(link, "#"); linked {
			start = `id="` + id + `"`
		}
		_, text, _ := strings.Cut(string(files.Get(name)), start)
		_, text, _ = strings.Cut(text, ">")
		return name, strings.Join(strings.Fields(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(text, "")), "")
	}
	start := func(chapter int) string { return fmt.Sprintf("Chapter%da%dparagraph1:", chapter, chapter) }
	entries := regexp.MustCompile(`<text>(Chapter \d+)</text></navLabel>\s*<content src="([^"]+)"`).FindAllStringSubmatch(string(files.Get("OEBPS/toc.ncx")), -1)
	if len(entries) != chapters {
		t.Fatalf("%d entries in the list of contents, want %d", len(entries), chapters)
	}
	for i, e := range entries {
		page, text := follow("OEBPS/toc.ncx", e[2])
		if e[1] != fmt.Sprintf("Chapter %d", i+1) || !strings.HasPrefix(text, start(i+1)) {
			t.Errorf("entry %d, %s, leads to %s: %.40q", i+1, e[1], page, text)
		}
		body := string(files.Get(page))
		img := regexp.MustCompile(`<img[^>]* src="([^"]+)"`).FindStringSubmatch(body)
		if img == nil || imaging.Sniff(files.Get(epub.Resolve(path.Dir(page), img[1]))) != imaging.JPEG {
			t.Errorf("%s: no picture %v", page, img)
		}
		if i < chapters-1 {
			link := regexp.MustCompile(`<a href="([^"]+)"`).FindStringSubmatch(body)
			if link == nil {
				t.Errorf("%s: no link to the next chapter", page)
				continue
			}
			if _, text := follow(page, link[1]); !strings.HasPrefix(text, start(i+2)) {
				t.Errorf("the link in %s leads to %.40q", page, text)
			}
		}
	}
	// The cover is a drawing around a picture; the stylesheet has a font.
	cover := string(files.Get(r.Book.Pkg.SpineItems()[0].Path))
	if img := regexp.MustCompile(`<image[^>]* xlink:href="([^"]+)"`).FindStringSubmatch(cover); img == nil || imaging.Sniff(files.Get(epub.Resolve("OEBPS/text", img[1]))) != imaging.JPEG {
		t.Errorf("the cover page shows no picture: %s", cover)
	}
	var sheet, own string
	for _, name := range files.Order {
		if strings.HasSuffix(name, ".css") && bytes.Contains(files.Get(name), []byte("@font-face")) {
			sheet = name
		}
	}
	if m := regexp.MustCompile(`url\(["']?([^"')]+)`).FindStringSubmatch(string(files.Get(sheet))); m != nil {
		own = epub.Resolve(path.Dir(sheet), m[1])
	}
	if !bytes.Equal(files.Get(own), font) {
		t.Errorf("the font of the stylesheet %q is %q", sheet, own)
	}
	if !strings.Contains(cover, path.Base(sheet)) {
		t.Errorf("the page does not use the stylesheet %s", sheet)
	}

	spec.Encrypt = true
	var rej *model.Reject
	if _, err := Analyze(testbooks.KF8(spec), "locked.azw3", Options{}); !errors.As(err, &rej) || rej.Reason != model.RejectDRM {
		t.Errorf("a protected KF8 file: %v", err)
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
	const want = "9780306406157"
	cases := map[string]string{"0-306-40615-2": want, "978-0-306-40615-7": want, "urn:isbn:9780306406150": "", "123": "",
		"ISBN-13: 978-0-306-40615-7": want, "ISBN 13 978 0 306 40615 7": want, "isbn13:9780306406157": want, "ISBN\u201110: 0-306-40615-2": want,
		"urn:isbn:0306406152": want, "ISBN 1-338-09913-2": "9781338099133", "ISBN 1338099132": "9781338099133", "eISBN 978-0-306-40615-7 (pbk.)": want}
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

// A nil pointer that is read is reported by the processor, and Windows writes
// that report on the stack of the goroutine. A stage has room for it (see room),
// and Go does not take the room away while it tidies its memory.
func TestRoomForFaults(t *testing.T) {
	_, err := guarded(nil, "", errCrashed, func() (int, error) {
		for range 5 {
			runtime.GC()
		}
		at := onStack()
		useStack()
		if onStack() != at {
			return 0, errors.New("the stack had to be moved to a larger place")
		}
		return 0, nil
	})
	if err != nil {
		t.Error(err)
	}
	for depth := range 300 {
		if _, err := guarded(nil, "", errCrashed, func() (int, error) { return faultAt(depth), nil }); err != errCrashed {
			t.Fatalf("a fault %d calls deep: %v", depth, err)
		}
	}
	runtime.GC() // would find memory that was overwritten
}

// onStack tells where the stack is: the same place for the same caller,
// unless Go moved it in the meantime.
//
//go:noinline
func onStack() uintptr {
	var x byte
	return uintptr(unsafe.Pointer(&x))
}

// useStack needs 32 KB of stack, about three times the longest report.
//
//go:noinline
func useStack() (n int) {
	var used [32 << 10]byte
	for i := range used {
		used[i] = byte(i)
	}
	for i := range used {
		n += int(used[i])
	}
	return n
}

var noBook *Result

//go:noinline
func faultAt(depth int) int {
	if depth > 0 {
		return faultAt(depth-1) + 1
	}
	return len(noBook.Findings)
}

func hasFinding(fs []model.Finding, code string) bool {
	for _, f := range fs {
		if f.Code == code {
			return true
		}
	}
	return false
}
