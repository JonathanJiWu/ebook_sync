package epub

import (
	"bytes"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/pgaskin/kepubify/_/html/golang.org/x/net/html"
)

// TOCEntry is one table-of-contents entry; Target is a zip path plus fragment.
type TOCEntry struct {
	Label    string
	Target   string
	Children []TOCEntry
}

// A Kobo Libra 2 that opens a book with more than 5,000 entries in its table
// of contents takes about a minute over them. Then its watchdog restarts it
// (docs/SAFETY.md).
const (
	MaxContents      = 2000
	maxContentsDepth = 8
	maxPageList      = 10000 // the pages of the printed book
)

// makeContents writes the NCX table of contents, which Nickel uses for KEPUBs,
// anew. What it says comes from the book's NCX, from its EPUB 3 navigation
// document, or from its chapters.
func (b *Book) makeContents() {
	ncx := b.findNCX()
	inSpine := map[string]bool{}
	for _, it := range b.Pkg.SpineItems() {
		inSpine[it.Path] = true
	}
	places := map[string]map[string]bool{} // zip path of a chapter -> the IDs in it
	toPage := func(target string) string { return b.leadsTo(target, inSpine, places, true) }
	lead := func(target string) string { return b.leadsTo(target, inSpine, places, false) }

	var entries, pages []TOCEntry
	if ncx != nil {
		var doc *XNode
		if doc, _ = ParseXML(b.Files.Get(ncx.Path)); doc != nil {
			dir := dirOf(ncx.Path)
			if first := doc.Find("", "navPoint"); first != nil {
				entries = tidyContents(ncxEntries(first.Parent, "navPoint", dir), 1, lead)
			}
			if list := doc.Find("", "pageList"); list != nil && len(list.Children) <= 2*maxPageList {
				pages = tidyContents(ncxEntries(list, "pageTarget", dir), 1, toPage)
			}
		}
	}
	made := len(entries) == 0
	if made {
		entries = tidyContents(b.navEntries(), 1, lead)
	}
	if len(entries) == 0 {
		for i, it := range b.Pkg.SpineItems() {
			d := b.Docs[it.Path]
			if d == nil || (d.TextChars == 0 && i > 0) {
				continue
			}
			label := Shorten(d.Title, maxLabel)
			if label == "" {
				label = "Section " + itoa(len(entries)+1)
			}
			entries = append(entries, TOCEntry{Label: label, Target: it.Path})
		}
	}
	if len(entries) == 0 {
		return
	}
	zp := path.Join(b.Pkg.Dir, "toc.ncx")
	if ncx != nil && dirOf(ncx.Path) == b.Pkg.Dir {
		zp = ncx.Path
	} else {
		// It goes beside the package document, so that both call a chapter by
		// the same name. The reader compares the names.
		for i := 2; b.Files.Taken(zp); i++ {
			zp = path.Join(b.Pkg.Dir, "toc-"+itoa(i)+".ncx")
		}
	}
	entries, before, after := limitContents(entries, MaxContents)
	if after < before {
		b.warn("EPUB-028", zp, "Shortened the table of contents from %d to %d entries: a very long one can make the Kobo restart.", before, after)
	}
	title := ""
	if t := b.Pkg.DC("title"); len(t) > 0 {
		title = cleanText(t[0].Text())
	}
	uid := "urn:ebook-sync:generated"
	if u := b.Pkg.UniqueIdentifier(); u != nil && cleanText(u.Text()) != "" {
		uid = cleanText(u.Text())
	}
	b.put(zp, buildNCX(uid, title, dirOf(zp), entries, pages))
	switch {
	case ncx == nil:
		ncx = b.Pkg.AddItem(b.Pkg.UniqueID("ncx"), zp, "application/x-dtbncx+xml", "")
	case ncx.Path != zp:
		b.Files.Delete(ncx.Path)
		ncx.Node.Set("href", Relative(b.Pkg.Dir, zp))
	}
	b.Pkg.Spine.Set("toc", ncx.ID)
	if made {
		b.info("EPUB-024", zp, "Generated a table of contents for the reader.")
	}
}

// findNCX returns the item of the NCX table of contents, or nil.
func (b *Book) findNCX() *Item {
	if id := b.Pkg.Spine.Get("toc"); id != "" {
		if it := b.Pkg.ItemByID(id); it != nil && !isContentType(it) && !strings.HasPrefix(it.MediaType, "image/") {
			return it
		}
	}
	for _, it := range b.Pkg.Items() {
		if it.MediaType == "application/x-dtbncx+xml" {
			return it
		}
	}
	return nil
}

