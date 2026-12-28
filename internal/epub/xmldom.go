package epub

import (
	"bytes"
	"encoding/xml"
	"io"
	"slices"
	"strings"
)

// XKind is the kind of an XML node.
type XKind int

// XML node kinds.
const (
	XDocument XKind = iota
	XElement
	XText
	XComment
	XProcInst
)

// XNode is a minimal XML DOM node that keeps the original namespace prefixes,
// so documents round-trip without namespace rewriting. DTDs are dropped and
// never expanded.
type XNode struct {
	Kind     XKind
	Prefix   string     // raw prefix of an element name
	Local    string     // local name of an element
	Attr     []xml.Attr // raw attributes: Name.Space is the prefix ("xmlns" for declarations)
	Children []*XNode
	Parent   *XNode
	Data     string // text, comment or processing instruction content
	Target   string // processing instruction target
}

// Well-known namespaces.
const (
	NSOPF       = "http://www.idpf.org/2007/opf"
	NSDC        = "http://purl.org/dc/elements/1.1/"
	NSContainer = "urn:oasis:names:tc:opendocument:xmlns:container"
	NSNCX       = "http://www.daisy.org/z3986/2005/ncx/"
	NSXHTML     = "http://www.w3.org/1999/xhtml"
	NSEPUB      = "http://www.idpf.org/2007/ops"
	NSSVG       = "http://www.w3.org/2000/svg"
	NSMathML    = "http://www.w3.org/1998/Math/MathML"
	NSXLink     = "http://www.w3.org/1999/xlink"
	NSXML       = "http://www.w3.org/XML/1998/namespace"
)

// Limits of an XML document: a package document, a table of contents, a list
// of encrypted files or an SVG image. Real ones stay far below them.
const (
	MaxXMLBytes = 16 << 20
	maxXMLNodes = 1_000_000
	maxXMLDepth = 256
)

// ParseXML parses an XML document leniently: HTML entities are allowed, other
// encodings are converted to UTF-8, and characters that XML does not allow
// are left out. External entities and DTD-defined entities are never
// expanded.
func ParseXML(data []byte) (*XNode, error) {
	if len(data) > MaxXMLBytes {
		return nil, errXMLTooLarge
	}
	data, _, err := ToUTF8(data)
	if err != nil {
		return nil, err
	}
	d := xml.NewDecoder(strings.NewReader(tidyComments(xmlText(string(data)))))
	d.Strict = false
	d.Entity = xml.HTMLEntity
	// It is UTF-8 by now, whatever the declaration says.
	d.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }
	doc := &XNode{Kind: XDocument}
	cur := doc
	depth, nodes := 0, 0
	add := func(n *XNode) error {
		if nodes++; nodes > maxXMLNodes {
			return errXMLTooLarge
		}
		n.Parent = cur
		cur.Children = append(cur.Children, n)
		return nil
	}
	// Text can come in pieces (CDATA sections): they are joined once all are there.
	var text *XNode
	var pieces []byte
	endText := func() {
		if text != nil {
			text.Data = string(pieces)
			text, pieces = nil, pieces[:0]
		}
	}
	for {
		tok, err := d.RawToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if t, ok := tok.(xml.CharData); ok {
			if cur == doc && strings.TrimSpace(string(t)) == "" {
				continue
			}
			if text == nil {
				text = &XNode{Kind: XText}
				if err := add(text); err != nil {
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
			attrs := make([]xml.Attr, len(t.Attr))
			copy(attrs, t.Attr)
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
					break
				}
			}
		case xml.Comment:
			err = add(&XNode{Kind: XComment, Data: string(t)})
		case xml.ProcInst:
			if t.Target == "xml" {
				continue // we always write our own UTF-8 declaration
			}
			err = add(&XNode{Kind: XProcInst, Target: t.Target, Data: string(t.Inst)})
		case xml.Directive:
			// DOCTYPE and friends are dropped: nothing is ever loaded from a DTD.
		}
		if err != nil {
			return nil, err
		}
	}
	endText()
	return doc, nil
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
			if i > 0 && c.Kind != XText {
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
	case XProcInst:
		b.WriteString("<?")
		b.WriteString(n.Target)
		if n.Data != "" {
			b.WriteByte(' ')
			b.WriteString(strings.ReplaceAll(n.Data, "?>", "? >"))
		}
		b.WriteString("?>")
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
	// Lenient fallbacks for common undeclared prefixes.
	switch prefix {
	case "opf":
		return NSOPF
	case "dc":
		return NSDC
	case "epub":
		return NSEPUB
	case "xlink":
		return NSXLink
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
	out := n.Attr[:0]
	for _, a := range n.Attr {
		if !(a.Name.Space == "" && a.Name.Local == local) {
			out = append(out, a)
		}
	}
	n.Attr = out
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
