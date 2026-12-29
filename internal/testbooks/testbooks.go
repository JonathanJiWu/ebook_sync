// Package testbooks builds small EPUB files for tests and demos.
package testbooks

import (
	"archive/zip"
	"bytes"
	"fmt"
	"html"
	"image"
	"image/color"
	"image/jpeg"
	"math/rand/v2"
	"strings"
)

// Spec describes a test EPUB.
type Spec struct {
	Title       string
	Author      string
	Language    string
	UniqueID    string
	Version     string   // "2.0" or "3.0" (default)
	Chapters    []string // chapter bodies as XHTML fragments (or plain paragraphs separated by blank lines)
	Cover       bool     // include a small JPEG cover; drawing one takes far longer than all the rest
	CoverColor  color.RGBA
	ExtraHead   string            // markup inserted in every chapter's <head>
	ExtraFiles  map[string][]byte // additional zip entries
	ExtraItems  string            // additional manifest XML
	ExtraMeta   string            // additional metadata XML
	Series      string
	SeriesIdx   string
	FixedLayout bool
	NoNCX       bool
	Encryption  string // META-INF/encryption.xml content
	Rights      bool   // add META-INF/rights.xml (Adobe DRM)
}

// Chapter turns plain paragraphs into XHTML.
func Chapter(title string, paras ...string) string {
	var b strings.Builder
	b.WriteString("<h1>" + title + "</h1>\n")
	for _, p := range paras {
		b.WriteString("<p>" + p + "</p>\n")
	}
	return b.String()
}

// EPUB builds the file.
func EPUB(s Spec) []byte {
	if s.Version == "" {
		s.Version = "3.0"
	}
	if s.Language == "" {
		s.Language = "en"
	}
	if s.UniqueID == "" {
		s.UniqueID = "urn:isbn:9780000000002"
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name string, data []byte, store bool) {
		m := zip.Deflate
		if store {
			m = zip.Store
		}
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: m})
		if err != nil {
			panic(err)
		}
		w.Write(data)
	}
	add("mimetype", []byte("application/epub+zip"), true)
	add("META-INF/container.xml", []byte(`<?xml version="1.0"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles>
</container>`), false)
	if s.Encryption != "" {
		add("META-INF/encryption.xml", []byte(s.Encryption), false)
	}
	if s.Rights {
		add("META-INF/rights.xml", []byte(`<?xml version="1.0"?><adept:rights xmlns:adept="http://ns.adobe.com/adept"/>`), false)
	}
	var manifest, spine, nav, ncx strings.Builder
	for i, ch := range s.Chapters {
		id := fmt.Sprintf("ch%d", i+1)
		href := fmt.Sprintf("text/%s.xhtml", id)
		body := ch
		if !strings.Contains(ch, "<") {
			var pb strings.Builder
			for _, p := range strings.Split(ch, "\n\n") {
				pb.WriteString("<p>" + p + "</p>\n")
			}
			body = pb.String()
		}
		doc := `<?xml version="1.0" encoding="utf-8"?>
<!DOCTYPE html>
<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops">
<head><title>` + id + `</title><link rel="stylesheet" type="text/css" href="../style.css"/>` + s.ExtraHead + `</head>
<body>
` + body + `
</body>
</html>`
		add("OEBPS/"+href, []byte(doc), false)
		fmt.Fprintf(&manifest, `    <item id="%s" href="%s" media-type="application/xhtml+xml"/>`+"\n", id, href)
		fmt.Fprintf(&spine, `    <itemref idref="%s"/>`+"\n", id)
		fmt.Fprintf(&nav, `<li><a href="%s">Chapter %d</a></li>`, href, i+1)
		fmt.Fprintf(&ncx, `<navPoint id="np%d" playOrder="%d"><navLabel><text>Chapter %d</text></navLabel><content src="%s"/></navPoint>`, i+1, i+1, i+1, href)
	}
	add("OEBPS/style.css", []byte("p { text-indent: 1em; margin: 0 }\nh1 { text-align: center }\n"), false)
	manifest.WriteString(`    <item id="css" href="style.css" media-type="text/css"/>` + "\n")
	if s.Cover {
		c := s.CoverColor
		if c.A == 0 {
			c = color.RGBA{40, 80, 160, 255}
		}
		img := image.NewRGBA(image.Rect(0, 0, 60, 80))
		for y := 0; y < 80; y++ {
			for x := 0; x < 60; x++ {
				img.Set(x, y, c)
			}
		}
		var jb bytes.Buffer
		jpeg.Encode(&jb, img, &jpeg.Options{Quality: 80})
		add("OEBPS/images/cover.jpg", jb.Bytes(), false)
		props := ` properties="cover-image"`
		if s.Version == "2.0" {
			props = ""
		}
		manifest.WriteString(`    <item id="cover-img" href="images/cover.jpg" media-type="image/jpeg"` + props + `/>` + "\n")
	}
	if s.Version != "2.0" {
		navDoc := `<?xml version="1.0" encoding="utf-8"?>
<!DOCTYPE html>
<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops"><head><title>Contents</title></head>
<body><nav epub:type="toc"><ol>` + nav.String() + `</ol></nav></body></html>`
		add("OEBPS/nav.xhtml", []byte(navDoc), false)
		manifest.WriteString(`    <item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/>` + "\n")
	}
	tocAttr := ""
	if !s.NoNCX {
		ncxDoc := `<?xml version="1.0" encoding="UTF-8"?>
<ncx xmlns="http://www.daisy.org/z3986/2005/ncx/" version="2005-1"><head><meta name="dtb:uid" content="` + s.UniqueID + `"/></head>
<docTitle><text>` + html.EscapeString(s.Title) + `</text></docTitle><navMap>` + ncx.String() + `</navMap></ncx>`
		add("OEBPS/toc.ncx", []byte(ncxDoc), false)
		manifest.WriteString(`    <item id="ncx" href="toc.ncx" media-type="application/x-dtbncx+xml"/>` + "\n")
		tocAttr = ` toc="ncx"`
	}
	for name, data := range s.ExtraFiles {
		add(name, data, false)
	}
	manifest.WriteString(s.ExtraItems)
	meta := ""
	if s.Series != "" {
		meta += `    <meta name="calibre:series" content="` + s.Series + `"/>` + "\n"
		if s.SeriesIdx != "" {
			meta += `    <meta name="calibre:series_index" content="` + s.SeriesIdx + `"/>` + "\n"
		}
	}
	if s.Cover && s.Version == "2.0" {
		meta += `    <meta name="cover" content="cover-img"/>` + "\n"
	}
	if s.FixedLayout {
		meta += `    <meta property="rendition:layout">pre-paginated</meta>` + "\n"
	}
	if s.Version != "2.0" {
		meta += `    <meta property="dcterms:modified">2024-01-01T00:00:00Z</meta>` + "\n"
	}
	meta += s.ExtraMeta
	opf := `<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="` + s.Version + `" unique-identifier="uid">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:opf="http://www.idpf.org/2007/opf">
    <dc:identifier id="uid">` + s.UniqueID + `</dc:identifier>
    <dc:title>` + html.EscapeString(s.Title) + `</dc:title>
    <dc:creator opf:role="aut" opf:file-as="` + s.Author + `">` + s.Author + `</dc:creator>
    <dc:language>` + s.Language + `</dc:language>
` + meta + `  </metadata>
  <manifest>
` + manifest.String() + `  </manifest>
  <spine` + tocAttr + `>
` + spine.String() + `  </spine>
</package>`
	add("OEBPS/content.opf", []byte(opf), false)
	if err := zw.Close(); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

