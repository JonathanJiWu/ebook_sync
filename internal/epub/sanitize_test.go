package epub

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/pgaskin/kepubify/v4/kepub"
	xhtml "golang.org/x/net/html"
)

// cssLoads matches CSS that makes a reader fetch something from the internet.
// cssURL matches the start of an address.
var (
	cssLoads = regexp.MustCompile(`(?i)@import([^-\w\x{80}-\x{10FFFF}]|$)|(^|[^-#@\w\x{80}-\x{10FFFF}])(url|src|image|image-set)\(\s*["']?\s*(https?:|[/\\][/\\])`)
	cssURL   = regexp.MustCompile(`(?i)(^|[^-#@\w\x{80}-\x{10FFFF}])url\($`)
)

// cssCode returns a stylesheet the way a reader understands it (CSS Syntax
// Level 3): without comments and escapes. What looks like code but is part
// of a string or was escaped becomes "_".
func cssCode(css string) string {
	in := []rune(strings.NewReplacer("\r\n", "\n", "\r", "\n", "\f", "\n").Replace(css))
	var b strings.Builder
	var end rune // the character that ends the string or the address
	for i := 0; i < len(in); i++ {
		c := in[i]
		next := rune(0)
		if i+1 < len(in) {
			next = in[i+1]
		}
		switch {
		case c == '\\' && next == '\n' && end != 0:
			i++
		case c == '\\' && next != 0 && next != '\n':
			i++
			if c = next; c < 128 && isHex(byte(c)) {
				c = 0
				for n := 0; n < 6 && i < len(in) && in[i] < 128 && isHex(byte(in[i])); n++ {
					c = c*16 + rune(hexVal(byte(in[i])))
					i++
				}
				if i == len(in) || !strings.ContainsRune(" \t\n", in[i]) {
					i--
				}
			}
			if c == '@' || c == '(' || end == 0 && c < 128 && c != '-' && c != '_' && !(c >= '0' && c <= '9' || c|32 >= 'a' && c|32 <= 'z') {
				c = '_'
			}
			b.WriteRune(c)
		case end != 0:
			switch {
			case c == end, c == '\n' && end != ')':
				end = 0
			case c == '@' || c == '(':
				c = '_'
			}
			b.WriteRune(c)
		case c == '/' && next == '*':
			for i += 2; i < len(in) && !(in[i] == '*' && i+1 < len(in) && in[i+1] == '/'); i++ {
			}
			i++
			b.WriteByte(' ')
		default:
			b.WriteRune(c)
			switch {
			case c == '"' || c == '\'':
				end = c
			case c == '(' && cssURL.MatchString(b.String()):
				for i+1 < len(in) && strings.ContainsRune(" \t\n", in[i+1]) {
					i++
				}
				if i+1 < len(in) && in[i+1] != '"' && in[i+1] != '\'' {
					end = ')'
				}
			}
		}
	}
	return b.String()
}

// The tests of the sanitizer rely on cssCode.
func TestCSSCode(t *testing.T) {
	for css, loads := range map[string]bool{
		`@import "x";`: true, `@IMPORT url(x);`: true, `@\69mport "x";`: true, `@\000069 mport "x";`: true, `@imp\6f rt"x"`: true,
		`@import00 "x";`: false, `@import-x "x";`: false, `@im/**/port "x";`: false, `/* @import "x"; */`: false,
		`a { content: "@import" }`: false, `\@import "x";`: false, "a { content: \"\n@import 'x';": true,
		`a { b: url(http://x) }`: true, `a { b: url( "//x") }`: true, `a { b: \75rl('\68ttp://x') }`: true, `a { b: url(http\3a //x) }`: true,
		`a { b: "url(http://x)" }`: false, `a { b: url(x/*http://x) }`: false, `a { b: u/**/rl(http://x) }`: false, `a { b: url\(http://x) }`: false,
		`a { b: image-set("https://x" 1x) }`: true, `a { b: src("//x") }`: true, `a { b: url(http.png) }`: false,
		`a { b: 0url(http://x) }`: false, `a { b: #url(http://x) }`: false,
	} {
		if got := cssLoads.MatchString(cssCode(css)); got != loads {
			t.Errorf("%s: %v, want %v (%q)", css, got, loads, cssCode(css))
		}
	}
}

