package epub

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/png"
	"io"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/JonathanJiWu/ebook_sync/internal/model"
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
	for _, f := range Lint(out, b.Pkg.Path) {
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
				map[string]string{"c.xhtml": onePage, "i.png": pngOf(t, 3, 4)})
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
			"i.png":   pngOf(t, 3, 4),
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
		map[string]string{"i.png": pngOf(t, 3, 4), "w.webp": "", "TOC.ncx": "x", "EBSYNC-page-i.xhtml": onePage})
	finish(t, data, true)
}

// A chapter that begins with a drawing, as many title pages do, is still a
// chapter: it was taken for an image, and removed if it was not perfect XML.
func TestChapterWithADrawingIsNotAnImage(t *testing.T) {
	data := bookOf(t, opfOf("", pageItem, pageRef), map[string]string{
		"c.xhtml": `<?xml version="1.0"?><html><body><svg width="1"><g/></svg><p>1 < 2</p></body></html>`,
	})
	b, pkg := finish(t, data, true)
	if len(pkg.SpineItems()) != 1 || b.Docs["c.xhtml"] == nil || b.Docs["c.xhtml"].Paragraphs[0] != "1 < 2" {
		t.Errorf("the chapter is gone: %+v", b.Findings)
	}
}

// A picture or drawing that the book forgot to list is shown like any other,
// so it is checked like any other.
func TestUnlistedFiles(t *testing.T) {
	const page = `<html><body><p>x</p><img src="i/pic.dat"/><img src="i/a.svg"/><img src="i/b.bmp"/></body></html>`
	svg := `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script><rect id="r"/></svg>`
	bmp := "BM\x3a\x00\x00\x00\x00\x00\x00\x00\x36\x00\x00\x00\x28\x00\x00\x00\x01\x00\x00\x00\x01\x00\x00\x00\x01\x00\x18\x00" + strings.Repeat("\x00", 24) + "\xff\x00\x00\x00"
	b, pkg := finish(t, bookOf(t, opfOf("", pageItem, pageRef), map[string]string{
		"c.xhtml": page, "i/pic.dat": pngOf(t, 10, 10), "i/a.svg": svg, "i/b.bmp": bmp, "i/notes.txt": "nobody shows me", "x.js": "alert(1)",
	}), true)
	if s := string(b.Files.Get("i/a.svg")); strings.Contains(s, "alert") || !strings.Contains(s, `id="r"`) {
		t.Errorf("the drawing is %q", s)
	}
	if b.Files.Has("i/b.bmp") || !b.Files.Has("i/b.png") || !strings.Contains(string(b.Docs["c.xhtml"].Bytes), `src="i/b.png"`) {
		t.Errorf("the BMP image was not converted: %v", b.Files.Order)
	}
	for name, mediaType := range map[string]string{"i/pic.dat": "image/png", "i/a.svg": "image/svg+xml", "i/b.png": "image/png"} {
		if it := pkg.ItemByPath(name); it == nil || it.MediaType != mediaType {
			t.Errorf("%s is listed as %+v", name, it)
		}
	}
	if b.Files.Has("x.js") || b.Files.Has("i/notes.txt") {
		t.Errorf("the files are %v", b.Files.Order)
	}

	// 40,000 x 40,000 pixels: a reader could run out of memory.
	big := []byte(pngOf(t, 10, 10))
	copy(big[16:], "\x00\x00\x9c\x40\x00\x00\x9c\x40")
	binary.BigEndian.PutUint32(big[29:], crcOf(big[12:29]))
	// The same as a JPEG of a kind that only other programs can read.
	arithmetic := "\xff\xd8\xff\xc9\x00\x0b\x08\x9c\x40\x9c\x40\x01\x01\x11\x00"
	// A GIF that does not say so.
	const lying = "GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff,\x00\x00\x00\x00\x40\x9c\x40\x9c\x00\x02\x02\x44\x01\x00;"
	for name, pic := range map[string]string{"PNG": string(big), "JPEG": arithmetic, "GIF": lying} {
		b, err := Open(bookOf(t, opfOf("", pageItem, pageRef), map[string]string{"c.xhtml": page, "i/pic.dat": pic}), DefaultLimits)
		if err != nil {
			t.Fatal(err)
		}
		var rej *model.Reject
		if err := b.Normalize(); !errors.As(err, &rej) || rej.Code != "IMG-004" {
			t.Errorf("a huge unlisted %s: %v", name, err)
		}
	}
}

func crcOf(b []byte) uint32 { return crc32.ChecksumIEEE(b) }

