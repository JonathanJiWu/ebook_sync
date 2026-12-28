package epub

import (
	"bytes"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/pgaskin/kepubify/_/html/golang.org/x/net/html"
	"github.com/pgaskin/kepubify/_/html/golang.org/x/net/html/atom"
	"golang.org/x/net/html/charset"
	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"

	"github.com/JonathanJiWu/ebook_sync/internal/model"
)

// Content-document limits (plan section 4.3).
const (
	XHTMLWarnBytes   = 512 << 10
	XHTMLLargeBytes  = 2 << 20
	XHTMLRejectBytes = 8 << 20
	MaxChaptersBytes = 128 << 20 // all chapters together
	DOMWarnNodes     = 50000
	DOMRejectNodes   = 250000
	DOMMaxDepth      = 256
)

// Doc is a sanitized content document.
type Doc struct {
	Path       string
	Bytes      []byte   // sanitized polyglot XHTML
	Paragraphs []string // normalized paragraph text (ebsync-text-v1)
	Nodes      int
	Depth      int
	Title      string   // first heading or <title>, for generated tables of contents
	Images     []string // zip paths of referenced images, in document order
	Styles     []string // zip paths of the stylesheets it uses
	TextChars  int
}

// ParseHTML parses a content document the way kepubify does, but keeps the
// text in CDATA sections, which XHTML allows, and reads what is there for
// readers without scripts.
func ParseHTML(b []byte) (*html.Node, error) {
	return html.ParseWithOptions(bytes.NewReader(b),
		html.ParseOptionEnableScripting(false),
		html.ParseOptionIgnoreBOM(true),
		html.ParseOptionLenientSelfClosing(true),
		html.ParseOptionCDATA(true))
}

// RenderHTML renders polyglot XHTML the way kepubify does.
func RenderHTML(doc *html.Node) ([]byte, error) {
	var b bytes.Buffer
	err := html.RenderWithOptions(&b, doc, html.RenderOptionAllowXMLDeclarations(true), html.RenderOptionPolyglot(true))
	return b.Bytes(), err
}

var xmlEncodingRE = regexp.MustCompile(`(?i)^\s*<\?xml[^>]*encoding\s*=\s*["']([A-Za-z0-9._:-]+)["']`)

// ToUTF8 converts a markup document to UTF-8, honouring a BOM, the XML
// declaration and <meta charset>. It reports the encoding it decoded from.
func ToUTF8(b []byte) ([]byte, string, error) {
	switch {
	case bytes.HasPrefix(b, []byte{0xEF, 0xBB, 0xBF}):
		return bytes.ToValidUTF8(b[3:], []byte("\uFFFD")), "utf-8", nil
	case bytes.HasPrefix(b, []byte{0xFF, 0xFE}), bytes.HasPrefix(b, []byte{0xFE, 0xFF}):
		out, _, err := transform.Bytes(unicode.BOMOverride(unicode.UTF8.NewDecoder()), b)
		return out, "utf-16", err
	}
	if utf8.Valid(b) {
		return b, "utf-8", nil
	}
	label := ""
	if m := xmlEncodingRE.FindSubmatch(b); m != nil {
		label = string(m[1])
	}
	if label == "" {
		_, name, _ := charset.DetermineEncoding(b, "")
		label = name
	}
	enc, name := charset.Lookup(label)
	if enc == nil {
		enc, name = charset.Lookup("windows-1252")
	}
	out, _, err := transform.Bytes(enc.NewDecoder(), b)
	return out, name, err
}

// Elements removed together with their content.
var dropElements = map[string]bool{
	"script": true, "iframe": true, "frame": true, "frameset": true, "noframes": true, "noembed": true,
	"embed": true, "base": true, "template": true, "source": true, "track": true, "param": true,
	"input": true, "select": true, "textarea": true, "option": true,
	"datalist": true, "output": true, "keygen": true, "portal": true,
	// SVG animation can rewrite attributes (for example href to javascript:).
	"animate": true, "animatemotion": true, "animatetransform": true, "animatecolor": true,
	"set": true, "discard": true, "handler": true, "listener": true,
}

