package epub

import (
	"bytes"
	"errors"
	"regexp"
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
	TextChars  int
}

// ParseHTML parses a content document the way kepubify does.
func ParseHTML(b []byte) (*html.Node, error) {
	return html.ParseWithOptions(bytes.NewReader(b),
		html.ParseOptionEnableScripting(true),
		html.ParseOptionIgnoreBOM(true),
		html.ParseOptionLenientSelfClosing(true))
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
	"script": true, "noscript": true, "iframe": true, "frame": true, "frameset": true,
	"object": true, "embed": true, "applet": true, "base": true, "template": true,
	"audio": true, "video": true, "source": true, "track": true, "canvas": true,
	"input": true, "button": true, "select": true, "textarea": true, "option": true,
	"datalist": true, "output": true, "keygen": true, "portal": true, "param": true,
	// SVG animation can rewrite attributes (for example href to javascript:).
	"animate": true, "animatemotion": true, "animatetransform": true, "animatecolor": true,
	"set": true, "discard": true, "handler": true, "listener": true,
}

// Elements replaced by their children.
var unwrapElements = map[string]bool{"form": true, "blink": true, "marquee": true}

// Attributes that are always removed.
var dropAttrs = map[string]bool{
	"srcset": true, "action": true, "formaction": true, "background": true, "ping": true,
	"dynsrc": true, "lowsrc": true, "codebase": true, "classid": true, "archive": true,
	"manifest": true, "profile": true, "icon": true, "data": true, "autofocus": true,
	"contenteditable": true, "sizes": true, "integrity": true, "crossorigin": true,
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

// docSanitizer sanitizes one content document.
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
	s := &docSanitizer{path: zpath, dir: dirOf(zpath), renames: renames}
	s.walk(root, 0)
	if s.depth > DOMMaxDepth {
		return nil, nil, model.Rejectf("EPUB-014", model.RejectUnsafe, "The chapter %s nests elements %d levels deep (limit %d).", zpath, s.depth, DOMMaxDepth)
	}
	if s.nodes > DOMRejectNodes {
		return nil, nil, model.Rejectf("EPUB-015", model.RejectTooLarge, "The chapter %s has %d elements (limit %d).", zpath, s.nodes, DOMRejectNodes)
	}
	fixXMLDecl(root)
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
	d := &Doc{Path: zpath, Bytes: out, Nodes: s.nodes, Depth: s.depth, Images: s.images}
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

func (s *docSanitizer) walk(n *html.Node, depth int) {
	s.nodes++
	if depth > s.depth {
		s.depth = depth
	}
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		switch c.Type {
		case html.ElementNode:
			if s.element(c) {
				s.walk(c, depth+1)
			}
		case html.CommentNode:
			// Conditional comments and the like serve no purpose in a book.
			if !strings.HasPrefix(c.Data, "?xml") {
				n.RemoveChild(c)
			}
		default:
			s.walk(c, depth+1)
		}
		c = next
	}
}

