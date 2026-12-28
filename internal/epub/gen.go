package epub

import (
	"cmp"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/JonathanJiWu/ebook_sync/internal/imaging"
)

// GenChapter is one chapter of a generated EPUB.
type GenChapter struct {
	Title string // table-of-contents label ("" to leave it out of the TOC)
	Body  string // XHTML body content (well-formed)
	Page  []byte // the whole page instead, with stylesheets of its own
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
	TOC         []TOCEntry        // nil for one that is made of the chapters' titles
	Images      map[string][]byte // file name (under images/) -> data
	Styles      map[string][]byte // file name (under styles/) -> data, for whole pages
	Fonts       map[string][]byte // file name (under fonts/) -> data
	CoverImage  string            // file name in Images, or ""
	CSS         string            // for chapters that have a Body
	RightToLeft bool              // the direction in which pages are turned
	FixedLayout bool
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
	var manifest, spine strings.Builder
	if slices.ContainsFunc(g.Chapters, func(ch GenChapter) bool { return ch.Page == nil }) {
		files.Put("OEBPS/style.css", []byte(cmp.Or(g.CSS, genCSS)))
		manifest.WriteString("    <item id=\"css\" href=\"style.css\" media-type=\"text/css\"/>\n")
	}
	entries := g.TOC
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
		fmt.Fprintf(&manifest, "    <item id=\"%s\" href=\"text/%s.xhtml\" media-type=\"application/xhtml+xml\"/>\n", stem, stem)
		fmt.Fprintf(&spine, "    <itemref idref=\"%s\"/>\n", stem)
		if ch.Title != "" && g.TOC == nil {
			entries = append(entries, TOCEntry{Label: title, Target: zp})
		}
		if ch.Page != nil {
			files.Put(zp, ch.Page)
			continue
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
	}
	if len(entries) == 0 && len(g.Chapters) > 0 {
		entries = append(entries, TOCEntry{Label: bookTitle, Target: "OEBPS/text/" + firstNonEmpty(g.Chapters[0].ID, "ch001") + ".xhtml"})
	}
	for i, n := range slices.Sorted(maps.Keys(g.Styles)) {
		files.Put("OEBPS/styles/"+n, g.Styles[n])
		fmt.Fprintf(&manifest, "    <item id=\"css%d\" href=\"styles/%s\" media-type=\"text/css\"/>\n", i+1, xmlAttrEscape(n))
	}
	for i, n := range slices.Sorted(maps.Keys(g.Fonts)) {
		files.Put("OEBPS/fonts/"+n, g.Fonts[n])
		fmt.Fprintf(&manifest, "    <item id=\"font%d\" href=\"fonts/%s\" media-type=\"%s\"/>\n", i+1, xmlAttrEscape(n), extTypes[path.Ext(n)])
	}
	names := slices.Sorted(maps.Keys(g.Images))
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
	var list func([]TOCEntry)
	list = func(entries []TOCEntry) {
		nav.WriteString("<ol>\n")
		for _, e := range entries {
			target, id, linked := strings.Cut(e.Target, "#")
			target = Relative("OEBPS", target)
			if linked {
				target += "#" + id
			}
			nav.WriteString(`<li><a href="` + xmlAttrEscape(target) + `">` + xmlAttrEscape(Shorten(e.Label, maxLabel)) + "</a>")
			if len(e.Children) > 0 {
				list(e.Children)
			}
			nav.WriteString("</li>\n")
		}
		nav.WriteString("</ol>")
	}
	list(entries)
	files.Put("OEBPS/nav.xhtml", []byte(`<?xml version="1.0" encoding="utf-8"?>
<!DOCTYPE html>
<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops">
<head><title>Contents</title></head>
<body>
<nav epub:type="toc" id="toc"><h1>Contents</h1>`+nav.String()+`</nav>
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
	for _, s := range slices.Sorted(maps.Keys(g.Identifiers)) {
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
	if g.FixedLayout {
		meta.WriteString("    <meta property=\"rendition:layout\">pre-paginated</meta>\n")
	}
	direction := ""
	if g.RightToLeft {
		direction = ` page-progression-direction="rtl"`
	}
	opf := `<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="uid">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:opf="http://www.idpf.org/2007/opf">
` + meta.String() + `  </metadata>
  <manifest>
    <item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/>
    <item id="ncx" href="toc.ncx" media-type="application/x-dtbncx+xml"/>
` + manifest.String() + `  </manifest>
  <spine toc="ncx"` + direction + `>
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
