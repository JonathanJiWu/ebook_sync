package epub

import (
	"bytes"
	"encoding/xml"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// XKind is the kind of an XML node.
type XKind int

// XML node kinds.
const (
	XDocument XKind = iota
	XElement
	XText
	XComment
)

// XNode is a minimal XML DOM node that keeps the original namespace prefixes,
// so documents round-trip without namespace rewriting. DTDs are dropped and
// never expanded, and so are processing instructions.
type XNode struct {
	Kind     XKind
	Prefix   string     // raw prefix of an element name
	Local    string     // local name of an element
	Attr     []xml.Attr // raw attributes: Name.Space is the prefix ("xmlns" for declarations)
	Children []*XNode
	Parent   *XNode
	Data     string // text or comment
}

// Well-known namespaces.
const (
	NSOPF    = "http://www.idpf.org/2007/opf"
	NSDC     = "http://purl.org/dc/elements/1.1/"
	NSXHTML  = "http://www.w3.org/1999/xhtml"
	NSEPUB   = "http://www.idpf.org/2007/ops"
	NSNCX    = "http://www.daisy.org/z3986/2005/ncx/"
	NSSVG    = "http://www.w3.org/2000/svg"
	NSMathML = "http://www.w3.org/1998/Math/MathML"
	NSXLink  = "http://www.w3.org/1999/xlink"
	NSXML    = "http://www.w3.org/XML/1998/namespace"
)

// wellKnown are prefixes that files use, and sometimes forget to declare.
var wellKnown = map[string]string{
	"opf": NSOPF, "dc": NSDC, "dcterms": "http://purl.org/dc/terms/", "xsi": "http://www.w3.org/2001/XMLSchema-instance",
	"epub": NSEPUB, "xlink": NSXLink, "svg": NSSVG, "ncx": NSNCX,
}

// Limits of an XML document: a package document, a table of contents, a list
// of encrypted files or an SVG image. Real ones stay far below them.
const (
	MaxXMLBytes     = 16 << 20
	maxXMLNodes     = 1_000_000
	maxDrawingNodes = DOMRejectNodes // in an SVG image, which a reader has to draw
	maxXMLDepth     = 256
)

// xmlDeclaration matches the first line of an XML document, which sometimes has
// a comment before it. What it says about the encoding is no longer true after
// ToUTF8, and readers stop at a version other than 1.0.
var xmlDeclaration = regexp.MustCompile(`<\?xml\s[^<>]*\?>`)

// ParseXML parses an XML document leniently: HTML entities are allowed, other
// encodings are converted to UTF-8, and what XML does not allow is left out:
// some characters, a second attribute of the same name, prefixes that nobody
// declared, and anything around the outermost element. So what comes out can
// be read by the strictest reader. External entities and DTD-defined entities
// are never expanded.
func ParseXML(data []byte) (*XNode, error) {
	return parseXML(data, maxXMLNodes)
}

func parseXML(data []byte, maxNodes int) (*XNode, error) {
	if len(data) > MaxXMLBytes {
		return nil, errXMLTooLarge
	}
	data, _, _, err := ToUTF8(data)
	if err != nil {
		return nil, err
	}
	text := dropCharRefs(tidyComments(xmlText(string(data))))
	d := xml.NewDecoder(strings.NewReader(xmlDeclaration.ReplaceAllString(text, "")))
	d.Strict = false
	d.Entity = xml.HTMLEntity
	doc := &XNode{Kind: XDocument}
	cur := doc
	depth, nodes := 0, 0
	add := func(n *XNode) error {
		if nodes++; nodes > maxNodes {
			return errXMLTooLarge
		}
		n.Parent = cur
		cur.Children = append(cur.Children, n)
		return nil
	}
	// Text can come in pieces (CDATA sections): they are joined once all are there.
	var words *XNode
	var pieces []byte
	endText := func() {
		if words != nil {
			words.Data = string(pieces)
			words, pieces = nil, pieces[:0]
		}
	}
	for closed := false; !closed; {
		tok, err := d.RawToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if t, ok := tok.(xml.CharData); ok {
			if cur == doc {
				continue
			}
			if words == nil {
				words = &XNode{Kind: XText}
				if err := add(words); err != nil {
					return nil, err
				}
			}
			pieces = append(pieces, t...)
			continue
		}
		endText()
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if depth > maxXMLDepth {
				return nil, errTooDeep
			}
			attrs := make([]xml.Attr, 0, len(t.Attr))
			for _, a := range t.Attr {
				if !slices.ContainsFunc(attrs, func(b xml.Attr) bool { return a.Name == b.Name }) {
					attrs = append(attrs, a)
				}
			}
			n := &XNode{Kind: XElement, Prefix: t.Name.Space, Local: t.Name.Local, Attr: attrs}
			if err := add(n); err != nil {
				return nil, err
			}
			cur = n
		case xml.EndElement:
			for p := cur; p != nil && p.Kind == XElement; p = p.Parent {
				if p.Local == t.Name.Local && p.Prefix == t.Name.Space {
					cur = p.Parent
					depth--
					closed = cur == doc
					break
				}
			}
		case xml.Comment:
			err = add(&XNode{Kind: XComment, Data: string(t)})
		case xml.ProcInst, xml.Directive:
			// Such as a DOCTYPE: nothing is ever loaded from a DTD, nor from a
			// stylesheet named in an instruction.
		}
		if err != nil {
			return nil, err
		}
	}
	endText()
	doc.tidyPrefixes()
	return doc, nil
}

