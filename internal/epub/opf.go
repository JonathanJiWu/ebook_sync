package epub

import (
	"net/url"
	"path"
	"sort"
	"strings"

	"github.com/JonathanJiWu/ebook_sync/internal/model"
)

// Package is a parsed OPF package document.
type Package struct {
	Path     string // zip path of the OPF
	Dir      string // directory of the OPF ("" at the root)
	Doc      *XNode
	Root     *XNode
	Metadata *XNode
	Manifest *XNode
	Spine    *XNode
	Version  string
}

// Item is a manifest item.
type Item struct {
	Node       *XNode
	ID         string
	Href       string
	MediaType  string
	Properties string
	Path       string // resolved zip path
}

// HasProperty reports whether the item has a manifest property.
func (it *Item) HasProperty(p string) bool {
	for _, f := range strings.Fields(it.Properties) {
		if f == p {
			return true
		}
	}
	return false
}

// FindPackage locates and parses the package document, repairing a missing or
// broken container.xml when exactly one OPF exists.
func FindPackage(files *Files) (*Package, []model.Finding, error) {
	var findings []model.Finding
	opfPath := ""
	if c := files.Get("META-INF/container.xml"); c != nil {
		if doc, err := ParseXML(c); err == nil {
			for _, rf := range doc.FindAll("", "rootfile") {
				fp := rf.Get("full-path")
				mt := rf.Get("media-type")
				if fp == "" || (mt != "" && mt != "application/oebps-package+xml") {
					continue
				}
				if p, ok := files.Lookup(fp); ok {
					opfPath = p
					break
				}
			}
		}
	}
	if opfPath == "" {
		var cands []string
		for _, n := range files.Order {
			if strings.EqualFold(path.Ext(n), ".opf") {
				cands = append(cands, n)
			}
		}
		sort.Strings(cands)
		if len(cands) == 0 {
			return nil, nil, model.Rejectf("EPUB-001", model.RejectDamaged, "This file is not a usable EPUB: it has no package document (.opf).")
		}
		opfPath = cands[0]
		findings = append(findings, model.NewFinding("EPUB-002", model.SevWarn, "META-INF/container.xml", "Rebuilt a missing or broken container.xml pointing at %s.", opfPath))
	}
	files.Put("META-INF/container.xml", containerXML(opfPath))
	doc, err := ParseXML(files.Get(opfPath))
	if err != nil {
		return nil, nil, model.Rejectf("EPUB-003", model.RejectDamaged, "This book's package document cannot be read (%v).", err)
	}
	p := &Package{Path: opfPath, Dir: path.Dir(opfPath), Doc: doc}
	if p.Dir == "." {
		p.Dir = ""
	}
	for _, c := range doc.Elements() {
		if c.Is("", "package") {
			p.Root = c
		}
	}
	if p.Root == nil {
		return nil, nil, model.Rejectf("EPUB-003", model.RejectDamaged, "This book's package document has no <package> element.")
	}
	p.Version = strings.TrimSpace(p.Root.Get("version"))
	if p.Version == "" {
		p.Version = "2.0"
	}
	for _, c := range p.Root.Elements() {
		switch {
		case c.Is("", "metadata"):
			p.Metadata = c
		case c.Is("", "manifest"):
			p.Manifest = c
		case c.Is("", "spine"):
			p.Spine = c
		}
	}
	if p.Metadata == nil {
		p.Metadata = Elem("metadata", "xmlns:dc", NSDC, "xmlns:opf", NSOPF)
		p.insertFirst(p.Metadata)
	}
	if p.Manifest == nil || p.Spine == nil {
		return nil, nil, model.Rejectf("EPUB-004", model.RejectDamaged, "This book's package document has no manifest or spine.")
	}
	return p, findings, nil
}

func (p *Package) insertFirst(n *XNode) {
	n.Parent = p.Root
	p.Root.Children = append([]*XNode{n}, p.Root.Children...)
}