// ncxEntries reads the entries of one kind, "navPoint" or "pageTarget", below
// an element of an NCX file in the folder dir.
func ncxEntries(list *XNode, kind, dir string) []TOCEntry {
	var out []TOCEntry
	for _, n := range list.Elements() {
		if !n.Is("", kind) {
			continue
		}
		var e TOCEntry
		for _, c := range n.Elements() {
			switch {
			case c.Is("", "navLabel") && e.Label == "":
				if t := c.Find("", "text"); t != nil {
					e.Label = t.Text()
				}
			case c.Is("", "content"):
				e.Target = targetOf(dir, "", c.Get("src"))
			}
		}
		e.Children = ncxEntries(n, kind, dir)
		out = append(out, e)
	}
	return out
}

// targetOf returns where a link in the file self, which is in the folder dir,
// leads: a zip path plus fragment, or "" if it leads out of the book.
func targetOf(dir, self, href string) string {
	href = strings.TrimSpace(href)
	if href == "" || !isLocalRef(href) {
		return ""
	}
	name, id, linked := strings.Cut(href, "#")
	if linked {
		id = "#" + id
	}
	if name == "" {
		return self + id
	}
	return Resolve(dir, name) + id
}

var idRE = regexp.MustCompile(`\s(?:id|name|xml:id)="([^"]*)"`)

// leadsTo returns where a link from the table of contents leads in the
// finished book, or "" if the reader cannot go there. A Kobo keeps the
// highlights of a chapter under the address in this list, and shows them only
// if that is the address of the page (docs/SAFETY.md). So a place at the top of
// its page is left out, except in the list of printed pages.
func (b *Book) leadsTo(target string, inSpine map[string]bool, places map[string]map[string]bool, printed bool) string {
	name, id, _ := strings.Cut(target, "#")
	if page := b.pages[name]; page != "" {
		return page
	}
	name, ok := b.Files.Lookup(name)
	if !ok || !inSpine[name] || b.Docs[name] == nil {
		return ""
	}
	if id == "" {
		return name
	}
	if places[name] == nil {
		places[name] = map[string]bool{}
		for _, m := range idRE.FindAllSubmatch(b.Docs[name].Bytes, -1) {
			places[name][html.UnescapeString(string(m[1]))] = true
		}
	}
	plain := id
	if !places[name][id] {
		plain, _ = url.PathUnescape(id)
	}
	if !places[name][plain] || b.Docs[name].Top[plain] && !printed {
		return name
	}
	return name + "#" + id
}

// tidyContents leaves out the entries that have no name or lead nowhere, and
// moves up what is below them. An entry that only lacks a place of its own,
// such as the title of a part, leads to the first one below it.
func tidyContents(entries []TOCEntry, depth int, lead func(target string) string) []TOCEntry {
	var out []TOCEntry
	for _, e := range entries {
		e.Label = Shorten(tidyLabel(e.Label), maxLabel)
		e.Target = lead(e.Target)
		e.Children = tidyContents(e.Children, min(depth+1, maxContentsDepth), lead)
		if e.Target == "" && len(e.Children) > 0 {
			e.Target = e.Children[0].Target
		}
		below := e.Children
		if e.Label != "" && e.Target != "" {
			if depth == maxContentsDepth {
				e.Children = nil
			}
			out = append(out, e)
			if depth < maxContentsDepth {
				continue
			}
		}
		out = append(out, below...)
	}
	return out
}

// limitContents shortens a table of contents to at most n entries. The upper
// levels stay. Of the first level that does not fit, every second, third …
// entry stays, so that there is always one near, and what is below it goes.
func limitContents(entries []TOCEntry, n int) (out []TOCEntry, before, after int) {
	var levels []int
	var count func(es []TOCEntry, depth int)
	count = func(es []TOCEntry, depth int) {
		if len(es) > 0 && depth == len(levels) {
			levels = append(levels, 0)
		}
		for _, e := range es {
			levels[depth]++
			count(e.Children, depth+1)
		}
	}
	count(entries, 0)
	whole, every := 0, 0 // levels that stay whole; what stays of the next one
	for i, c := range levels {
		before += c
		if whole < i {
			continue
		}
		if room := n - after; c <= room {
			whole++
			after += c
		} else if room >= after {
			every = (c + room - 1) / room
		}
	}
	if whole == len(levels) {
		return entries, before, after
	}
	seen := 0
	var cut func(es []TOCEntry, depth int) []TOCEntry
	cut = func(es []TOCEntry, depth int) []TOCEntry {
		if depth < whole {
			es = slices.Clone(es)
			for i := range es {
				es[i].Children = cut(es[i].Children, depth+1)
			}
			return es
		}
		var out []TOCEntry
		for _, e := range es {
			if every > 0 && seen%every == 0 {
				e.Children = nil
				out = append(out, e)
				after++
			}
			seen++
		}
		return out
	}
	return cut(entries, 0), before, after
}