// element sanitizes one element; it returns false if the element was removed
// (its children are then not visited by the caller).
func (s *docSanitizer) element(n *html.Node) bool {
	name := strings.ToLower(n.Data)
	parent := n.Parent
	if dropElements[name] && !(name == "set" && n.Namespace == "") {
		s.unsafe++
		parent.RemoveChild(n)
		return false
	}
	// Unwrap a previous KEPUB conversion so kepubify starts from clean markup.
	if (name == "span" && hasClass(n, "koboSpan")) || (name == "div" && (attr(n, "id") == "book-columns" || attr(n, "id") == "book-inner")) || unwrapElements[name] {
		s.unwrap(n)
		return false
	}
	switch name {
	case "style":
		if hasClass(n, "kobostylehacks") || attr(n, "id") == "kobostylehacks" {
			parent.RemoveChild(n)
			return false
		}
		if n.FirstChild != nil && n.FirstChild.Type == html.TextNode {
			var text strings.Builder
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				if c.Type == html.TextNode {
					text.WriteString(c.Data)
				}
			}
			clean, st := SanitizeCSS([]byte(text.String()), s.rewriteLocal)
			s.remote += st.Remote + st.Imports
			s.unsafe += st.Unsafe
			for n.FirstChild != nil {
				n.RemoveChild(n.FirstChild)
			}
			n.AppendChild(&html.Node{Type: html.TextNode, Data: string(clean)})
		}
		s.attrs(n, name)
		return false
	case "meta":
		if strings.EqualFold(attr(n, "http-equiv"), "refresh") || strings.HasPrefix(attr(n, "name"), "Adept.") {
			s.unsafe++
			parent.RemoveChild(n)
			return false
		}
	case "link":
		rel := strings.ToLower(attr(n, "rel"))
		href := attr(n, "href")
		if !strings.Contains(rel, "stylesheet") || IsRemote(href) || strings.Contains(rel, "import") {
			if IsRemote(href) {
				s.remote++
			}
			parent.RemoveChild(n)
			return false
		}
	case "img", "image":
		src := attr(n, "src")
		if name == "image" {
			src = firstNonEmpty(attrNS(n, "xlink", "href"), attr(n, "href"))
		}
		if src != "" && !isLocalRef(src) && !isDataImage(src) {
			s.remote++
			parent.RemoveChild(n)
			return false
		}
	}
	s.attrs(n, name)
	if name == "img" || name == "image" {
		src := attr(n, "src")
		if name == "image" {
			src = firstNonEmpty(attrNS(n, "xlink", "href"), attr(n, "href"))
		}
		if isLocalRef(src) && src != "" && !strings.HasPrefix(src, "#") {
			s.images = append(s.images, Resolve(s.dir, src))
		}
	}
	return true
}

func (s *docSanitizer) unwrap(n *html.Node) {
	parent := n.Parent
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		n.RemoveChild(c)
		parent.InsertBefore(c, n)
		if c.Type == html.ElementNode {
			if s.element(c) {
				s.walk(c, 1)
			}
		}
		c = next
	}
	parent.RemoveChild(n)
}

// attrs filters the attributes of an element.
func (s *docSanitizer) attrs(n *html.Node, name string) {
	out := n.Attr[:0]
	for _, a := range n.Attr {
		key := strings.ToLower(a.Key)
		if key == "xml:base" || (a.Namespace == "xml" && key == "base") {
			continue // could point relative references at the internet
		}
		if i := strings.LastIndexByte(key, ':'); i >= 0 && a.Namespace == "" && !strings.HasPrefix(key, "xmlns") {
			// epub:type, xml:lang and friends are inert.
			local := key[i+1:]
			if strings.HasPrefix(local, "on") {
				s.unsafe++
				continue
			}
			if local == "href" && !s.linkOK(n, name, &a) {
				continue
			}
			out = append(out, a)
			continue
		}
		switch {
		case strings.HasPrefix(key, "on"):
			s.unsafe++
			continue
		case dropAttrs[key]:
			continue
		case key == "style":
			clean, st := SanitizeCSS([]byte(a.Val), s.rewriteLocal)
			s.remote += st.Remote + st.Imports
			s.unsafe += st.Unsafe
			a.Val = strings.TrimSpace(string(clean))
			if a.Val == "" {
				continue
			}
		case key == "href" || key == "src" || key == "poster":
			if !s.linkOK(n, name, &a) {
				continue
			}
		case key == "cite" || key == "longdesc" || key == "usemap":
			if !isLocalRef(a.Val) {
				continue
			}
		}
		out = append(out, a)
	}
	n.Attr = out
}

// linkOK decides whether a URL attribute may stay, rewriting renamed targets.
func (s *docSanitizer) linkOK(n *html.Node, name string, a *html.Attribute) bool {
	v := strings.TrimSpace(a.Val)
	lv := strings.ToLower(v)
	navigational := (name == "a" || name == "area" || n.Namespace == "math") && (a.Key == "href" || strings.HasSuffix(a.Key, ":href") || a.Namespace == "xlink")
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
	if !navigational {
		s.remote++
	} else {
		s.unsafe++
	}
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

// fixXMLDecl rewrites a preserved XML declaration to declare UTF-8.
func fixXMLDecl(doc *html.Node) {
	for c := doc.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.CommentNode && strings.HasPrefix(c.Data, "?xml") {
			c.Data = `?xml version="1.0" encoding="utf-8"?`
			return
		}
	}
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