// tidyPrefixes declares the well-known prefixes that a document forgot to
// declare. Elements and attributes with others are left out.
func (n *XNode) tidyPrefixes() {
	declared := map[string]int{"xml": 1} // around the current element
	missing := map[string]bool{}
	known := func(prefix string) bool {
		if prefix == "" || declared[prefix] > 0 {
			return true
		}
		missing[prefix] = wellKnown[prefix] != ""
		return missing[prefix]
	}
	var walk func(n *XNode)
	walk = func(n *XNode) {
		n.RemoveAll(func(c *XNode) bool {
			if c.Kind != XElement {
				return false
			}
			c.Attr = slices.DeleteFunc(c.Attr, func(a xml.Attr) bool {
				switch {
				case a.Name.Space == "xmlns":
					return !namespaceOK(a.Name.Local, a.Value)
				case a.Name.Space == "" && a.Name.Local == "xmlns":
					return a.Value != "" && !namespaceOK("", a.Value)
				}
				return false
			})
			var here []string
			for _, a := range c.Attr {
				if a.Name.Space == "xmlns" {
					here = append(here, a.Name.Local)
					declared[a.Name.Local]++
				}
			}
			gone := strings.Contains(c.Local, ":") || !known(c.Prefix)
			if !gone {
				var seen []xml.Name // with the namespace in place of the prefix
				c.Attr = slices.DeleteFunc(c.Attr, func(a xml.Attr) bool {
					if a.Name.Space == "" || a.Name.Space == "xmlns" {
						return strings.Contains(a.Name.Local, ":")
					}
					if strings.Contains(a.Name.Local, ":") || !known(a.Name.Space) {
						return true
					}
					name := xml.Name{Space: firstNonEmpty(c.LookupNS(a.Name.Space), wellKnown[a.Name.Space]), Local: a.Name.Local}
					if slices.Contains(seen, name) {
						return true
					}
					seen = append(seen, name)
					return false
				})
				walk(c)
			}
			for _, p := range here {
				declared[p]--
			}
			return gone
		})
	}
	walk(n)
	for _, root := range n.Elements() {
		for _, p := range slices.Sorted(maps.Keys(missing)) {
			if missing[p] {
				root.declare(p, wellKnown[p])
			}
		}
	}
}

// declare declares a prefix on an element, unless the element does.
func (n *XNode) declare(prefix, ns string) {
	name := xml.Name{Space: "xmlns", Local: prefix}
	if !slices.ContainsFunc(n.Attr, func(a xml.Attr) bool { return a.Name == name }) {
		n.Attr = append(n.Attr, xml.Attr{Name: name, Value: ns})
	}
}

var charRefRE = regexp.MustCompile(`&#(?:[0-9]+|[xX][0-9a-fA-F]+);`)

// dropCharRefs does to references such as "&#0;" what xmlText does to the
// characters. Reading would stop there.
func dropCharRefs(s string) string {
	return charRefRE.ReplaceAllStringFunc(s, func(ref string) string {
		digits, base := ref[2:len(ref)-1], 10
		if digits[0] == 'x' || digits[0] == 'X' {
			digits, base = digits[1:], 16
		}
		n, err := strconv.ParseUint(digits, base, 32)
		if err != nil || n > unicode.MaxRune || n >= 0xD800 && n < 0xE000 {
			return ""
		}
		if c := string(rune(n)); xmlText(c) != c {
			return xmlText(c)
		}
		return ref
	})
}