// Elements replaced by their children. What is inside many of them is there
// for readers that cannot show the element, such as a picture for a film.
var unwrapElements = map[string]bool{
	"object": true, "applet": true, "audio": true, "video": true, "canvas": true, "noscript": true, "button": true,
	"form": true, "blink": true, "marquee": true,
}

// Elements that HTML writes without an end tag. Inside a drawing or a formula
// they are ordinary elements, but cannot be written with something inside.
var voidElements = map[string]bool{
	"area": true, "base": true, "br": true, "col": true, "embed": true, "hr": true, "img": true,
	"input": true, "keygen": true, "link": true, "meta": true, "param": true, "source": true,
	"track": true, "wbr": true,
}

// Attributes that are always removed.
var dropAttrs = map[string]bool{
	"srcset": true, "imagesrcset": true, "action": true, "formaction": true, "background": true, "ping": true,
	"dynsrc": true, "lowsrc": true, "codebase": true, "classid": true, "archive": true,
	"manifest": true, "profile": true, "icon": true, "data": true, "autofocus": true,
	"contenteditable": true, "sizes": true, "integrity": true, "crossorigin": true,
}

// SVG attributes whose value is CSS that can refer to a file.
var paintAttrs = map[string]bool{
	"clip-path": true, "cursor": true, "fill": true, "filter": true, "marker": true, "marker-end": true,
	"marker-mid": true, "marker-start": true, "mask": true, "stroke": true,
}

// Block elements that delimit paragraphs for text fingerprints.
var blockElements = map[string]bool{
	"address": true, "article": true, "aside": true, "blockquote": true, "body": true,
	"caption": true, "center": true, "dd": true, "details": true, "dialog": true, "dir": true,
	"div": true, "dl": true, "dt": true, "fieldset": true, "figcaption": true, "figure": true,
	"footer": true, "form": true, "h1": true, "h2": true, "h3": true, "h4": true, "h5": true,
	"h6": true, "header": true, "hgroup": true, "hr": true, "li": true, "main": true,
	"menu": true, "nav": true, "ol": true, "p": true, "pre": true, "section": true,
	"summary": true, "table": true, "tbody": true, "td": true, "tfoot": true, "th": true,
	"thead": true, "tr": true, "ul": true,
}

// docSanitizer sanitizes one content document. What it leaves is safe, and
// means the same, whether it is read as HTML or as XML, which the Kobo does.
type docSanitizer struct {
	path     string
	dir      string
	renames  map[string]string
	findings []model.Finding
	remote   int
	unsafe   int
	nodes    int
	depth    int
	images   []string
	styles   []string
	prefixes map[string]int  // XML prefixes declared around the current element
	missing  map[string]bool // well-known prefixes used without a declaration
	xmlDecl  bool            // the chapter has an XML declaration
}