var vocab = strings.Fields(`river lantern harbor quiet orchard copper meadow signal winter thread garden pencil valley marble
	comet ribbon anchor basket candle desert ember feather glacier hollow island jacket kettle ladder mirror needle
	ocean pocket quarry rocket saddle tunnel umbrella velvet wagon yarrow zephyr bramble cinder dapple estuary fable
	gossamer heron inkwell juniper kindle lagoon moss nettle oriole pebble quill rowan sorrel thistle upland willow`)

// Prose returns n chapters of 12 pseudo-random paragraphs. Different seeds
// share almost no 5-word shingles, so they read as different books. edits
// maps a 1-based chapter to the 0-based paragraph replaced by a sentinel
// sentence ("Sentinel sentence for chapter N").
func Prose(seed uint64, n int, edits map[int]int) []string {
	r := rand.New(rand.NewPCG(seed, 7))
	out := make([]string, n)
	for c := range out {
		paras := make([]string, 12)
		for p := range paras {
			w := make([]string, 30)
			for i := range w {
				w[i] = vocab[r.IntN(len(vocab))]
			}
			paras[p] = strings.Join(w, " ") + "."
		}
		if p, ok := edits[c+1]; ok {
			paras[p] = fmt.Sprintf("Sentinel sentence for chapter %d, which this revision changed.", c+1)
		}
		out[c] = Chapter(fmt.Sprintf("Chapter %d", c+1), paras...)
	}
	return out
}

// Paragraphs returns n distinct filler paragraphs seeded by tag.
func Paragraphs(tag string, n int) []string {
	words := []string{"river", "lantern", "harbor", "quiet", "orchard", "copper", "meadow", "signal", "winter", "thread", "garden", "pencil", "valley", "marble", "comet", "ribbon"}
	out := make([]string, n)
	for i := range out {
		var b strings.Builder
		fmt.Fprintf(&b, "%s paragraph %d:", tag, i+1)
		for j := 0; j < 24; j++ {
			b.WriteString(" " + words[(i*7+j*3+len(tag))%len(words)])
		}
		b.WriteString(".")
		out[i] = b.String()
	}
	return out
}