// xmlText leaves out the characters that XML does not allow. Form feeds and
// vertical tabs separate words, so they become spaces.
func xmlText(s string) string {
	odd := false
	for i := 0; i < len(s) && !odd; i++ {
		c := s[i]
		odd = c < 0x20 && c != '\t' && c != '\n' && c != '\r' || c == 0xEF && i+2 < len(s) && s[i+1] == 0xBF && s[i+2] >= 0xBE
	}
	if !odd {
		return s
	}
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\f' || r == '\v':
			return ' '
		case r < 0x20 && r != '\t' && r != '\n' && r != '\r', r == 0xFFFE, r == 0xFFFF:
			return -1
		}
		return r
	}, s)
}

// xmlComment makes a string fit for a comment: XML allows no "--" in it, nor
// a "-" at its end.
func xmlComment(s string) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "--", "- -"), "--", "- -")
	if strings.HasSuffix(s, "-") {
		s += " "
	}
	return s
}

// tidyComments repairs comments that XML does not allow, such as
// "<!-- one -- two --->". Reading would stop there.
func tidyComments(s string) string {
	var b strings.Builder
	done := 0
	for from := 0; ; {
		i := strings.Index(s[from:], "<!--")
		if i < 0 {
			break
		}
		start := from + i + len("<!--")
		n := strings.Index(s[start:], "-->")
		if n < 0 {
			break
		}
		if old := s[start : start+n]; xmlComment(old) != old {
			b.WriteString(s[done:start] + xmlComment(old))
			done = start + n
		}
		from = start + n
	}
	if done == 0 {
		return s
	}
	return b.String() + s[done:]
}

type xmlError string

func (e xmlError) Error() string { return string(e) }

const (
	errTooDeep     = xmlError("XML nesting deeper than 256 levels")
	errXMLTooLarge = xmlError("larger than ebook_sync reads")
)

// Bytes renders a document with a UTF-8 XML declaration.
func (n *XNode) Bytes() []byte {
	var b bytes.Buffer
	if n.Kind == XDocument {
		b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	}
	n.render(&b)
	if n.Kind == XDocument {
		b.WriteByte('\n')
	}
	return b.Bytes()
}

func (n *XNode) render(b *bytes.Buffer) {
	switch n.Kind {
	case XDocument:
		for i, c := range n.Children {
			if i > 0 {
				b.WriteByte('\n')
			}
			c.render(b)
		}
	case XElement:
		b.WriteByte('<')
		b.WriteString(n.qname())
		for _, a := range n.Attr {
			b.WriteByte(' ')
			if a.Name.Space != "" {
				b.WriteString(a.Name.Space)
				b.WriteByte(':')
			}
			b.WriteString(a.Name.Local)
			b.WriteString(`="`)
			escapeXML(b, a.Value, true)
			b.WriteByte('"')
		}
		if len(n.Children) == 0 {
			b.WriteString("/>")
			return
		}
		b.WriteByte('>')
		for _, c := range n.Children {
			c.render(b)
		}
		b.WriteString("</")
		b.WriteString(n.qname())
		b.WriteByte('>')
	case XText:
		escapeXML(b, n.Data, false)
	case XComment:
		b.WriteString("<!--" + xmlComment(n.Data) + "-->")
	}
}

func (n *XNode) qname() string {
	if n.Prefix != "" {
		return n.Prefix + ":" + n.Local
	}
	return n.Local
}

func escapeXML(b *bytes.Buffer, s string, attr bool) {
	for _, r := range s {
		switch r {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '"':
			if attr {
				b.WriteString("&quot;")
			} else {
				b.WriteRune(r)
			}
		case '\n', '\r', '\t':
			if attr {
				b.WriteString("&#" + map[rune]string{'\n': "10", '\r': "13", '\t': "9"}[r] + ";")
			} else {
				b.WriteRune(r)
			}
		default:
			if r < 0x20 || r == 0xFFFE || r == 0xFFFF {
				continue // not allowed in XML 1.0
			}
			b.WriteRune(r)
		}
	}
}

// LookupNS resolves a prefix in scope ("" for the default namespace).
func (n *XNode) LookupNS(prefix string) string {
	if prefix == "xml" {
		return NSXML
	}
	for p := n; p != nil; p = p.Parent {
		if p.Kind != XElement {
			continue
		}
		for _, a := range p.Attr {
			if prefix == "" && a.Name.Space == "" && a.Name.Local == "xmlns" {
				return a.Value
			}
			if prefix != "" && a.Name.Space == "xmlns" && a.Name.Local == prefix {
				return a.Value
			}
		}
	}
	return ""
}

// NS returns the namespace URI of an element.
func (n *XNode) NS() string { return n.LookupNS(n.Prefix) }

// Is reports whether n is an element with the given namespace and local name.
// An empty ns matches any namespace.
func (n *XNode) Is(ns, local string) bool {
	return n != nil && n.Kind == XElement && strings.EqualFold(n.Local, local) && (ns == "" || n.NS() == ns)
}