// SanitizeDoc parses, cleans and re-renders a content document. renames maps
// zip paths of resources that were renamed (for example WebP converted to JPEG).
func SanitizeDoc(zpath string, raw []byte, renames map[string]string) (*Doc, []model.Finding, error) {
	var findings []model.Finding
	if len(raw) > XHTMLRejectBytes {
		return nil, nil, model.Rejectf("EPUB-010", model.RejectTooLarge, "The chapter %s is %d MB; chapters over %d MB can crash the reader.", zpath, len(raw)>>20, XHTMLRejectBytes>>20)
	}
	b, enc, err := ToUTF8(raw)
	if err != nil {
		return nil, nil, model.Rejectf("EPUB-011", model.RejectDamaged, "The chapter %s uses an unreadable text encoding.", zpath)
	}
	if enc != "utf-8" {
		findings = append(findings, model.NewFinding("EPUB-012", model.SevInfo, zpath, "Converted this chapter from %s to UTF-8.", enc))
	}
	root, err := ParseHTML(b)
	switch {
	case errors.Is(err, html.ErrTooDeep):
		return nil, nil, model.Rejectf("EPUB-014", model.RejectUnsafe, "The chapter %s nests elements more than %d levels deep.", zpath, DOMMaxDepth)
	case errors.Is(err, html.ErrTooLarge):
		return nil, nil, model.Rejectf("EPUB-015", model.RejectTooLarge, "The chapter %s has more than %d elements.", zpath, DOMRejectNodes)
	case err != nil:
		return nil, nil, model.Rejectf("EPUB-013", model.RejectDamaged, "The chapter %s cannot be parsed (%v).", zpath, err)
	}
	s := &docSanitizer{path: zpath, dir: dirOf(zpath), renames: renames, prefixes: map[string]int{"xml": 1}, missing: map[string]bool{}}
	s.walk(root, 0)
	s.finish(root)
	if s.depth > DOMMaxDepth {
		return nil, nil, model.Rejectf("EPUB-014", model.RejectUnsafe, "The chapter %s nests elements %d levels deep (limit %d).", zpath, s.depth, DOMMaxDepth)
	}
	if s.nodes > DOMRejectNodes {
		return nil, nil, model.Rejectf("EPUB-015", model.RejectTooLarge, "The chapter %s has %d elements (limit %d).", zpath, s.nodes, DOMRejectNodes)
	}
	out, err := RenderHTML(root)
	if err != nil {
		return nil, nil, model.Rejectf("EPUB-013", model.RejectDamaged, "The chapter %s cannot be rendered (%v).", zpath, err)
	}
	findings = append(findings, s.findings...)
	if s.remote > 0 {
		findings = append(findings, model.NewFinding("SAN-001", model.SevWarn, zpath, "Removed %d reference(s) to content on the internet; the reader never goes online for a book.", s.remote))
	}
	if s.unsafe > 0 {
		findings = append(findings, model.NewFinding("SAN-002", model.SevInfo, zpath, "Removed %d script, form, media or animation element(s) or attribute(s).", s.unsafe))
	}
	switch {
	case len(out) > XHTMLLargeBytes:
		findings = append(findings, model.NewFinding("EPUB-016", model.SevWarn, zpath, "This chapter is %d KB; chapters over 2 MB open slowly and may run out of memory on the reader.", len(out)>>10))
	case len(out) > XHTMLWarnBytes:
		findings = append(findings, model.NewFinding("EPUB-017", model.SevInfo, zpath, "This chapter is %d KB; it may take a few seconds to open.", len(out)>>10))
	}
	if s.nodes > DOMWarnNodes {
		findings = append(findings, model.NewFinding("EPUB-018", model.SevWarn, zpath, "This chapter has %d elements; page turns may be slow.", s.nodes))
	}
	d := &Doc{Path: zpath, Bytes: out, Nodes: s.nodes, Depth: s.depth, Images: s.images, Styles: s.styles}
	d.Paragraphs, d.Title = extractText(root)
	for _, p := range d.Paragraphs {
		d.TextChars += utf8.RuneCountInString(p)
	}
	return d, findings, nil
}

func dirOf(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[:i]
	}
	return ""
}

// fate is what becomes of an element.
type fate int

const (
	keep   fate = iota // it stays; look at what is inside next
	done               // it stays as it is now, with what is inside
	drop               // it goes, with everything inside
	unwrap             // it goes; what is inside takes its place
)

func (s *docSanitizer) walk(n *html.Node, depth int) {
	s.nodes++
	s.depth = max(s.depth, depth)
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		switch c.Type {
		case html.CommentNode:
			// Comments serve no purpose in a book. The parser reads an XML
			// declaration as one.
			if n.Type == html.DocumentNode && strings.HasPrefix(c.Data, "?xml ") {
				s.xmlDecl = true
			}
			n.RemoveChild(c)
		case html.DoctypeNode:
			cleanDoctype(c)
			s.walk(c, depth+1)
		case html.ElementNode:
			declared := s.declare(c)
			switch s.element(c) {
			case keep:
				s.walk(c, depth+1)
			case drop:
				n.RemoveChild(c)
			case unwrap:
				if c.FirstChild != nil {
					next = c.FirstChild
				}
				for k := c.FirstChild; k != nil; k = c.FirstChild {
					c.RemoveChild(k)
					n.InsertBefore(k, c)
				}
				n.RemoveChild(c)
			}
			for _, p := range declared {
				s.prefixes[p]--
			}
		default:
			c.Data = xmlText(c.Data)
			s.walk(c, depth+1)
		}
		c = next
	}
}

