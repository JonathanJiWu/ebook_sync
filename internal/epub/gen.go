package epub

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/JonathanJiWu/ebook_sync/internal/imaging"
)

// GenChapter is one chapter of a generated EPUB.
type GenChapter struct {
	Title string // table-of-contents label ("" to leave it out of the TOC)
	Body  string // XHTML body content (well-formed)
	ID    string // optional file stem; default chNNN
}

// GenBook describes an EPUB 3 book generated from another format.
type GenBook struct {
	Title       string
	Authors     []string
	Language    string
	Publisher   string
	Date        string
	Description string
	Subjects    []string
	Identifiers map[string]string // scheme -> value, e.g. isbn, mobi-asin
	UniqueID    string
	Chapters    []GenChapter
	Images      map[string][]byte // file name (under images/) -> data
	CoverImage  string            // file name in Images, or ""
	CSS         string
}

const genCSS = `body { margin: 0; padding: 0; }
p { margin: 0; text-indent: 1.2em; text-align: justify; }
p.first, h1 + p, h2 + p, hr + p { text-indent: 0; }
h1, h2 { text-align: center; margin: 1em 0; }
hr.scene { border: none; text-align: center; margin: 1em 0; }
hr.scene::after { content: "* * *"; }
.pre { white-space: pre-wrap; text-indent: 0; }
img { max-width: 100%; }
`

// maxLabel is the length of a title that is written into every page or shown
// in the list of contents, in characters. A book's own title can be longer.
const maxLabel = 300

var languageRE = regexp.MustCompile(`^[A-Za-z]{2,8}(-[A-Za-z0-9]{1,8}){0,4}$`)

// Shorten cuts s to at most n characters.
func Shorten(s string, n int) string {
	runes, cut := 0, 0
	for i := range s {
		if runes == n-1 {
			cut = i
		}
		if runes++; runes > n {
			return strings.TrimSpace(s[:cut]) + "…"
		}
	}
	return s
}