// PrefixFor returns a prefix bound to ns in scope, or ok=false.
func (n *XNode) PrefixFor(ns string) (string, bool) {
	for p := n; p != nil; p = p.Parent {
		if p.Kind != XElement {
			continue
		}
		for _, a := range p.Attr {
			if a.Value != ns {
				continue
			}
			if a.Name.Space == "xmlns" {
				return a.Name.Local, true
			}
			if a.Name.Space == "" && a.Name.Local == "xmlns" {
				return "", true
			}
		}
	}
	return "", false
}

// Get returns the value of an unprefixed attribute.
func (n *XNode) Get(local string) string {
	for _, a := range n.Attr {
		if a.Name.Space == "" && strings.EqualFold(a.Name.Local, local) {
			return a.Value
		}
	}
	return ""
}

// GetNS returns the value of a namespaced attribute (by namespace URI).
func (n *XNode) GetNS(ns, local string) string {
	for _, a := range n.Attr {
		if a.Name.Space != "" && a.Name.Space != "xmlns" && strings.EqualFold(a.Name.Local, local) && n.LookupNS(a.Name.Space) == ns {
			return a.Value
		}
	}
	return ""
}

// Set sets (or adds) an unprefixed attribute.
func (n *XNode) Set(local, value string) {
	for i, a := range n.Attr {
		if a.Name.Space == "" && a.Name.Local == local {
			n.Attr[i].Value = value
			return
		}
	}
	n.Attr = append(n.Attr, xml.Attr{Name: xml.Name{Local: local}, Value: value})
}

// Unset removes an unprefixed attribute.
func (n *XNode) Unset(local string) {
	n.Attr = slices.DeleteFunc(n.Attr, func(a xml.Attr) bool { return a.Name == xml.Name{Local: local} })
}

// Text returns the concatenated text content.
func (n *XNode) Text() string {
	var b strings.Builder
	var walk func(*XNode)
	walk = func(x *XNode) {
		if x.Kind == XText {
			b.WriteString(x.Data)
		}
		for _, c := range x.Children {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

// SetText replaces the children with a single text node.
func (n *XNode) SetText(s string) {
	n.Children = []*XNode{{Kind: XText, Data: s, Parent: n}}
}

// Elements returns the element children.
func (n *XNode) Elements() []*XNode {
	var out []*XNode
	for _, c := range n.Children {
		if c.Kind == XElement {
			out = append(out, c)
		}
	}
	return out
}

// Find returns the first descendant element matching ns/local.
func (n *XNode) Find(ns, local string) *XNode {
	for _, c := range n.Children {
		if c.Is(ns, local) {
			return c
		}
		if f := c.Find(ns, local); f != nil {
			return f
		}
	}
	return nil
}

// FindAll returns all descendant elements matching ns/local, in document order.
func (n *XNode) FindAll(ns, local string) []*XNode {
	var out []*XNode
	var walk func(*XNode)
	walk = func(x *XNode) {
		for _, c := range x.Children {
			if c.Is(ns, local) {
				out = append(out, c)
			}
			walk(c)
		}
	}
	walk(n)
	return out
}

// Remove detaches a child.
func (n *XNode) Remove(child *XNode) {
	for i, c := range n.Children {
		if c == child {
			n.Children = append(n.Children[:i], n.Children[i+1:]...)
			child.Parent = nil
			return
		}
	}
}

// RemoveAll detaches the children for which gone is true.
func (n *XNode) RemoveAll(gone func(*XNode) bool) {
	n.Children = slices.DeleteFunc(n.Children, func(c *XNode) bool {
		if !gone(c) {
			return false
		}
		c.Parent = nil
		return true
	})
}

// Append adds a child element (with a newline before it for readability).
func (n *XNode) Append(child *XNode) {
	child.Parent = n
	n.Children = append(n.Children, &XNode{Kind: XText, Data: "\n    ", Parent: n}, child)
}

// Elem builds a new element; attrs are name/value pairs ("prefix:name" allowed).
func Elem(qname string, attrs ...string) *XNode {
	prefix, local := splitQName(qname)
	n := &XNode{Kind: XElement, Prefix: prefix, Local: local}
	for i := 0; i+1 < len(attrs); i += 2 {
		ap, al := splitQName(attrs[i])
		n.Attr = append(n.Attr, xml.Attr{Name: xml.Name{Space: ap, Local: al}, Value: attrs[i+1]})
	}
	return n
}

func splitQName(q string) (string, string) {
	if i := strings.IndexByte(q, ':'); i >= 0 {
		return q[:i], q[i+1:]
	}
	return "", q
}