// declare counts the prefixes that an element declares, and returns them.
func (s *docSanitizer) declare(n *html.Node) []string {
	var declared []string
	for _, a := range n.Attr {
		if prefix, key, ok := xmlName(qnameOf(a)); ok && prefix == "xmlns" && namespaceOK(key, xmlText(a.Val)) {
			declared = append(declared, key)
		}
	}
	if n.DataAtom == atom.Svg {
		declared = append(declared, "xlink") // attrs sees to it
	}
	for _, p := range declared {
		s.prefixes[p]++
	}
	return declared
}

// finish puts the XML declaration back and declares prefixes that the
// chapter forgot to.
func (s *docSanitizer) finish(root *html.Node) {
	for c := root.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != html.ElementNode {
			continue
		}
		for _, p := range []string{"epub", "xlink"} {
			if s.missing[p] && !hasAttr(c, "xmlns:"+p) {
				c.Attr = append(c.Attr, html.Attribute{Key: "xmlns:" + p, Val: knownPrefixes[p]})
			}
		}
	}
	if s.xmlDecl {
		root.InsertBefore(&html.Node{Type: html.CommentNode, Data: `?xml version="1.0" encoding="utf-8"?`}, root.FirstChild)
	}
}

// cleanDoctype keeps a doctype that XML allows as well. An old HTML page has
// one that it does not.
func cleanDoctype(n *html.Node) {
	n.Data = "html"
	public, system := false, false
	for _, a := range n.Attr {
		if strings.ContainsFunc(a.Val, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune(" -()+,./:=?;!*#@$_%", r))
		}) {
			n.Attr = nil
			return
		}
		public = public || a.Key == "public" && a.Val != ""
		system = system || a.Key == "system" && a.Val != ""
	}
	if public && !system {
		n.Attr = nil
	}
}

// xmlName splits a name into its prefix and local part, in lower case. ok is
// false for a name that XML does not allow, and for one with letters outside
// ASCII, which no element or attribute of a book has.
func xmlName(name string) (prefix, local string, ok bool) {
	start := true
	for i := 0; i < len(name); i++ {
		switch c := name[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '_':
			start = false
		case !start && (c >= '0' && c <= '9' || c == '-' || c == '.'):
		case !start && c == ':' && prefix == "":
			prefix, start = name[:i], true
		default:
			return "", "", false
		}
	}
	if start {
		return "", "", false
	}
	local = name
	if prefix != "" {
		local = name[len(prefix)+1:]
	}
	return strings.ToLower(prefix), strings.ToLower(local), true
}