// unsafeParts lists what a reader would find in a chapter that must not be
// there: scripts, event handlers and references to the internet. It looks at
// the chapter both ways a reader may, as HTML and as XML, and also lists
// what the two disagree about.
func unsafeParts(t *testing.T, chapter []byte) []string {
	t.Helper()
	var bad []string
	style := func(view, css string) {
		if cssLoads.MatchString(cssCode(css)) {
			bad = append(bad, view+": style "+css)
		}
	}
	check := func(view, element string, attrs map[string]string) {
		switch element = strings.ToLower(element); element {
		case "script", "iframe", "object", "embed", "frame", "applet", "animate", "set", "noscript", "base":
			bad = append(bad, view+": <"+element+">")
		}
		for k, v := range attrs {
			k = strings.ToLower(k)
			// What a browser does to an address before it uses it.
			url := strings.ToLower(strings.ReplaceAll(strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(strings.Trim(v, " \x01\x02\x1f\t\r\n")), `\`, "/"))
			link := (element == "a" || element == "area") && k == "href" && (strings.HasPrefix(url, "https://") || strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "mailto:"))
			switch {
			case strings.HasPrefix(k, "on"):
				bad = append(bad, view+": attribute "+k)
			case k == "href" || k == "src" || k == "poster" || k == "altimg" || k == "data" || k == "background" || k == "action":
				if pic, ok := dataImage(v); IsRemote(url) && !link && !(ok && pic == v) {
					bad = append(bad, fmt.Sprintf("%s: %s=%q", view, k, v))
				}
			case k == "style", paintAttrs[k]:
				style(view, v)
			}
		}
	}
	doc, err := xhtml.Parse(bytes.NewReader(chapter))
	if err != nil {
		t.Fatal(err)
	}
	var asHTML, asXML strings.Builder // the text
	for n := range doc.Descendants() {
		switch n.Type {
		case xhtml.ElementNode:
			attrs := map[string]string{}
			for _, a := range n.Attr {
				attrs[a.Key] = a.Val
			}
			check("HTML", n.Data, attrs)
		case xhtml.TextNode:
			// With a prefix, it is a style only as XML.
			if n.Parent.Data == "style" || strings.HasSuffix(n.Parent.Data, ":style") {
				style("HTML", n.Data)
			} else {
				asHTML.WriteString(n.Data)
			}
		}
	}
	d := xml.NewDecoder(bytes.NewReader(chapter))
	var open []string
	declared := map[string]bool{"": true, "xmlns": true, NSXML: true}
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return append(bad, "XML: not well-formed: "+err.Error())
		}
		switch tok := tok.(type) {
		case xml.StartElement:
			open = append(open, tok.Name.Local)
			for _, a := range tok.Attr {
				isNS := a.Name.Space == "xmlns" || a.Name.Space == "" && a.Name.Local == "xmlns"
				if isNS {
					declared[a.Value] = true
				}
				if a.Name.Space == "xmlns" && (a.Name.Local == "xml" || a.Name.Local == "xmlns") {
					bad = append(bad, "XML: xmlns:"+a.Name.Local+" is not allowed")
				}
				// Go does not mind, but browsers stop at a namespace that is no URI.
				if u, err := url.Parse(a.Value); isNS && (err != nil || u.Scheme == "" || strings.ContainsFunc(a.Value, func(r rune) bool { return r <= ' ' || r > '~' || strings.ContainsRune(`<>"{}|\^`+"`", r) })) {
					bad = append(bad, fmt.Sprintf("XML: the namespace %q is not a URI", a.Value))
				}
			}
			if !declared[tok.Name.Space] {
				bad = append(bad, "XML: prefix "+tok.Name.Space+" is not declared")
			}
			check("XML", tok.Name.Local, nil)
			seen := map[xml.Name]bool{}
			for _, a := range tok.Attr {
				if seen[a.Name] {
					bad = append(bad, "XML: attribute "+a.Name.Local+" set twice")
				}
				seen[a.Name] = true
				if !declared[a.Name.Space] {
					bad = append(bad, "XML: prefix "+a.Name.Space+" is not declared")
				}
				if a.Name.Space != "xmlns" {
					check("XML", tok.Name.Local, map[string]string{a.Name.Local: a.Value})
				}
			}
		case xml.EndElement:
			open = open[:len(open)-1]
		case xml.CharData:
			switch {
			case len(open) == 0:
			case open[len(open)-1] == "style":
				style("XML", string(tok))
			default:
				asXML.Write(tok)
			}
		}
	}
	if h, x := NormalizeText(asHTML.String()), NormalizeText(asXML.String()); h != x {
		bad = append(bad, fmt.Sprintf("the text is %q as HTML and %q as XML", h, x))
	}
	return bad
}

// checkChapter sanitizes a chapter, turns it into a KEPUB chapter as well,
// and checks both.
func checkChapter(t *testing.T, chapter string) *Doc {
	t.Helper()
	d, _, err := SanitizeDoc("OEBPS/ch1.xhtml", []byte(chapter), nil)
	if err != nil {
		t.Fatal(err)
	}
	if bad := unsafeParts(t, d.Bytes); len(bad) > 0 {
		t.Errorf("%s\n%q", strings.Join(bad, "\n"), d.Bytes)
	}
	var k bytes.Buffer
	if err := kepub.NewConverter().TransformContent(&k, bytes.NewReader(d.Bytes)); err != nil {
		t.Fatal(err)
	}
	if bad := unsafeParts(t, k.Bytes()); len(bad) > 0 {
		t.Errorf("as a KEPUB: %s\n%q", strings.Join(bad, "\n"), k.Bytes())
	}
	return d
}

// Chapters with something in them that a reader must never get.
var trickyChapters = map[string]string{
	"a comment that turns into markup":      `<body><p>x</p><!--?xml ><script>alert(1)</script>?--></body>`,
	"a second XML declaration":              `<?xml version="1.0"?><!--?xml ><script>alert(1)</script>?--><html><body>x</body></html>`,
	"a comment in a form":                   `<body><form><!--?xml ><script>alert(1)</script>?--><p>x</p></form><span class="koboSpan"><!--?xml ><script>alert(1)</script>?--></span></body>`,
	"a doctype that ends early":             `<!DOCTYPE html PUBLIC "&gt;&lt;script&gt;alert(1)&lt;/script&gt;" "x"><html><body>x</body></html>`,
	"a doctype name with markup":            `<!DOCTYPE html&gt;&lt;script&gt;alert(1)&lt;/script&gt;><html><body>x</body></html>`,
	"elements inside an SVG style":          `<body><svg><style><g onload="alert(1)"></g><script>alert(1)</script></style></svg></body>`,
	"escaped markup inside an SVG style":    `<body><svg><style>&lt;/style>&lt;script&gt;alert(1)&lt;/script&gt;</style></svg></body>`,
	"remote image inside an SVG style":      `<body><svg><style><image href="http://evil.example/x.png"/></style></svg></body>`,
	"script inside xmp":                     `<body><xmp><script>alert(1)</script></xmp></body>`,
	"script inside an SVG xmp":              `<body><svg><xmp>&lt;script&gt;alert(1)&lt;/script&gt;</xmp></svg></body>`,
	"script inside noembed":                 `<body><noembed><script>alert(1)</script></noembed></body>`,
	"script inside noframes":                `<body><noframes><script>alert(1)</script></noframes></body>`,
	"script inside plaintext":               `<body><plaintext><script>alert(1)</script>`,
	"script and style with a prefix":        `<html xmlns:x="http://www.w3.org/1999/xhtml"><body><x:script>alert(1)</x:script><x:style>@import "http://evil.example/x.css";</x:style><x:img src="http://evil.example/x.png" x:onload="x()"/></body></html>`,
	"links with another prefix":             `<body><svg xmlns:l="http://www.w3.org/1999/xlink"><image l:href="http://evil.example/x.png"/><a l:href="javascript:alert(1)">x</a></svg></body>`,
	"SVG that uses another file":            `<body><svg><use href="//evil.example/x.svg#a"/><feImage xlink:href="http://evil.example/a"/><set attributeName="href" to="javascript:x"/></svg><set to="x">y</set></body>`,
	"a frame inside SVG":                    `<body><svg><foreignObject><iframe src="http://evil.example/"></iframe><p onclick="x()">x</p></foreignObject></svg></body>`,
	"an escaped import":                     `<head><style>@\69mport "http://evil.example/x.css";</style></head>`,
	"an import in pieces":                   `<head><style>@im<!--port "http://evil.example/x.css"; @im@import "x";port "http://evil.example/x.css";</style></head>`,
	"an escaped url()":                      `<head><style>p { background: u\72l("http://evil.example/x.png") }</style></head>`,
	"an escaped, unquoted url()":            `<head><style>p { background: \75\72\6c(http://evil.example/x.png) }</style></head>`,
	"an address over two lines":             "<head><style>p { background: url(\"ht\\\ntp://evil.example/x.png\") }</style></head>",
	"image() with a string":                 `<head><style>p { background: image("http://evil.example/x.png") } q { background: im\61ge-set("http://evil.example/x.png" 1x) }</style></head>`,
	"an escaped url() in an attribute":      `<body><p style="background: u\72l(http://evil.example/x.png)">x</p></body>`,
	"SVG paint from the internet":           `<body><svg><rect fill="url(http://evil.example/a.svg#x)" filter="u\72l(//evil.example/f.svg#x)" mask="url('http://evil.example/m.svg')"/></svg></body>`,
	"a quote in an escaped url()":           `<body><svg><rect filter="u\72l(/a.svg')//x mask=url('http://evil.example/m.svg')"/></svg></body>`,
	"backslashes in an image address":       `<body><img src="\\evil.example\x.png"/><img src="/\evil.example/x.png"/></body>`,
	"a tab in an image address":             `<body><img src="/&#9;/evil.example/x.png"/><img src="ht&#10;tp://evil.example/x.png"/></body>`,
	"a tab in a stylesheet address":         `<head><link rel="stylesheet" href="&#9;//evil.example/x.css"/><meta http-equiv="Refresh" content="0;url=http://evil.example/"/></head>`,
	"control characters before javascript:": `<body><a href="&#1;javascript:alert(1)">x</a><a href="java&#9;script:alert(1)">x</a></body>`,
	"a page inside a link":                  `<body><a href="data:text/html,&lt;script&gt;alert(1)&lt;/script&gt;">x</a><a href="file:///etc/passwd">y</a></body>`,
	"MathML links":                          `<body><math href="javascript:alert(1)" altimg="http://evil.example/x.png"><mi xlink:href="javascript:alert(1)">x</mi></math></body>`,
	"a handler set twice":                   `<body><img src="x.png" onerror="alert(1)" onerror="alert(2)"/></body>`,
	"a character that kepubify removes":     "<head><style>@im\uFFFDport 'http://evil.example/z.css'; p { background: u\uFFFDrl(http://evil.example/x.png); cursor: url('\\0//evil.example/y') }</style></head>",
	"names that look like others":           "<body><scr\x00ipt>x</scr\x00ipt><p o\u212Bn=x on\u212Aeyup=y>z</p></body>",
}

// Chapters as old programs and hands wrote them.
var sloppyChapters = map[string]string{
	"control characters":           "<body><p title=\"a\x02b\">one\x01 two\x1a three\x0b four\x0c five\uFFFE</p></body>",
	"an attribute twice":           `<body><p class="a" class="b" CLASS="c">x</p></body>`,
	"a stray quote in a tag":       `<body><p class="a"">x</p><p align=center"">y</p></body>`,
	"a tag opened inside a tag":    `<body><p<b>x</b></p></body>`,
	"Word's empty paragraphs":      `<body><p>x<o:p>&nbsp;</o:p></p><st1:place w:st="on">Paris</st1:place></body>`,
	"Word's own HTML":              `<html xmlns:o="urn:schemas-microsoft-com:office:office" xmlns="http://www.w3.org/TR/REC-html40"><body><p>x<o:p>y</o:p></p></body></html>`,
	"epub:type without its prefix": `<html><body><section epub:type="chapter"><p>x</p></section></body></html>`,
	"XML declaration not at start": `<!DOCTYPE html><?xml version="1.0"?><html><body>x</body></html>`,
	"an old doctype":               `<!DOCTYPE HTML PUBLIC "-//W3C//DTD HTML 4.01 Transitional//EN"><html><body>x</body></html>`,
	"SVG with its own prefix":      `<body><svg:svg xmlns:svg="http://www.w3.org/2000/svg"><svg:g><svg:title>t</svg:title></svg:g></svg:svg></body>`,
	"SVG without its namespace":    `<body><p>x</p><svg xmlns:xlink="http://www.w3.org/1999/xlink"><image xlink:href="a.png"/></svg><svg xlink:href="#a"><g/></svg></body>`,
	"HTML inside SVG":              `<body><svg><foreignObject><p>x</p></foreignObject></svg></body>`,
	"MathML with a link":           `<body><math xlink:href="#a"><mi>x</mi></math></body>`,
	"HTML's empty tags in SVG":     `<body><svg><col>x</col></svg>y</body>`,
	"namespaces that XML forbids":  `<body xmlns:a="" xmlns:xml="x" xmlns:xmlns="y" xmlns:b="http://www.w3.org/XML/1998/namespace"><a:p>x</a:p><b:p b:q="r">y</b:p><p xmlns="http://www.w3.org/2000/svg">z</p></body>`,
	"namespaces that are no URI":   `<body xmlns:a="‡ttp://x/" xmlns:b="a b" xmlns:c="http://x:y:z/" xmlns:d="none" xmlns:e="http://x/%zz"><a:p a:q="r">x</a:p><b:p b:q="r">y</b:p><c:p c:q="r">z</c:p><d:p>1</d:p><e:p>2</e:p></body>`,
	"what only looks like one":     `<body xml:xmlns="y"><p>x</p></body>`,
	"a comment with two dashes":    `<body><!-- a -- b --->x</body>`,
	"an attribute named <":         `<body><p <=1 >x</p><p a<b=1>y</p><p =z>w</p></body>`,
	"numbers as names":             `<body><p 1=2>x</p><p -a=2>y</p></body>`,
	"a style with odd characters":  `<head><style>p > a { content: "<&" } a[x]]><b {}</style></head><body><p style="content: ']]>&amp;'">x</p></body>`,
	"characters that XML forbids":  `<head><style>p { background: url(a\1 b\e c\fffe d\ffff e\b.png) }</style></head><body><p style="background: url('\1f\7f\d')">x</p></body>`,
}

// No markup makes it past the sanitizer that a reader would run, or that
// would make it go online.
func TestSanitizerHoldsAgainstTricks(t *testing.T) {
	for name, chapter := range trickyChapters {
		t.Run(name, func(t *testing.T) { checkChapter(t, chapter) })
	}
}

// The Kobo reads chapters as XML: one that is not well-formed shows an error
// instead of the text. Sloppy HTML, as in many old books, comes out well-formed.
func TestSloppyChaptersComeOutWellFormed(t *testing.T) {
	// As XML, an element is only a paragraph or a drawing in the right namespace.
	namespaces := map[string]string{
		"html": NSXHTML, "body": NSXHTML, "p": NSXHTML, "section": NSXHTML,
		"svg": NSSVG, "g": NSSVG, "image": NSSVG, "foreignObject": NSSVG, "math": NSMathML, "mi": NSMathML,
	}
	for name, chapter := range sloppyChapters {
		t.Run(name, func(t *testing.T) {
			doc := checkChapter(t, chapter)
			if doc.TextChars == 0 {
				t.Errorf("the text is gone: %s", doc.Bytes)
			}
			d := xml.NewDecoder(bytes.NewReader(doc.Bytes))
			for tok, err := d.Token(); err == nil; tok, err = d.Token() {
				if e, ok := tok.(xml.StartElement); ok && !strings.HasPrefix(e.Name.Space, "urn:") {
					if want := namespaces[e.Name.Local]; want != "" && e.Name.Space != want {
						t.Errorf("<%s> is in the namespace %q: %s", e.Name.Local, e.Name.Space, doc.Bytes)
					}
				}
			}
		})
	}
}

// XHTML can hold text in CDATA sections. HTML has none, so the parser read
// them as comments and the text was lost.
func TestTextInCDATA(t *testing.T) {
	d := checkChapter(t, `<html xmlns="http://www.w3.org/1999/xhtml"><head><style><![CDATA[p > a { color: red }]]></style></head>`+
		`<body><p>If <![CDATA[a < b &amp;& c]]>, stop.</p><pre><![CDATA[<script>alert(1)</script>]]></pre><!-- <![CDATA[ not this ]]> --></body></html>`)
	if want := []string{"If a < b &amp;& c, stop.", "<script>alert(1)</script>"}; !slices.Equal(d.Paragraphs, want) {
		t.Errorf("the text is %q", d.Paragraphs)
	}
	if !strings.Contains(string(d.Bytes), "p > a { color: red }") {
		t.Errorf("the style is gone: %s", d.Bytes)
	}
}

// Some chapters are several pages glued together. Readers do not show the
// titles in the middle, so they are not part of the text either.
func TestTitleInTheMiddle(t *testing.T) {
	d := checkChapter(t, `<html><head><title>One</title></head><body><p>First.</p></body></html>`+
		`<html><head><title>Two</title></head><body><p>Second.</p><svg><title>A drawing</title></svg></body></html>`)
	if want := []string{"First.", "Second.", "A drawing"}; !slices.Equal(d.Paragraphs, want) || d.Title != "One" {
		t.Errorf("the text is %q, the title %q", d.Paragraphs, d.Title)
	}
}

// A chapter is UTF-8 when it comes out, and says so.
func TestChapterSaysItIsUTF8(t *testing.T) {
	for _, meta := range []string{
		`<meta charset="windows-1252">`,
		`<meta http-equiv="Content-Type" content="text/html; charset=windows-1252">`,
		`<meta http-equiv="content-type" content="text/html charset='iso-8859-1'"/>`,
	} {
		d, _, err := SanitizeDoc("a.html", []byte("<html><head>"+meta+"</head><body>caf\xe9</body></html>"), nil)
		if err != nil {
			t.Fatal(err)
		}
		if s := string(d.Bytes); strings.Contains(s, "1252") || strings.Contains(s, "8859") || !strings.Contains(strings.ToLower(s), "charset") || !strings.Contains(s, "café") {
			t.Errorf("%s came out as %s", meta, s)
		}
	}
}

// Whatever the chapter: what comes out is safe and well-formed, reads the
// same as HTML and as XML, and stays as it is when it is sanitized again.
func FuzzSanitizeDoc(f *testing.F) {
	f.Add("0<svg><xmp>00")                                                  // HTML takes a <pre> out of a drawing
	f.Add("<!DOCTYPE html [<!ENTITY a 'b&#62;'>]><p title=\"&a;\">&a;</p>") // see ownEntities
	f.Add("<p>\u2014 caf\xe9 \x93x\x94</p>")                                // see mostlyUTF8
	for _, m := range []map[string]string{trickyChapters, sloppyChapters} {
		for _, c := range m {
			f.Add(c)
		}
	}
	f.Fuzz(func(t *testing.T, chapter string) {
		if len(chapter) > 16<<10 {
			return
		}
		if _, _, err := SanitizeDoc("OEBPS/ch1.xhtml", []byte(chapter), nil); err != nil {
			return
		}
		d := checkChapter(t, chapter)
		again, _, err := SanitizeDoc("OEBPS/ch1.xhtml", d.Bytes, nil)
		if err != nil {
			t.Fatalf("refused the second time: %v", err)
		}
		if !slices.Equal(d.Paragraphs, again.Paragraphs) {
			t.Fatalf("the text changed from %q to %q", d.Paragraphs, again.Paragraphs)
		}
	})
}