// Generate writes the book as an in-memory EPUB 3 archive (with nav and NCX).
func Generate(g GenBook) *Files {
	if !languageRE.MatchString(g.Language) {
		g.Language = ""
	}
	bookTitle := Shorten(g.Title, maxLabel)
	files := &Files{Data: map[string][]byte{}}
	files.Put("mimetype", []byte("application/epub+zip"))
	files.Put("META-INF/container.xml", containerXML("OEBPS/content.opf"))
	css := g.CSS
	if css == "" {
		css = genCSS
	}
	files.Put("OEBPS/style.css", []byte(css))
	var manifest, spine strings.Builder
	var entries []tocEntry
	for i, ch := range g.Chapters {
		stem := ch.ID
		if stem == "" {
			stem = fmt.Sprintf("ch%03d", i+1)
		}
		zp := "OEBPS/text/" + stem + ".xhtml"
		title := Shorten(ch.Title, maxLabel)
		if title == "" {
			title = bookTitle
		}
		langAttrs := ""
		if g.Language != "" {
			langAttrs = ` lang="` + xmlAttrEscape(g.Language) + `" xml:lang="` + xmlAttrEscape(g.Language) + `"`
		}
		doc := `<?xml version="1.0" encoding="utf-8"?>
<!DOCTYPE html>
<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops"` + langAttrs + `>
<head>
<title>` + xmlAttrEscape(title) + `</title>
<link rel="stylesheet" type="text/css" href="../style.css"/>
</head>
<body>
` + ch.Body + `
</body>
</html>
`
		files.Put(zp, []byte(doc))
		fmt.Fprintf(&manifest, "    <item id=\"%s\" href=\"text/%s.xhtml\" media-type=\"application/xhtml+xml\"/>\n", stem, stem)
		fmt.Fprintf(&spine, "    <itemref idref=\"%s\"/>\n", stem)
		if ch.Title != "" {
			entries = append(entries, tocEntry{Label: title, Target: zp})
		}
	}
	if len(entries) == 0 && len(g.Chapters) > 0 {
		entries = append(entries, tocEntry{Label: bookTitle, Target: "OEBPS/text/" + firstNonEmpty(g.Chapters[0].ID, "ch001") + ".xhtml"})
	}
	names := make([]string, 0, len(g.Images))
	for n := range g.Images {
		names = append(names, n)
	}
	sort.Strings(names)
	for i, n := range names {
		mt := imaging.MediaType(imaging.Sniff(g.Images[n]))
		if mt == "" {
			continue
		}
		files.Put("OEBPS/images/"+n, g.Images[n])
		props := ""
		if n == g.CoverImage {
			props = ` properties="cover-image"`
		}
		fmt.Fprintf(&manifest, "    <item id=\"img%d\" href=\"images/%s\" media-type=\"%s\"%s/>\n", i+1, xmlAttrEscape(n), mt, props)
	}
	var nav strings.Builder
	for _, e := range entries {
		nav.WriteString(`<li><a href="` + xmlAttrEscape(Relative("OEBPS", e.Target)) + `">` + xmlAttrEscape(e.Label) + "</a></li>\n")
	}
	files.Put("OEBPS/nav.xhtml", []byte(`<?xml version="1.0" encoding="utf-8"?>
<!DOCTYPE html>
<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops">
<head><title>Contents</title></head>
<body>
<nav epub:type="toc" id="toc"><h1>Contents</h1><ol>
`+nav.String()+`</ol></nav>
</body>
</html>
`))
	uid := g.UniqueID
	if uid == "" {
		uid = "urn:ebook-sync:generated"
	}
	files.Put("OEBPS/toc.ncx", buildNCX(uid, bookTitle, "OEBPS", entries))
	var meta strings.Builder
	meta.WriteString("    <dc:identifier id=\"uid\">" + xmlAttrEscape(uid) + "</dc:identifier>\n")
	meta.WriteString("    <dc:title>" + xmlAttrEscape(g.Title) + "</dc:title>\n")
	for i, a := range g.Authors {
		fmt.Fprintf(&meta, "    <dc:creator id=\"creator%d\">%s</dc:creator>\n", i+1, xmlAttrEscape(a))
		fmt.Fprintf(&meta, "    <meta refines=\"#creator%d\" property=\"role\" scheme=\"marc:relators\">aut</meta>\n", i+1)
	}
	if g.Language != "" {
		meta.WriteString("    <dc:language>" + xmlAttrEscape(g.Language) + "</dc:language>\n")
	}
	if g.Publisher != "" {
		meta.WriteString("    <dc:publisher>" + xmlAttrEscape(g.Publisher) + "</dc:publisher>\n")
	}
	if g.Date != "" {
		meta.WriteString("    <dc:date>" + xmlAttrEscape(g.Date) + "</dc:date>\n")
	}
	if g.Description != "" {
		meta.WriteString("    <dc:description>" + xmlAttrEscape(g.Description) + "</dc:description>\n")
	}
	for _, s := range g.Subjects {
		meta.WriteString("    <dc:subject>" + xmlAttrEscape(s) + "</dc:subject>\n")
	}
	schemes := make([]string, 0, len(g.Identifiers))
	for s := range g.Identifiers {
		schemes = append(schemes, s)
	}
	sort.Strings(schemes)
	for _, s := range schemes {
		meta.WriteString("    <dc:identifier opf:scheme=\"" + xmlAttrEscape(s) + "\">" + xmlAttrEscape(g.Identifiers[s]) + "</dc:identifier>\n")
	}
	if g.CoverImage != "" {
		for i, n := range names {
			if n == g.CoverImage {
				fmt.Fprintf(&meta, "    <meta name=\"cover\" content=\"img%d\"/>\n", i+1)
			}
		}
	}
	meta.WriteString("    <meta property=\"dcterms:modified\">" + DefaultModified + "</meta>\n")
	opf := `<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="uid">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:opf="http://www.idpf.org/2007/opf">
` + meta.String() + `  </metadata>
  <manifest>
    <item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/>
    <item id="ncx" href="toc.ncx" media-type="application/x-dtbncx+xml"/>
    <item id="css" href="style.css" media-type="text/css"/>
` + manifest.String() + `  </manifest>
  <spine toc="ncx">
` + spine.String() + `  </spine>
</package>
`
	files.Put("OEBPS/content.opf", []byte(opf))
	return files
}

var textEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// EscapeText escapes text for XHTML element content.
func EscapeText(s string) string { return textEscaper.Replace(s) }

// JoinPath joins zip path elements.
func JoinPath(elem ...string) string { return path.Join(elem...) }