// element cleans an element, but not what is inside it, and decides its fate.
func (s *docSanitizer) element(n *html.Node) fate {
	prefix, name, ok := xmlName(n.Data)
	switch {
	case !ok:
		return unwrap
	case name == "set" && n.Namespace == "" && prefix == "":
		return unwrap // not SVG's
	case dropElements[name]:
		s.unsafe++
		return drop
	case prefix != "" && (prefix == "xml" || s.prefixes[prefix] == 0):
		return unwrap // such as Word's <o:p> and <st1:place>
	case voidElements[n.Data] && n.FirstChild != nil:
		return unwrap
	case n.DataAtom == atom.Title && n.Namespace == "" && n.Parent.DataAtom != atom.Head:
		return drop // from a second page in the same file; it is never shown
	case unwrapElements[name]:
		s.unsafe++
		return unwrap
	case name == "xmp", name == "plaintext":
		// What is inside is text, but is not written as such.
		if n.Namespace != "" {
			return unwrap
		}
		n.Data, n.DataAtom, name = "pre", atom.Pre, "pre"
	// Unwrap a previous KEPUB conversion so kepubify starts from clean markup.
	case name == "span" && hasClass(n, "koboSpan"), name == "div" && (attr(n, "id") == "book-columns" || attr(n, "id") == "book-inner"):
		return unwrap
	case name == "style":
		if hasClass(n, "kobostylehacks") || attr(n, "id") == "kobostylehacks" {
			return drop
		}
		s.style(n)
		s.attrs(n, name)
		return done
	case name == "meta":
		if strings.EqualFold(attr(n, "http-equiv"), "refresh") || strings.HasPrefix(attr(n, "name"), "Adept.") {
			s.unsafe++
			return drop
		}
		metaCharset(n)
	case name == "link":
		rel := strings.ToLower(attr(n, "rel"))
		href := attr(n, "href")
		if IsRemote(href) {
			s.removed(href)
			return drop
		}
		if !strings.Contains(rel, "stylesheet") || strings.Contains(rel, "import") {
			return drop
		}
		if t := strings.ToLower(strings.TrimSpace(attr(n, "type"))); t == "" || strings.HasPrefix(t, "text/css") {
			s.styles = append(s.styles, Resolve(s.dir, href))
		}
	case name == "img", name == "image":
		if src := imageSource(n, name); src != "" && !isLocalRef(src) && !isDataImage(src) {
			s.removed(src)
			return drop
		}
	}
	s.attrs(n, name)
	if name == "img" || name == "image" {
		if src := imageSource(n, name); src != "" && isLocalRef(src) && !strings.HasPrefix(src, "#") {
			s.images = append(s.images, Resolve(s.dir, src))
		}
	}
	return keep
}

func imageSource(n *html.Node, name string) string {
	if name == "image" {
		return firstNonEmpty(attrNS(n, "xlink", "href"), attr(n, "href"))
	}
	return attr(n, "src")
}

// style cleans a stylesheet inside a chapter. It is written without escapes,
// so whatever else is inside goes, and SanitizeCSS leaves no markup.
func (s *docSanitizer) style(n *html.Node) {
	var text strings.Builder
	for c := n.FirstChild; c != nil; c = n.FirstChild {
		if c.Type == html.TextNode {
			text.WriteString(c.Data)
		}
		n.RemoveChild(c)
	}
	if text.Len() == 0 {
		return
	}
	// kepubify removes every U+FFFD later on. What is left must not become
	// something else then.
	clean, _ := s.css(strings.ReplaceAll(xmlText(text.String()), "\uFFFD", ""))
	n.AppendChild(&html.Node{Type: html.TextNode, Data: clean})
}

// css cleans CSS. The original stays if nothing in it had to go.
func (s *docSanitizer) css(src string) (clean string, changed bool) {
	b, st := SanitizeCSS([]byte(src), s.rewriteLocal)
	s.remote += st.Remote
	s.unsafe += st.Unsafe
	return string(b), st != cssStats{}
}

// removed counts a reference that was removed.
func (s *docSanitizer) removed(ref string) {
	if isOnline(ref) {
		s.remote++
	} else {
		s.unsafe++
	}
}

var charsetRE = regexp.MustCompile(`(?i)charset\s*=\s*["']?([^\s"';]*)["']?`)

// metaCharset makes a chapter say that it is UTF-8, which it is by now.
func metaCharset(n *html.Node) {
	for i, a := range n.Attr {
		switch {
		case strings.EqualFold(a.Key, "charset") && !strings.EqualFold(strings.TrimSpace(a.Val), "utf-8"):
			n.Attr[i].Val = "utf-8"
		case strings.EqualFold(a.Key, "content") && strings.EqualFold(attr(n, "http-equiv"), "content-type"):
			if m := charsetRE.FindStringSubmatch(a.Val); m != nil && !strings.EqualFold(m[1], "utf-8") {
				n.Attr[i].Val = charsetRE.ReplaceAllString(a.Val, "charset=utf-8")
			}
		}
	}
}