// navEntries reads the EPUB 3 navigation document.
func (b *Book) navEntries() []TOCEntry {
	for _, it := range b.Pkg.Items() {
		if !it.HasProperty("nav") {
			continue
		}
		root, err := ParseHTML(b.Files.Get(it.Path))
		if err != nil {
			return nil
		}
		var navs []*html.Node
		var find func(*html.Node)
		find = func(n *html.Node) {
			if n.Type == html.ElementNode && n.Data == "nav" {
				navs = append(navs, n)
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				find(c)
			}
		}
		find(root)
		var nav *html.Node
		for _, n := range navs {
			if strings.Contains(attr(n, "epub:type"), "toc") || strings.Contains(attrNS(n, "epub", "type"), "toc") {
				nav = n
				break
			}
		}
		if nav == nil && len(navs) > 0 {
			nav = navs[0]
		}
		if nav == nil {
			return nil
		}
		dir := dirOf(it.Path)
		// The standard wants a list of links, or of names with a list below
		// them. Some books have boxes around these, or the name beside the link.
		var read func(n *html.Node, e *TOCEntry, linked *bool) // linked: the name is that of a link
		read = func(n *html.Node, e *TOCEntry, linked *bool) {
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				switch {
				case c.Type == html.TextNode && !*linked && len(e.Label) < 4*maxLabel:
					e.Label += c.Data
				case c.Type == html.ElementNode && c.Data == "li":
					var below TOCEntry
					read(c, &below, new(bool))
					e.Children = append(e.Children, below)
				case c.Type == html.ElementNode && c.Data == "a" && !*linked:
					label, target := textOf(c), targetOf(dir, it.Path, attr(c, "href"))
					if *linked = cleanText(label) != ""; *linked {
						e.Label = label
					}
					if *linked || e.Target == "" {
						e.Target = target
					}
				default:
					read(c, e, linked)
				}
			}
		}
		var top TOCEntry
		read(nav, &top, new(bool))
		return top.Children
	}
	return nil
}