func containerXML(opfPath string) []byte {
	return []byte(`<?xml version="1.0" encoding="UTF-8"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles>
    <rootfile full-path="` + xmlAttrEscape(opfPath) + `" media-type="application/oebps-package+xml"/>
  </rootfiles>
</container>
`)
}

func xmlAttrEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return r.Replace(s)
}

// Resolve turns an href relative to base (a zip path of a document) into a zip path.
func Resolve(baseDir, href string) string {
	if i := strings.IndexAny(href, "#?"); i >= 0 {
		href = href[:i]
	}
	if u, err := url.PathUnescape(href); err == nil {
		href = u
	}
	if href == "" {
		return ""
	}
	return strings.TrimPrefix(path.Clean(path.Join(baseDir, href)), "/")
}

// Relative returns an href from document fromDir to the zip path target.
func Relative(fromDir, target string) string {
	from := strings.Split(fromDir, "/")
	if fromDir == "" {
		from = nil
	}
	to := strings.Split(target, "/")
	i := 0
	for i < len(from) && i < len(to)-1 && from[i] == to[i] {
		i++
	}
	var parts []string
	for j := i; j < len(from); j++ {
		parts = append(parts, "..")
	}
	parts = append(parts, to[i:]...)
	segs := make([]string, len(parts))
	for k, s := range parts {
		segs[k] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

// IsRemote reports whether an href points outside the book.
func IsRemote(href string) bool {
	h := strings.ToLower(strings.TrimSpace(href))
	if strings.HasPrefix(h, "//") {
		return true
	}
	if i := strings.IndexByte(h, ':'); i > 0 {
		scheme := h[:i]
		if !strings.ContainsAny(scheme, "/?#") {
			return true
		}
	}
	return false
}

// Items returns the manifest items in document order.
func (p *Package) Items() []*Item {
	var out []*Item
	for _, n := range p.Manifest.Elements() {
		if !n.Is("", "item") {
			continue
		}
		it := &Item{Node: n, ID: n.Get("id"), Href: n.Get("href"), MediaType: strings.ToLower(strings.TrimSpace(n.Get("media-type"))), Properties: n.Get("properties")}
		if !IsRemote(it.Href) {
			it.Path = Resolve(p.Dir, it.Href)
		}
		out = append(out, it)
	}
	return out
}

// ItemByID finds a manifest item by id.
func (p *Package) ItemByID(id string) *Item {
	for _, it := range p.Items() {
		if it.ID == id {
			return it
		}
	}
	return nil
}

// ItemByPath finds a manifest item by resolved zip path.
func (p *Package) ItemByPath(zpath string) *Item {
	for _, it := range p.Items() {
		if it.Path == zpath {
			return it
		}
	}
	return nil
}

// SpineItems returns the manifest items referenced by the spine, in reading order.
func (p *Package) SpineItems() []*Item {
	byID := map[string]*Item{}
	for _, it := range p.Items() {
		byID[it.ID] = it
	}
	var out []*Item
	for _, ref := range p.Spine.Elements() {
		if !ref.Is("", "itemref") {
			continue
		}
		if it, ok := byID[ref.Get("idref")]; ok {
			out = append(out, it)
		}
	}
	return out
}

// AddItem adds a manifest item and returns it.
func (p *Package) AddItem(id, zpath, mediaType, properties string) *Item {
	attrs := []string{"id", id, "href", Relative(p.Dir, zpath), "media-type", mediaType}
	if properties != "" {
		attrs = append(attrs, "properties", properties)
	}
	n := Elem(p.childPrefix()+"item", attrs...)
	p.Manifest.Append(n)
	return &Item{Node: n, ID: id, Href: n.Get("href"), MediaType: mediaType, Properties: properties, Path: zpath}
}

// UniqueID returns a free manifest id based on base.
func (p *Package) UniqueID(base string) string {
	used := map[string]bool{}
	var walk func(*XNode)
	walk = func(n *XNode) {
		if n.Kind == XElement {
			if id := n.Get("id"); id != "" {
				used[id] = true
			}
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(p.Root)
	if !used[base] {
		return base
	}
	for i := 2; ; i++ {
		id := base + "-" + itoa(i)
		if !used[id] {
			return id
		}
	}
}

// childPrefix is the prefix used by OPF elements ("" or "opf:").
func (p *Package) childPrefix() string {
	if p.Manifest != nil && p.Manifest.Prefix != "" {
		return p.Manifest.Prefix + ":"
	}
	return ""
}

// dcPrefix returns the prefix bound to the Dublin Core namespace, declaring it if needed.
func (p *Package) dcPrefix() string {
	if pre, ok := p.Metadata.PrefixFor(NSDC); ok && pre != "" {
		return pre
	}
	p.Metadata.Set("xmlns:dc", NSDC)
	// Set stores it unprefixed; fix the name to xmlns:dc.
	for i, a := range p.Metadata.Attr {
		if a.Name.Space == "" && a.Name.Local == "xmlns:dc" {
			p.Metadata.Attr[i].Name.Space, p.Metadata.Attr[i].Name.Local = "xmlns", "dc"
		}
	}
	return "dc"
}

// DC returns the Dublin Core elements with the given local name.
func (p *Package) DC(local string) []*XNode { return p.Metadata.FindAll(NSDC, local) }

// Metas returns <meta> elements in the metadata.
func (p *Package) Metas() []*XNode { return p.Metadata.FindAll("", "meta") }

// MetaName returns the content of an EPUB 2 <meta name=... content=...>.
func (p *Package) MetaName(name string) string {
	for _, m := range p.Metas() {
		if strings.EqualFold(m.Get("name"), name) {
			return strings.TrimSpace(m.Get("content"))
		}
	}
	return ""
}

// MetaProperty returns the text of an EPUB 3 <meta property=...> (not refining anything).
func (p *Package) MetaProperty(prop string) string {
	for _, m := range p.Metas() {
		if m.Get("property") == prop && m.Get("refines") == "" {
			return strings.TrimSpace(m.Text())
		}
	}
	return ""
}

// Refines returns the EPUB 3 refinements of the element with the given id.
func (p *Package) Refines(id string) map[string]string {
	out := map[string]string{}
	if id == "" {
		return out
	}
	for _, m := range p.Metas() {
		if m.Get("refines") == "#"+id {
			if _, ok := out[m.Get("property")]; !ok {
				out[m.Get("property")] = strings.TrimSpace(m.Text())
			}
		}
	}
	return out
}

// FixedLayout reports whether the book is pre-paginated.
func (p *Package) FixedLayout() bool {
	if p.MetaProperty("rendition:layout") == "pre-paginated" {
		return true
	}
	if strings.EqualFold(p.MetaName("fixed-layout"), "true") {
		return true
	}
	return false
}

// UniqueIdentifier returns the element referenced by package@unique-identifier.
func (p *Package) UniqueIdentifier() *XNode {
	ref := p.Root.Get("unique-identifier")
	for _, id := range p.DC("identifier") {
		if ref != "" && id.Get("id") == ref {
			return id
		}
	}
	return nil
}

// RawCreator is a contributor as found in the OPF.
type RawCreator struct {
	Name, FileAs, Role string
}

// RawMeta is metadata as found in the OPF, before normalization.
type RawMeta struct {
	Title       string
	Creators    []RawCreator
	Language    string
	Publisher   string
	Date        string
	Description string
	Subjects    []string
	Identifiers []model.EmbeddedID
	SeriesName  string
	SeriesIndex string
	UniqueID    string
}

// ExtractMetadata reads the OPF metadata (EPUB 2 and EPUB 3 conventions).
func (p *Package) ExtractMetadata() RawMeta {
	var m RawMeta
	// Title: prefer title-type main, else the first.
	titles := p.DC("title")
	for _, t := range titles {
		if p.Refines(t.Get("id"))["title-type"] == "main" {
			m.Title = cleanText(t.Text())
			break
		}
	}
	if m.Title == "" && len(titles) > 0 {
		m.Title = cleanText(titles[0].Text())
	}
	for _, c := range p.DC("creator") {
		ref := p.Refines(c.Get("id"))
		rc := RawCreator{Name: cleanText(c.Text())}
		rc.Role = firstNonEmpty(c.GetNS(NSOPF, "role"), ref["role"])
		rc.FileAs = firstNonEmpty(c.GetNS(NSOPF, "file-as"), ref["file-as"])
		if rc.Name != "" {
			m.Creators = append(m.Creators, rc)
		}
	}
	if l := p.DC("language"); len(l) > 0 {
		m.Language = cleanText(l[0].Text())
	}
	if l := p.DC("publisher"); len(l) > 0 {
		m.Publisher = cleanText(l[0].Text())
	}
	for _, d := range p.DC("date") {
		ev := strings.ToLower(d.GetNS(NSOPF, "event"))
		if ev == "" || ev == "publication" || ev == "original-publication" {
			m.Date = cleanText(d.Text())
			break
		}
	}
	if l := p.DC("description"); len(l) > 0 {
		m.Description = strings.TrimSpace(l[0].Text())
	}
	for _, s := range p.DC("subject") {
		if t := cleanText(s.Text()); t != "" {
			m.Subjects = append(m.Subjects, t)
		}
	}
	uid := p.UniqueIdentifier()
	for _, id := range p.DC("identifier") {
		v := cleanText(id.Text())
		if v == "" {
			continue
		}
		scheme := strings.ToLower(id.GetNS(NSOPF, "scheme"))
		lv := strings.ToLower(v)
		switch {
		case id == uid:
			m.UniqueID = v
			m.Identifiers = append(m.Identifiers, model.EmbeddedID{Scheme: "epub_unique_id", Value: v})
		case strings.HasPrefix(lv, "urn:ebook-sync:book:"):
			m.Identifiers = append(m.Identifiers, model.EmbeddedID{Scheme: "ebsync_book_id", Value: lv[len("urn:ebook-sync:book:"):]})
			continue
		}
		switch {
		case scheme == "isbn" || strings.HasPrefix(lv, "urn:isbn:") || strings.HasPrefix(lv, "isbn:"):
			m.Identifiers = append(m.Identifiers, model.EmbeddedID{Scheme: "isbn", Value: v})
		case scheme == "calibre" || strings.Contains(id.Get("id"), "calibre"):
			m.Identifiers = append(m.Identifiers, model.EmbeddedID{Scheme: "calibre_uuid", Value: strings.TrimPrefix(lv, "urn:uuid:")})
		case scheme == "mobi-asin" || scheme == "amazon" || scheme == "asin":
			m.Identifiers = append(m.Identifiers, model.EmbeddedID{Scheme: "mobi_asin", Value: v})
		}
	}
	m.SeriesName = p.MetaName("calibre:series")
	m.SeriesIndex = p.MetaName("calibre:series_index")
	if m.SeriesName == "" {
		for _, meta := range p.Metas() {
			if meta.Get("property") != "belongs-to-collection" {
				continue
			}
			ref := p.Refines(meta.Get("id"))
			if ct := ref["collection-type"]; ct == "" || ct == "series" {
				m.SeriesName = cleanText(meta.Text())
				m.SeriesIndex = ref["group-position"]
				break
			}
		}
	}
	return m
}

// SetIdentifier adds or replaces the hub's own identifier element.
func (p *Package) SetIdentifier(id, value string) {
	for _, n := range p.DC("identifier") {
		if n.Get("id") == id {
			n.SetText(value)
			return
		}
	}
	n := Elem(p.dcPrefix()+":identifier", "id", id)
	n.SetText(value)
	p.Metadata.Append(n)
}

// SetModified sets dcterms:modified (EPUB 3).
func (p *Package) SetModified(ts string) {
	for _, m := range p.Metas() {
		if m.Get("property") == "dcterms:modified" && m.Get("refines") == "" {
			m.SetText(ts)
			return
		}
	}
	n := Elem(p.childPrefix()+"meta", "property", "dcterms:modified")
	n.SetText(ts)
	p.Metadata.Append(n)
}

// SetSimpleDC replaces all dc:<local> elements with one element per value.
func (p *Package) SetSimpleDC(local string, values ...string) {
	for _, n := range p.DC(local) {
		if n.Parent != nil {
			n.Parent.Remove(n)
		}
	}
	for _, v := range values {
		n := Elem(p.dcPrefix() + ":" + local)
		n.SetText(v)
		p.Metadata.Append(n)
	}
}

// SetCreators replaces the dc:creator elements (and their refinements).
func (p *Package) SetCreators(people []model.Person) {
	for _, n := range p.DC("creator") {
		if id := n.Get("id"); id != "" {
			for _, m := range p.Metas() {
				if m.Get("refines") == "#"+id && m.Parent != nil {
					m.Parent.Remove(m)
				}
			}
		}
		if n.Parent != nil {
			n.Parent.Remove(n)
		}
	}
	for i, person := range people {
		id := "creator" + itoa(i+1)
		n := Elem(p.dcPrefix()+":creator", "id", id)
		n.SetText(person.Name)
		if strings.HasPrefix(p.Version, "2") {
			if person.FileAs != "" {
				n.Attr = append(n.Attr, Elem("x", "opf:file-as", person.FileAs).Attr...)
			}
			n.Attr = append(n.Attr, Elem("x", "opf:role", "aut").Attr...)
			p.ensureOPFPrefix()
			p.Metadata.Append(n)
			continue
		}
		p.Metadata.Append(n)
		role := Elem(p.childPrefix()+"meta", "refines", "#"+id, "property", "role", "scheme", "marc:relators")
		role.SetText("aut")
		p.Metadata.Append(role)
		if person.FileAs != "" {
			fa := Elem(p.childPrefix()+"meta", "refines", "#"+id, "property", "file-as")
			fa.SetText(person.FileAs)
			p.Metadata.Append(fa)
		}
	}
}

func (p *Package) ensureOPFPrefix() {
	if pre, ok := p.Metadata.PrefixFor(NSOPF); ok && pre == "opf" {
		return
	}
	p.Root.Attr = append(p.Root.Attr, Elem("x", "xmlns:opf", NSOPF).Attr...)
}

// SetMetaName sets (or removes, if value is "") an EPUB 2 named meta.
func (p *Package) SetMetaName(name, value string) {
	for _, m := range p.Metas() {
		if strings.EqualFold(m.Get("name"), name) && m.Parent != nil {
			m.Parent.Remove(m)
		}
	}
	if value != "" {
		p.Metadata.Append(Elem(p.childPrefix()+"meta", "name", name, "content", value))
	}
}

// RemoveItem removes a manifest item and every spine/guide reference to it.
func (p *Package) RemoveItem(it *Item) {
	p.Manifest.Remove(it.Node)
	for _, ref := range p.Spine.Elements() {
		if ref.Is("", "itemref") && ref.Get("idref") == it.ID {
			p.Spine.Remove(ref)
		}
	}
}

func cleanText(s string) string { return strings.Join(strings.Fields(s), " ") }

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	neg := i < 0
	if neg {
		i = -i
	}
	var b [20]byte
	n := len(b)
	for i > 0 {
		n--
		b[n] = byte('0' + i%10)
		i /= 10
	}
	if neg {
		n--
		b[n] = '-'
	}
	return string(b[n:])
}