func pngOf(t *testing.T, w, h int) string {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// What makes a file a stylesheet is how the book uses it, not its name.
func TestStylesheetsWithOtherNames(t *testing.T) {
	const css = `@import "http://evil.example/a.css"; p { color: red }`
	b, _ := finish(t, bookOf(t, opfOf("", pageItem+`<item id="s" href="listed.style" media-type="text/css"/><item id="x" href="page.xpgt" media-type="application/vnd.adobe-page-template+xml"/>`, pageRef), map[string]string{
		"c.xhtml": `<html><head><link rel="stylesheet" href="listed.style"/><link rel="alternate stylesheet" type="Text/CSS; charset=x" href="linked.dat?v=1"/>` +
			`<link rel="stylesheet" type="application/vnd.adobe-page-template+xml" href="page.xpgt"/></head><body><p>x</p></body></html>`,
		"listed.style": css, "linked.dat": css, "page.xpgt": `<ade:template xmlns:ade="http://ns.adobe.com/2006/ade"/>`,
	}), true)
	for _, name := range []string{"listed.style", "linked.dat"} {
		if s := string(b.Files.Get(name)); strings.Contains(s, "evil") || !strings.Contains(s, "color: red") {
			t.Errorf("%s is %q", name, s)
		}
	}
	if s := string(b.Files.Get("page.xpgt")); !strings.Contains(s, `<ade:template xmlns:ade="http://ns.adobe.com/2006/ade"/>`) {
		t.Errorf("Adobe's page template is not CSS: %q", s)
	}
}

// A stylesheet of many megabytes is no stylesheet: it would only fill the
// memory of the computer and the reader.
func TestHugeStylesheet(t *testing.T) {
	b, _ := finish(t, bookOf(t, opfOf("", pageItem+`<item id="s" href="s.css" media-type="text/css"/>`, pageRef), map[string]string{
		"c.xhtml": onePage, "s.css": repeat(300_000, func(i int) string { return "p." + strconv.Itoa(i) + " { margin: 0 }\n" }),
	}), true)
	if n := len(b.Files.Get("s.css")); n != 0 {
		t.Errorf("%d bytes are left", n)
	}
	if !slices.ContainsFunc(b.Findings, func(f model.Finding) bool { return f.Code == "CSS-001" && f.Severity == model.SevWarn }) {
		t.Errorf("nothing says so: %+v", b.Findings)
	}
	// A font inside a stylesheet makes it large, but does not stay.
	b, _ = finish(t, bookOf(t, opfOf("", pageItem+`<item id="s" href="s.css" media-type="text/css"/>`, pageRef), map[string]string{
		"c.xhtml": onePage, "s.css": `@font-face { font-family: a; src: url(data:font/woff;base64,` + noise(3<<20) + `) } p { color: red }`,
	}), true)
	if s := string(b.Files.Get("s.css")); len(s) > 200 || !strings.Contains(s, "color: red") {
		t.Errorf("%d bytes are left: %.200s", len(s), s)
	}
}

// noise returns n characters that do not compress well.
func noise(n int) string {
	r := rand.New(rand.NewPCG(1, 2))
	b := make([]byte, n)
	for i := range b {
		b[i] = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"[r.IntN(64)]
	}
	return string(b)
}

// Only what would go online is called that.
func TestFindingsTellTheInternetApart(t *testing.T) {
	online := func(b *Book) int {
		n := 0
		for _, f := range b.Findings {
			if strings.Contains(f.Message, "internet") {
				n++
			}
		}
		return n
	}
	for css, want := range map[string]int{
		`@import "other.css";`: 0,
		`@font-face { font-family: a; src: url(data:font/woff;base64,AAAA) }`: 0,
		`p { background: url(file:///x) }`:                                    0,
		`@import url("http://evil.example/a.css");`:                           1,
		`@import '//evil.example/a.css' screen;`:                              1,
		`p { background: url(https://evil.example/a.png) }`:                   1,
	} {
		for _, inside := range []bool{false, true} {
			files := map[string]string{"c.xhtml": onePage, "s.css": css}
			if inside {
				files = map[string]string{"c.xhtml": `<html><head><style>` + css + `</style></head><body><p>x</p></body></html>`, "s.css": ""}
			}
			b, _ := finish(t, bookOf(t, opfOf("", pageItem+`<item id="s" href="s.css" media-type="text/css"/>`, pageRef), files), true)
			if n := online(b); n != want {
				t.Errorf("%s (in the chapter: %v): %+v", css, inside, b.Findings)
			}
			if !slices.ContainsFunc(b.Findings, func(f model.Finding) bool { return strings.HasPrefix(f.Code, "SAN-") }) {
				t.Errorf("%s (in the chapter: %v): nothing is said", css, inside)
			}
		}
	}
}

// The kind of an identifier is an attribute in EPUB 2. EPUB 3 has none, and
// calibre writes the kind in front of the identifier there.
func TestIdentifiers(t *testing.T) {
	const uuid = "4e5ae5ae-0c5a-4d35-9a5e-3b6ed0b2c111"
	want := map[string]string{"isbn": "9780141439761", "mobi_asin": "B00ABCDEFG", "calibre_uuid": uuid}
	for name, metadata := range map[string]string{
		"EPUB 2":           `<dc:identifier opf:scheme="ISBN">9780141439761</dc:identifier><dc:identifier opf:scheme="MOBI-ASIN">B00ABCDEFG</dc:identifier><dc:identifier opf:scheme="calibre">` + uuid + `</dc:identifier>`,
		"EPUB 3":           `<dc:identifier>isbn:9780141439761</dc:identifier><dc:identifier>mobi-asin:B00ABCDEFG</dc:identifier><dc:identifier>calibre:` + uuid + `</dc:identifier><dc:identifier>http://www.gutenberg.org/11</dc:identifier>`,
		"with a label":     `<dc:identifier>ISBN-13: 9780141439761</dc:identifier><dc:identifier>asin:B00ABCDEFG</dc:identifier><dc:identifier>calibre:` + uuid + `</dc:identifier>`,
		"a store's number": `<dc:identifier>urn:isbn:9780141439761</dc:identifier><dc:identifier>amazon:B00ABCDEFG</dc:identifier><dc:identifier id="calibre_id">urn:uuid:` + uuid + `</dc:identifier>`,
	} {
		b, err := Open(bookOf(t, opfOf(metadata, "", ""), nil), DefaultLimits)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := map[string]string{}
		for _, id := range b.Pkg.ExtractMetadata().Identifiers {
			if id.Scheme != "epub_unique_id" {
				got[id.Scheme] = id.Value[strings.LastIndexAny(id.Value, ": ")+1:]
			}
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s: read as %v, want %v", name, got, want)
		}
	}
}
