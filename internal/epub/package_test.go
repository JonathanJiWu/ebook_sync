package epub

import (
	"archive/zip"
	"bytes"
	"io"
	"strings"
	"testing"
)

// finish runs a book through every stage and returns the finished file's
// package document.
func finish(t *testing.T, data []byte, kepub bool) (*Book, *Package) {
	t.Helper()
	b, err := Open(data, DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Normalize(); err != nil {
		t.Fatal(err)
	}
	out, err := b.Package(PackageOptions{BookID: "x", KEPUB: kepub})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range Lint(out) {
		t.Errorf("the finished book: %s %s", f.Code, f.Message)
	}
	zr, err := zip.NewReader(bytes.NewReader(out), int64(len(out)))
	if err != nil {
		t.Fatal(err)
	}
	files := &Files{Data: map[string][]byte{}}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		d, err := io.ReadAll(rc)
		if err != nil {
			t.Fatal(err)
		}
		files.Put(f.Name, d)
	}
	pkg, _, err := FindPackage(files)
	if err != nil {
		t.Fatal(err)
	}
	return b, pkg
}

const (
	pngMagic = "\x89PNG\r\n\x1a\nnot really"
	onePage  = `<html><body><p>x</p></body></html>`
	pageItem = `<item id="c" href="c.xhtml" media-type="application/xhtml+xml"/>`
	pageRef  = `<itemref idref="c"/>`
)

// The ID of the cover is text from a stranger. Quotes and brackets in it used
// to stop the whole program: kepubify put it into a search expression.
func TestOddCoverIDs(t *testing.T) {
	for _, id := range []string{"it's", "say &quot;cover&quot;", "cover[1]", "[[", "'", "a/b", "//", "ünï"} {
		t.Run(id, func(t *testing.T) {
			meta := `<meta name="cover" content="` + id + `"/>`
			// It names an image.
			data := bookOf(t, opfOf(meta, pageItem+`<item id="`+id+`" href="i.png" media-type="image/png"/>`, pageRef),
				map[string]string{"c.xhtml": onePage, "i.png": pngMagic})
			b, pkg := finish(t, data, true)
			if b.CoverPath != "i.png" {
				t.Errorf("cover %q", b.CoverPath)
			}
			it := pkg.ItemByPath("i.png")
			if it == nil || it.Properties != "cover-image" || pkg.MetaName("cover") != it.ID {
				t.Errorf("the cover is not marked: %+v, %q", it, pkg.MetaName("cover"))
			}
			// It names nothing.
			finish(t, bookOf(t, opfOf(meta, pageItem, pageRef), map[string]string{"c.xhtml": onePage}), true)
		})
	}
}

// Calibre's notes about itself are left out of a KEPUB, as kepubify does.
func TestCalibreNotes(t *testing.T) {
	data := bookOf(t, opfOf(`<meta name="calibre:timestamp" content="2020-01-01"/><meta name="calibre:series" content="S"/>`+
		`<dc:contributor xmlns:opf="http://www.idpf.org/2007/opf" opf:role="bkp">calibre (5.0)</dc:contributor><dc:contributor>Someone</dc:contributor>`, pageItem, pageRef),
		map[string]string{"c.xhtml": onePage})
	_, pkg := finish(t, data, true)
	if pkg.MetaName("calibre:timestamp") != "" || pkg.MetaName("calibre:series") != "S" {
		t.Errorf("metadata: %s", pkg.Metadata.Text())
	}
	if c := pkg.DC("contributor"); len(c) != 1 || c[0].Text() != "Someone" {
		t.Errorf("%d contributors", len(c))
	}
}

// Some books list a file twice under two IDs. It is one file: it is handled
// once, and what refers to either ID still finds it.
func TestFileListedTwice(t *testing.T) {
	data := bookOf(t, opfOf(`<meta name="cover" content="pic2"/>`,
		`<item id="pic" href="i.png" media-type="image/png"/><item id="pic2" href="i.png" media-type="image/png"/>`+
			`<item id="c" href="c.xhtml" media-type="application/xhtml+xml"/><item id="c2" href="C.xhtml" media-type="application/xhtml+xml" properties="nav"/>`+
			`<item id="d" href="d.xhtml" media-type="application/xhtml+xml"/>`,
		`<itemref idref="c2"/><itemref idref="d"/>`),
		map[string]string{
			"i.png":   pngMagic,
			"c.xhtml": `<html><body><nav><ol><li><a href="d.xhtml">The start</a></li></ol></nav></body></html>`,
			"d.xhtml": onePage,
		})
	b, pkg := finish(t, data, true)
	if b.CoverPath != "i.png" {
		t.Errorf("cover %q", b.CoverPath)
	}
	seen := map[string]string{}
	for _, it := range pkg.Items() {
		if prev, ok := seen[it.Path]; ok {
			t.Errorf("%s is listed as %s and %s", it.Path, prev, it.ID)
		}
		seen[it.Path] = it.ID
	}
	if it := pkg.ItemByID(pkg.MetaName("cover")); it == nil || it.Path != "i.png" {
		t.Errorf("the cover is %+v", it)
	}
	var spine []string
	for _, it := range pkg.SpineItems() {
		spine = append(spine, it.Path)
	}
	if got := strings.Join(spine, " "); got != "c.xhtml d.xhtml" {
		t.Errorf("reading order %q", got)
	}
	if ncx := string(b.Files.Get("toc.ncx")); !strings.Contains(ncx, "The start") {
		t.Errorf("the contents page was not used: %s", ncx)
	}
}

// Files that ebook_sync adds never differ from one of the book's only by
// letter case: such an archive is refused, by ebook_sync too.
func TestAddedNamesDoNotCollide(t *testing.T) {
	data := bookOf(t, opfOf("", `<item id="i" href="i.png" media-type="image/png"/><item id="w" href="w.webp" media-type="image/webp"/>`, `<itemref idref="i"/>`),
		map[string]string{"i.png": pngMagic, "w.webp": "", "TOC.ncx": "x", "EBSYNC-page-i.xhtml": onePage})
	finish(t, data, true)
}
