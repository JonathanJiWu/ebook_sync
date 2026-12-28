package pipeline

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"log/slog"
	"path"
	"strings"
	"testing"

	"github.com/JonathanJiWu/ebook_sync/internal/model"
	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
)

// checkPipeline runs one file through Analyze and Build. Whatever the input:
// nothing panics; every failure is a Reject, which carries a code and a
// message for the user; and an artifact that passes validation is accepted
// again by the pipeline with the same title, so the hub never sends a file
// that it would itself refuse. Its chapters are well-formed XML, or the Kobo
// would show an error in their place.
func checkPipeline(t *testing.T, data []byte, name string) {
	t.Helper()
	var rej *model.Reject
	// A panic is caught and logged; nothing else is logged.
	var log bytes.Buffer
	opt := Options{Log: slog.New(slog.NewTextHandler(&log, nil))}
	defer func() {
		if log.Len() > 0 {
			t.Fatalf("the pipeline panicked: %s", log.String())
		}
	}()
	r, err := Analyze(data, name, opt)
	if err != nil {
		if !errors.As(err, &rej) {
			t.Fatalf("Analyze failed without a reject code: %v", err)
		}
		return
	}
	for _, preferEPUB := range []bool{false, true} {
		a, err := r.Build(bookID, preferEPUB)
		if err != nil {
			if !errors.As(err, &rej) {
				t.Fatalf("Build(preferEPUB=%v) failed without a reject code: %v", preferEPUB, err)
			}
			continue
		}
		if a.Validation.Status == "fail" {
			continue
		}
		checkXML(t, a.Data)
		again, err := Analyze(a.Data, "artifact.epub", opt)
		if err != nil {
			t.Fatalf("the pipeline refuses its own %s artifact: %v", a.Format, err)
		}
		if again.Metadata.Title != r.Metadata.Title {
			t.Fatalf("the title changed in the round trip: %q became %q", r.Metadata.Title, again.Metadata.Title)
		}
	}
}

// checkXML reads the chapters and lists of a finished book as strict XML.
func checkXML(t *testing.T, book []byte) {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(book), int64(len(book)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range zr.File {
		switch strings.ToLower(path.Ext(f.Name)) {
		case ".xhtml", ".html", ".htm", ".opf", ".ncx", ".svg":
		default:
			continue
		}
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		d := xml.NewDecoder(r)
		for err == nil {
			_, err = d.Token()
		}
		if err != io.EOF {
			t.Fatalf("%s is not well-formed XML: %v", f.Name, err)
		}
		r.Close()
	}
}

func FuzzAnalyze(f *testing.F) {
	f.Add(testbooks.EPUB(testbooks.Spec{Title: "Seed", Author: "Ada Writer", Cover: true, Chapters: []string{testbooks.Chapter("One", "A short paragraph.", "Another one.")}}), "seed.epub")
	f.Add(testbooks.EPUB(testbooks.Spec{Title: "Comic", Author: "A", FixedLayout: true, Chapters: []string{"Panel."}}), "comic.epub")
	f.Add(testbooks.EPUB(testbooks.Spec{Title: "Old", Author: "B", Version: "2.0", Chapters: []string{"<p>EPUB 2.</p>"}}), "old.epub")
	f.Add([]byte("Title: Seed\nAuthor: Ada Writer\n\nCHAPTER I\n\nIt was quiet.\n\nCHAPTER II\n\nThen it was not."), "seed.txt")
	f.Add([]byte("\xef\xbb\xbfUTF-8 with a BOM\r\n\r\nand CRLF lines"), "bom.txt")
	f.Add([]byte("caf\xe9 \x93quoted\x94 \x97 dash"), "cp1252.txt")
	f.Add(testbooks.MOBI(testbooks.MOBISpec{Title: "Mobi Seed", Author: "Mo", HTML: "<p>Hello</p><mbp:pagebreak/><p>World</p>"}), "seed.mobi")
	f.Add(testbooks.MOBI(testbooks.MOBISpec{Title: "Locked", HTML: "<p>x</p>", Encrypt: true}), "locked.azw")
	f.Add(testbooks.KF8(testbooks.KF8Spec{Title: "Kindle Seed", Author: "Kay", TOC: []testbooks.KindleEntry{{Label: "One"}}, Flows: []string{"p { margin: 0 }"}, Pages: []testbooks.KF8Page{
		{Frame: testbooks.KF8Frame("One", `<link rel="stylesheet" href="`+testbooks.KindleFlow(1, "text/css")+`"/>`), Fragments: []string{`<h1 aid="1">One</h1><p>Hello</p>`, `<p><a href="` + testbooks.KindlePos(0, 0) + `">up</a></p>`}}}}), "seed.azw3")
	f.Add([]byte("PK\x03\x04garbage"), "broken.epub")
	f.Add([]byte{}, "empty.txt")
	f.Add([]byte("%PDF-1.4"), "x.pdf")
	f.Add([]byte("0"), "\xcd.a")
	f.Fuzz(func(t *testing.T, data []byte, name string) {
		if len(data) > 1<<20 {
			return
		}
		checkPipeline(t, data, name)
	})
}

// FuzzEPUBChapter fuzzes the markup of one chapter inside a well-formed
// EPUB. Mutated zip bytes mostly fail the CRC check; this reaches the
// sanitizer, kepubify and the text fingerprint instead.
func FuzzEPUBChapter(f *testing.F) {
	for _, s := range []string{
		testbooks.Chapter("One", "A short paragraph.", "Another one."),
		`<p>Text <b>bold <i>both</b> italic</i></p>`,
		`<script>alert(1)</script><p onclick="x()">Click</p><iframe src="http://example.com/"></iframe>`,
		`<p>A<img src="../images/missing.jpg"/>B</p><a href="#nowhere">link</a> <a href="javascript:x()">js</a>`,
		`<svg xmlns="http://www.w3.org/2000/svg"><script>x</script><text>Hi</text></svg>`,
		`<p>` + strings.Repeat("word ", 400) + `</p>`,
		`<div><p>Nested</p><div>blocks</div></div><table><tr><td>Cell</td></tr></table><ul><li>item</li></ul>`,
		`<p>&#160;&amp;&lt;&#x1F600;</p><p>Ünïcödé ﬁ ligature, עברית, 中文</p>`,
		`<!-- comment --><?pi data?><p><![CDATA[raw <text>]]></p><p>after</p>`,
		`<p style="position:fixed;background:url(http://example.com/x.png)">styled</p><style>p{}</style>`,
		`<math xmlns="http://www.w3.org/1998/Math/MathML"><mi>x</mi></math><p xml:lang="fr" dir="rtl">texte</p>`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, body string) {
		if len(body) > 64<<10 {
			return
		}
		// A cover of its own: rendering a full-size generated cover would
		// take most of each run.
		data := testbooks.EPUB(testbooks.Spec{Title: "Fuzz", Author: "Ada Writer", Cover: true,
			UniqueID: "urn:uuid:00000000-0000-4000-8000-00000000f022", Chapters: []string{body, "<p>Second chapter.</p>"}})
		checkPipeline(t, data, "fuzz.epub")
	})
}