// buildNCX writes a table of contents for a file in the folder ncxDir. pages
// are the pages of the printed book.
func buildNCX(uid, title, ncxDir string, entries, pages []TOCEntry) []byte {
	var b bytes.Buffer
	depth := 0
	var measure func([]TOCEntry, int)
	measure = func(es []TOCEntry, d int) {
		for _, e := range es {
			depth = max(depth, d)
			measure(e.Children, d+1)
		}
	}
	measure(entries, 1)
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<ncx xmlns="http://www.daisy.org/z3986/2005/ncx/" version="2005-1">` + "\n")
	b.WriteString(`  <head>` + "\n")
	b.WriteString(`    <meta name="dtb:uid" content="` + xmlAttrEscape(uid) + `"/>` + "\n")
	b.WriteString(`    <meta name="dtb:depth" content="` + itoa(depth) + `"/>` + "\n")
	b.WriteString(`    <meta name="dtb:totalPageCount" content="` + itoa(len(pages)) + `"/>` + "\n")
	b.WriteString(`    <meta name="dtb:maxPageNumber" content="` + itoa(len(pages)) + `"/>` + "\n")
	b.WriteString(`  </head>` + "\n")
	b.WriteString(`  <docTitle><text>` + xmlAttrEscape(title) + `</text></docTitle>` + "\n")
	b.WriteString(`  <navMap>` + "\n")
	n := 0
	order := map[string]int{} // entries that lead to the same place have the same number
	open := func(indent, kind, attrs string, e TOCEntry) {
		n++
		if order[e.Target] == 0 {
			order[e.Target] = len(order) + 1
		}
		target, id, linked := strings.Cut(e.Target, "#")
		href := Relative(ncxDir, target)
		if linked {
			href += "#" + id
		}
		b.WriteString(indent + `<` + kind + ` id="` + strings.ToLower(kind) + `-` + itoa(n) + `"` + attrs + ` playOrder="` + itoa(order[e.Target]) + `">` + "\n")
		b.WriteString(indent + `  <navLabel><text>` + xmlAttrEscape(e.Label) + `</text></navLabel>` + "\n")
		b.WriteString(indent + `  <content src="` + xmlAttrEscape(href) + `"/>` + "\n")
	}
	var write func([]TOCEntry, string)
	write = func(es []TOCEntry, indent string) {
		for _, e := range es {
			open(indent, "navPoint", "", e)
			inner := indent
			if len(inner) < 20 { // it is only for people who look at the file
				inner += "  "
			}
			write(e.Children, inner)
			b.WriteString(indent + `</navPoint>` + "\n")
		}
	}
	write(entries, "    ")
	b.WriteString(`  </navMap>` + "\n")
	if len(pages) > 0 {
		b.WriteString(`  <pageList>` + "\n")
		for i, e := range pages {
			open("    ", "pageTarget", ` type="normal" value="`+itoa(i+1)+`"`, e)
			b.WriteString(`    </pageTarget>` + "\n")
		}
		b.WriteString(`  </pageList>` + "\n")
	}
	b.WriteString(`</ncx>` + "\n")
	return b.Bytes()
}

// otherXML are the kinds of files besides chapters, drawings and the table of
// contents that a reader may look at.
func otherXML(name, mediaType string) bool {
	switch name {
	case "META-INF/com.kobobooks.display-options.xml", "META-INF/com.apple.ibooks.display-options.xml":
		return true
	}
	return mediaType == "application/oebps-page-map+xml" || mediaType == "application/vnd.adobe-page-template+xml" || mediaType == "application/adobe-page-template+xml"
}

// tidyOthers writes what else the reader may look at anew, and leaves out
// every file that no step of the conversion has checked: sound and films,
// which the Kobo does not play, and whatever else is in the archive.
func (b *Book) tidyOthers() {
	b.checked["mimetype"], b.checked["META-INF/container.xml"], b.checked[b.Pkg.Path] = true, true, true
	if len(b.DRM.ObfuscatedFonts) > 0 {
		b.checked["META-INF/encryption.xml"] = true
		if doc, err := ParseXML(b.Files.Get("META-INF/encryption.xml")); err == nil {
			b.put("META-INF/encryption.xml", doc.Bytes())
		}
	}
	types := map[string]string{}
	for _, it := range b.Pkg.Items() {
		types[it.Path] = it.MediaType
	}
	n, example := 0, ""
	for _, name := range slices.Clone(b.Files.Order) {
		if b.checked[name] {
			continue
		}
		if data := b.Files.Get(name); otherXML(name, types[name]) && len(data) < MaxStylesheetBytes {
			if doc, err := ParseXML(data); err == nil && len(doc.Elements()) > 0 {
				b.put(name, doc.Bytes())
				continue
			}
		}
		b.Files.Delete(name)
		if n++; example == "" && !strings.HasPrefix(name, "META-INF/") {
			example = name
		}
	}
	if n == 0 {
		return
	}
	if example != "" {
		example = ", such as " + example
	}
	b.info("EPUB-029", "", "Left out %d file(s) that the Kobo does not use%s.", n, example)
	gone := map[string]bool{}
	for _, it := range b.Pkg.Items() {
		if !b.Files.Has(it.Path) {
			gone[it.ID] = true
		}
	}
	b.Pkg.Manifest.RemoveAll(func(it *XNode) bool { return it.Is("", "item") && gone[it.Get("id")] })
	b.Pkg.Spine.RemoveAll(func(ref *XNode) bool { return ref.Is("", "itemref") && gone[ref.Get("idref")] })
}

// dropDeadReferences takes out of the package document what leads nowhere,
// or out of the book.
func (b *Book) dropDeadReferences() {
	root := b.Pkg.Root
	alive := func(n *XNode) bool {
		name, id, linked := strings.Cut(targetOf(b.Pkg.Dir, "", n.Get("href")), "#")
		if page := b.pages[name]; page != "" {
			name, linked = page, false
		} else if to := b.renames[name]; to != "" {
			name = to
		}
		real, ok := b.Files.Lookup(name)
		if !ok {
			return false
		}
		if real != Resolve(b.Pkg.Dir, n.Get("href")) {
			href := Relative(b.Pkg.Dir, real)
			if linked {
				href += "#" + id
			}
			n.Set("href", href)
		}
		return true
	}
	ids := map[string]bool{}
	var walk func(n *XNode)
	walk = func(n *XNode) {
		n.RemoveAll(func(c *XNode) bool {
			if (c.Is("", "reference") || c.Is("", "link")) && !alive(c) {
				return true
			}
			ids[c.Get("id")] = true
			walk(c)
			return c.Is("", "guide") && len(c.Elements()) == 0 || c.Is("", "bindings")
		})
	}
	walk(root)
	for _, c := range append(b.Pkg.Manifest.Elements(), b.Pkg.Spine) {
		for _, name := range []string{"fallback", "fallback-style", "media-overlay", "page-map"} {
			if id := c.Get(name); id != "" && !ids[id] {
				c.Unset(name)
			}
		}
	}
	b.Pkg.Metadata.RemoveAll(func(m *XNode) bool {
		id, ok := strings.CutPrefix(m.Get("refines"), "#")
		return ok && !ids[id]
	})
}