// knownPrefixes are the prefixes that books use, and sometimes forget to
// declare.
var knownPrefixes = map[string]string{"epub": NSEPUB, "xlink": NSXLink}

func hasAttr(n *html.Node, qname string) bool {
	return slices.ContainsFunc(n.Attr, func(a html.Attribute) bool { return qnameOf(a) == qname })
}

func qnameOf(a html.Attribute) string {
	if a.Namespace != "" {
		return a.Namespace + ":" + a.Key
	}
	return a.Key
}

// namespaceRE matches the URIs that people use for namespaces.
var namespaceRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:[A-Za-z0-9._~:/#-]+$`)

// namespaceOK reports whether XML allows a prefix to stand for a namespace.
// Readers stop at one that is no URI.
func namespaceOK(prefix, ns string) bool {
	if prefix == "xml" || prefix == "xmlns" || ns == NSXML || ns == "http://www.w3.org/2000/xmlns/" {
		return false
	}
	_, err := url.Parse(ns)
	return err == nil && namespaceRE.MatchString(ns)
}

// defaultNamespace is what xmlns has to say on an element.
func defaultNamespace(n *html.Node) string {
	switch n.Namespace {
	case "svg":
		return NSSVG
	case "math":
		return NSMathML
	}
	return NSXHTML
}

// attrs filters the attributes of an element.
func (s *docSanitizer) attrs(n *html.Node, name string) {
	ns := defaultNamespace(n)
	hasNS := false
	names := map[string]bool{}
	out := n.Attr[:0]
	for _, a := range n.Attr {
		qname := qnameOf(a)
		prefix, key, ok := xmlName(qname)
		if !ok || names[qname] {
			continue // XML allows neither an odd name nor the same one twice
		}
		a.Val = xmlText(a.Val)
		if prefix != "" && prefix != "xmlns" && s.prefixes[prefix] == 0 {
			if knownPrefixes[prefix] == "" {
				continue
			}
			s.missing[prefix] = true
		}
		switch {
		case qname == "xmlns":
			// Which element it is was decided by the HTML rules.
			if a.Val != ns {
				continue
			}
			hasNS = true
		case prefix == "xmlns":
			if !namespaceOK(key, a.Val) {
				continue
			}
			if key == "xlink" {
				a.Val = NSXLink
			}
		case prefix == "xml" && key == "base":
			continue // could point relative references at the internet
		case strings.HasPrefix(key, "on"):
			s.unsafe++
			continue
		case prefix == "" && dropAttrs[key]:
			continue
		case key == "style":
			clean, _ := s.css(a.Val)
			if a.Val = strings.TrimSpace(clean); a.Val == "" {
				continue
			}
		case key == "href", key == "src", key == "poster", key == "altimg":
			if !s.linkOK(n, name, &a) {
				continue
			}
		case key == "cite", key == "longdesc", key == "usemap":
			if !isLocalRef(a.Val) {
				continue
			}
		case paintAttrs[key]:
			if clean, changed := s.css(a.Val); changed {
				a.Val = strings.TrimSpace(clean)
			}
		}
		names[qname] = true
		out = append(out, a)
	}
	n.Attr = out
	// As XML, an element without a prefix takes the namespace of the one
	// around it.
	if !hasNS && !strings.Contains(n.Data, ":") && (n.Parent == nil || n.Parent.Type != html.ElementNode || defaultNamespace(n.Parent) != ns) {
		n.Attr = append(n.Attr, html.Attribute{Key: "xmlns", Val: ns})
	}
	if n.DataAtom == atom.Svg && !names["xmlns:xlink"] {
		n.Attr = append(n.Attr, html.Attribute{Namespace: "xmlns", Key: "xlink", Val: NSXLink})
	}
}

// linkOK decides whether a URL attribute may stay, rewriting renamed targets.
func (s *docSanitizer) linkOK(n *html.Node, name string, a *html.Attribute) bool {
	v := strings.TrimSpace(a.Val)
	lv := strings.ToLower(v)
	navigational := (name == "a" || name == "area" || n.Namespace == "math") && strings.HasSuffix(strings.ToLower(a.Key), "href")
	switch {
	case v == "":
		return true
	case isLocalRef(v):
		a.Val, _ = s.rewriteLocal(v)
		return true
	case navigational && (strings.HasPrefix(lv, "http://") || strings.HasPrefix(lv, "https://") || strings.HasPrefix(lv, "mailto:")):
		return true
	case (name == "img" || name == "image") && isDataImage(v):
		return true
	}
	s.removed(v)
	return false
}

// rewriteLocal resolves a local reference and rewrites it if its target was
// renamed. Remote references are refused.
func (s *docSanitizer) rewriteLocal(ref string) (string, bool) {
	if !isLocalRef(ref) {
		if isDataImage(ref) {
			return ref, true
		}
		return "", false
	}
	if strings.HasPrefix(ref, "#") || len(s.renames) == 0 {
		return ref, true
	}
	frag := ""
	if i := strings.IndexByte(ref, '#'); i >= 0 {
		frag = ref[i:]
	}
	target := Resolve(s.dir, ref)
	if nt, ok := s.renames[target]; ok {
		return Relative(s.dir, nt) + frag, true
	}
	return ref, true
}

func isLocalRef(v string) bool { return !IsRemote(v) }

func isDataImage(v string) bool {
	lv := strings.ToLower(strings.TrimSpace(v))
	for _, p := range []string{"data:image/png", "data:image/jpeg", "data:image/jpg", "data:image/gif", "data:image/webp"} {
		if strings.HasPrefix(lv, p) {
			return true
		}
	}
	return false
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Namespace == "" && strings.EqualFold(a.Key, key) {
			return a.Val
		}
	}
	return ""
}

