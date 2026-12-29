package epub

import (
	"archive/zip"
	"bytes"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/JonathanJiWu/ebook_sync/internal/model"
	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
)

const testBookID = "3f1c2b9a-8d7e-4c6b-9a5f-1e2d3c4b5a69"

func build(t *testing.T, data []byte, kepubOut bool) (*Book, []byte) {
	t.Helper()
	b, err := Open(data, DefaultLimits)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := b.Normalize(); err != nil {
		t.Fatalf("normalize: %v", err)
	}
	out, err := b.Package(PackageOptions{BookID: testBookID, KEPUB: kepubOut, Title: "x", Language: "en"})
	if err != nil {
		t.Fatalf("package: %v", err)
	}
	if f := Lint(out, b.Pkg.Path); len(f) > 0 {
		t.Fatalf("lint: %+v", f)
	}
	return b, out
}

func unzip(t *testing.T, data []byte) map[string]string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		var b bytes.Buffer
		b.ReadFrom(rc)
		rc.Close()
		out[f.Name] = b.String()
	}
	return out
}

// TestLint: the last look at a finished book finds what a reader would stop at.
// A damaged chapter is worth a warning; with everything else, the book stays.
func TestLint(t *testing.T) {
	b, book := build(t, testbooks.EPUB(testbooks.Spec{Title: "T", Author: "A", Chapters: []string{testbooks.Chapter("One", "x"), testbooks.Chapter("Two", "y")}}), true)
	opf, chapter := b.Pkg.Path, b.Pkg.SpineItems()[1].Path
	list := b.Pkg.ItemByID(b.Pkg.Spine.Get("toc")).Path
	// with changes one file of the book; an empty one is left out.
	with := func(name string, change func(string) string) []byte {
		all := map[string][]byte{}
		for n, s := range unzip(t, book) {
			all[n] = []byte(s)
		}
		if s := change(string(all[name])); s != "" {
			all[name] = []byte(s)
		} else {
			delete(all, name)
		}
		data, err := WriteZip(all)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	to := func(s string) func(string) string { return func(string) string { return s } }
	without := func(what string) func(string) string {
		return func(s string) string {
			if !strings.Contains(s, what) {
				t.Fatalf("there is no %q in %s", what, s)
			}
			return strings.ReplaceAll(s, what, "")
		}
	}
	var packed bytes.Buffer
	w := zip.NewWriter(&packed)
	for _, name := range append([]string{"mimetype"}, slices.Sorted(maps.Keys(unzip(t, book)))...) {
		if name != "mimetype" || packed.Len() == 0 {
			f, err := w.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			f.Write([]byte(unzip(t, book)[name]))
			w.Flush()
		}
	}
	w.Close()
	for name, c := range map[string]struct {
		data []byte
		want string
	}{
		"as it should be":         {book, ""},
		"no ZIP":                  {[]byte("hello"), "LINT-001 error"},
		"mimetype is packed":      {packed.Bytes(), "LINT-002 error"},
		"a file outside the book": {with("../x", to("x")), "LINT-003 error"},
		"no package document":     {with(opf, to("")), "LINT-004 error"},
		"no reading order":        {with(opf, func(s string) string { return regexp.MustCompile(`<itemref[^>]*>`).ReplaceAllString(s, "") }), "LINT-005 error"},
		"a missing chapter":       {with(chapter, to("")), "LINT-006 error"},
		"no identifier":           {with(opf, without(BookIDElementID)), "LINT-007 error"},
		"a damaged list":          {with(list, without("</navMap>")), "LINT-008 error"},
		"a damaged drawing":       {with("OEBPS/a.SVG", to("<svg><g></svg>")), "LINT-008 error"},
		"a damaged XML file":      {with("OEBPS/a.xml", to("<a b=c/>")), "LINT-008 error"},
		"a damaged chapter":       {with(chapter, without("</body>")), "LINT-009 warn"},
		"another file, damaged":   {with("OEBPS/a.txt", to("<a b=c/>")), ""},
	} {
		got := ""
		for _, f := range Lint(c.data, opf) {
			got = strings.TrimSpace(got + " " + f.Code + " " + string(f.Severity))
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func TestKEPUBConversion(t *testing.T) {
	data := testbooks.EPUB(testbooks.Spec{
		Title: "The Test", Author: "Ada Writer", Cover: true,
		Chapters: []string{testbooks.Chapter("One", testbooks.Paragraphs("a", 5)...), testbooks.Chapter("Two", testbooks.Paragraphs("b", 5)...)},
	})
	b, out := build(t, data, true)
	files := unzip(t, out)
	ch := files["OEBPS/text/ch1.xhtml"]
	if !strings.Contains(ch, `class="koboSpan"`) || !strings.Contains(ch, `id="book-columns"`) {
		t.Fatalf("no kobo spans:\n%s", ch)
	}
	if !strings.Contains(files["OEBPS/content.opf"], BookIDURN(testBookID)) {
		t.Fatalf("identifier missing:\n%s", files["OEBPS/content.opf"])
	}
	if b.CoverPath != "OEBPS/images/cover.jpg" {
		t.Fatalf("cover = %q", b.CoverPath)
	}
	// Deterministic: same input, same bytes.
	_, out2 := build(t, data, true)
	if !bytes.Equal(out, out2) {
		t.Fatal("packaging is not deterministic")
	}
	// Re-converting our own KEPUB yields the same text fingerprint.
	b2, _ := build(t, out, true)
	f1 := Fingerprint(b.SpineTexts())
	f2 := Fingerprint(b2.SpineTexts())
	if f1.Fingerprint.OverallSHA256 != f2.Fingerprint.OverallSHA256 {
		t.Fatalf("fingerprint changed after re-conversion:\n%v\n%v", b.SpineTexts()[0].Paragraphs, b2.SpineTexts()[0].Paragraphs)
	}
	if Similarity(f1.MinHash, f2.MinHash) != 1 {
		t.Fatal("minhash differs")
	}
}

func TestSanitize(t *testing.T) {
	data := testbooks.EPUB(testbooks.Spec{
		Title: "Unsafe", Author: "Mallory",
		ExtraHead: `<script>alert(1)</script><link rel="stylesheet" href="http://evil.example/x.css"/><meta http-equiv="refresh" content="0;url=http://evil.example"/>`,
		Chapters: []string{`<p onclick="steal()">Hello <a href="javascript:alert(1)">bad</a> <a href="https://example.org/">good</a></p>
<img src="http://evil.example/track.png"/><iframe src="http://evil.example"></iframe>
<p style="position: fixed; background: url(http://evil.example/bg.png)">styled</p>
<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink"><a xlink:href="javascript:x()"><text>t</text></a><set attributeName="href" to="javascript:x()"/></svg>`},
		ExtraFiles: map[string][]byte{"OEBPS/evil.css": []byte(`@import url("http://evil.example/a.css"); p { background: url('http://evil.example/b.png'); behavior: url(x.htc); color: red }`)},
		ExtraItems: `    <item id="evil" href="evil.css" media-type="text/css"/>` + "\n",
	})
	_, out := build(t, data, false)
	files := unzip(t, out)
	ch := files["OEBPS/text/ch1.xhtml"]
	for _, bad := range []string{"<script", "onclick", "javascript:", "evil.example", "<iframe", "refresh", "fixed", "<set"} {
		if strings.Contains(ch, bad) {
			t.Errorf("chapter still contains %q:\n%s", bad, ch)
		}
	}
	if !strings.Contains(ch, "https://example.org/") {
		t.Errorf("external link was removed:\n%s", ch)
	}
	css := files["OEBPS/evil.css"]
	for _, bad := range []string{"@import", "evil.example", "behavior"} {
		if strings.Contains(css, bad) {
			t.Errorf("css still contains %q: %s", bad, css)
		}
	}
	if !strings.Contains(css, "color: red") && !strings.Contains(css, "color:red") {
		t.Errorf("css lost a safe declaration: %s", css)
	}
}

func TestRejections(t *testing.T) {
	drm := testbooks.EPUB(testbooks.Spec{Title: "Locked", Author: "A", Chapters: []string{"x"}, Rights: true})
	var r *model.Reject
	if _, err := Open(drm, DefaultLimits); !errors.As(err, &r) || r.Reason != model.RejectDRM {
		t.Fatalf("adept: %v", err)
	}
	enc := testbooks.EPUB(testbooks.Spec{Title: "Locked", Author: "A", Chapters: []string{"x"}, Encryption: `<encryption xmlns="urn:oasis:names:tc:opendocument:xmlns:container" xmlns:enc="http://www.w3.org/2001/04/xmlenc#"><enc:EncryptedData><enc:EncryptionMethod Algorithm="http://www.w3.org/2001/04/xmlenc#aes128-cbc"/><enc:CipherData><enc:CipherReference URI="OEBPS/text/ch1.xhtml"/></enc:CipherData></enc:EncryptedData></encryption>`})
	if _, err := Open(enc, DefaultLimits); !errors.As(err, &r) || r.Reason != model.RejectDRM {
		t.Fatalf("encrypted: %v", err)
	}
	font := testbooks.EPUB(testbooks.Spec{Title: "Fonts", Author: "A", Chapters: []string{"x"},
		ExtraFiles: map[string][]byte{"OEBPS/f.ttf": []byte("garbage-obfuscated")},
		ExtraItems: `<item id="f" href="f.ttf" media-type="font/ttf"/>`,
		Encryption: `<encryption xmlns="urn:oasis:names:tc:opendocument:xmlns:container" xmlns:enc="http://www.w3.org/2001/04/xmlenc#"><enc:EncryptedData><enc:EncryptionMethod Algorithm="http://www.idpf.org/2008/embedding"/><enc:CipherData><enc:CipherReference URI="OEBPS/f.ttf"/></enc:CipherData></enc:EncryptedData></encryption>`})
	b, err := Open(font, DefaultLimits)
	if err != nil || b.DRM.Status != "font_obfuscation_only" {
		t.Fatalf("font obfuscation: %v %+v", err, b)
	}
	// Path traversal.
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("../evil.txt")
	w.Write([]byte("x"))
	zw.Close()
	if _, err := Open(buf.Bytes(), DefaultLimits); !errors.As(err, &r) || r.Code != "ZIP-010" {
		t.Fatalf("traversal: %v", err)
	}
	// Zip bomb: 4 MiB of zeros compresses far beyond 100:1.
	buf.Reset()
	zw = zip.NewWriter(&buf)
	w, _ = zw.Create("bomb.xhtml")
	w.Write(make([]byte, 4<<20))
	zw.Close()
	if _, err := Open(buf.Bytes(), DefaultLimits); !errors.As(err, &r) || r.Code != "ZIP-008" {
		t.Fatalf("bomb: %v", err)
	}
}

func TestXXEIgnored(t *testing.T) {
	doc, err := ParseXML([]byte(`<?xml version="1.0"?><!DOCTYPE r [<!ENTITY x SYSTEM "file:///etc/passwd">]><r>&x;</r>`))
	if err != nil {
		return // refusing is fine too
	}
	if strings.Contains(doc.Text(), "root:") {
		t.Fatal("external entity was expanded")
	}
}

func TestDiff(t *testing.T) {
	p1 := testbooks.Paragraphs("a", 20)
	p2 := append([]string(nil), p1...)
	p2[10] = "A corrected paragraph."
	mk := func(chs ...[]string) TextFingerprint {
		var st []SpineText
		for i, c := range chs {
			st = append(st, SpineText{Href: "text/ch" + itoa(i+1) + ".xhtml", Paragraphs: c, Markup: []byte(strings.Join(c, ""))})
		}
		return Fingerprint(st)
	}
	f1 := mk(p1, testbooks.Paragraphs("b", 5))
	f2 := mk(p2, testbooks.Paragraphs("b", 5))
	blobs := map[string][]byte{}
	for k, v := range f1.Blobs {
		blobs[k] = v
	}
	for k, v := range f2.Blobs {
		blobs[k] = v
	}
	d := Diff(f1.Fingerprint, f2.Fingerprint, 1, false, func(s string) []byte { return blobs[s] })
	if d.SpineChanges[0].Change != model.ChangeTextChanged || *d.SpineChanges[0].FirstChangedParagraph != 10 {
		t.Fatalf("diff: %+v", d.SpineChanges[0])
	}
	if d.SpineChanges[1].Change != model.ChangeUnchanged || d.AnchorRisk != "low" {
		t.Fatalf("diff: %+v", d)
	}
	if got := ChapterChange(d, "/mnt/onboard/x!OEBPS!OEBPS/text/ch2.xhtml"); got != model.ChangeUnchanged {
		t.Fatalf("chapter change = %q", got)
	}
	if s := Similarity(f1.MinHash, f2.MinHash); s < 0.8 {
		t.Fatalf("similarity %v", s)
	}
}