func attrNS(n *html.Node, ns, key string) string {
	for _, a := range n.Attr {
		if (a.Namespace == ns && a.Key == key) || (a.Namespace == "" && a.Key == ns+":"+key) {
			return a.Val
		}
	}
	return ""
}

func hasClass(n *html.Node, class string) bool {
	for _, f := range strings.Fields(attr(n, "class")) {
		if f == class {
			return true
		}
	}
	return false
}

// extractText returns the normalized paragraphs of the body and a title.
func extractText(doc *html.Node) ([]string, string) {
	var paras []string
	var cur strings.Builder
	title, heading := "", ""
	flush := func() {
		if t := NormalizeText(cur.String()); t != "" {
			paras = append(paras, t)
		}
		cur.Reset()
	}
	var walk func(n *html.Node, inBody bool)
	walk = func(n *html.Node, inBody bool) {
		switch n.Type {
		case html.TextNode:
			if inBody {
				cur.WriteString(n.Data)
			}
			return
		case html.ElementNode:
			switch n.DataAtom {
			case atom.Script, atom.Style, atom.Head:
				if n.DataAtom == atom.Head {
					if t := findElement(n, atom.Title); t != nil {
						title = NormalizeText(textOf(t))
					}
				}
				return
			case atom.Body:
				inBody = true
			case atom.Br:
				cur.WriteByte(' ')
			case atom.H1, atom.H2, atom.H3:
				if heading == "" {
					heading = NormalizeText(textOf(n))
				}
			}
		}
		block := n.Type == html.ElementNode && blockElements[n.Data] && n.Namespace == ""
		if block {
			flush()
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, inBody)
		}
		if block {
			flush()
		}
	}
	walk(doc, false)
	flush()
	if heading != "" {
		title = heading
	}
	return paras, title
}

func findElement(n *html.Node, a atom.Atom) *html.Node {
	if n.Type == html.ElementNode && n.DataAtom == a {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if f := findElement(c, a); f != nil {
			return f
		}
	}
	return nil
}

func textOf(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(x *html.Node) {
		if x.Type == html.TextNode {
			b.WriteString(x.Data)
		}
		for c := x.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}
