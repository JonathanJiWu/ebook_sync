package epub

import (
	"encoding/xml"
	"slices"
	"strings"
)

// SanitizeSVG removes scripts, animation, event handlers and remote
// references from a standalone SVG image. It returns the number of removals.
func SanitizeSVG(data []byte, dir string, renames map[string]string) ([]byte, int, error) {
	data, _, err := ToUTF8(data)
	if err != nil {
		return nil, 0, err
	}
	doc, err := ParseXML(data)
	if err != nil {
		return nil, 0, err
	}
	removed := 0
	links := false // it has attributes such as xlink:href
	rewrite := func(ref string) (string, bool) {
		if !isLocalRef(ref) {
			return ref, isDataImage(ref)
		}
		if strings.HasPrefix(ref, "#") {
			return ref, true
		}
		frag := ""
		if i := strings.IndexByte(ref, '#'); i >= 0 {
			frag = ref[i:]
		}
		if nt, ok := renames[Resolve(dir, ref)]; ok {
			return Relative(dir, nt) + frag, true
		}
		return ref, true
	}
	css := func(src string) (string, bool) {
		clean, st := SanitizeCSS([]byte(src), rewrite)
		removed += st.Remote + st.Unsafe
		return strings.TrimSpace(string(clean)), st != cssStats{}
	}
	prefixes := map[string]int{"xml": 1, "xlink": 1} // declared around the current element
	// declare counts the prefixes that an element declares, and returns them.
	declare := func(c *XNode) []string {
		var declared []string
		for _, a := range c.Attr {
			if a.Name.Space == "xmlns" && namespaceOK(a.Name.Local, a.Value) {
				declared = append(declared, a.Name.Local)
				prefixes[a.Name.Local]++
			}
		}
		return declared
	}
	attrs := func(c *XNode) {
		local := strings.ToLower(c.Local)
		seen := map[xml.Name]bool{}
		out := c.Attr[:0]
		for _, a := range c.Attr {
			if seen[a.Name] {
				continue // XML does not allow the same one twice
			}
			seen[a.Name] = true
			links = links || a.Name.Space == "xlink"
			key := strings.ToLower(a.Name.Local)
			switch {
			case a.Name.Space == "xmlns" && a.Name.Local == "xlink":
				a.Value = NSXLink
			case a.Name.Space == "xmlns", a.Name.Space == "" && key == "xmlns":
				if !namespaceOK(a.Name.Local, a.Value) {
					continue
				}
			case a.Name.Space != "" && prefixes[a.Name.Space] == 0:
				continue
			case strings.HasPrefix(key, "on"):
				removed++
				continue
			case a.Name.Space == "xml" && key == "base", a.Name.Space == "" && dropAttrs[key]:
				continue
			case key == "href" || key == "src":
				v, ok := rewrite(strings.TrimSpace(a.Value))
				if !ok {
					lv := strings.ToLower(strings.TrimSpace(a.Value))
					if local == "a" && (strings.HasPrefix(lv, "http://") || strings.HasPrefix(lv, "https://") || strings.HasPrefix(lv, "mailto:")) {
						break
					}
					removed++
					continue
				}
				a.Value = v
			case key == "style":
				a.Value, _ = css(a.Value)
			case paintAttrs[key]:
				if clean, changed := css(a.Value); changed {
					a.Value = clean
				}
			}
			out = append(out, a)
		}
		c.Attr = out
	}
	var walk func(n *XNode)
	walk = func(n *XNode) {
		n.RemoveAll(func(c *XNode) bool {
			if c.Kind == XProcInst {
				return true // xml-stylesheet could load remote CSS
			}
			if c.Kind != XElement {
				return false
			}
			if dropElements[strings.ToLower(c.Local)] {
				removed++
				return true
			}
			declared := declare(c)
			defer func() {
				for _, p := range declared {
					prefixes[p]--
				}
			}()
			if c.Prefix != "" && prefixes[c.Prefix] == 0 {
				return true // notes of the program that made it, which are not drawn
			}
			attrs(c)
			if strings.EqualFold(c.Local, "style") {
				clean, _ := css(c.Text())
				c.SetText(clean)
				return false
			}
			walk(c)
			return false
		})
	}
	walk(doc)
	for _, root := range doc.Elements() {
		if root.Local != "svg" {
			continue
		}
		// Without the right namespaces it is no drawing. Some forget them;
		// others, such as Adobe Illustrator, define them in a DTD, which is
		// never read.
		if root.Prefix == "" {
			root.Set("xmlns", NSSVG)
		}
		xlink := xml.Name{Space: "xmlns", Local: "xlink"}
		if links && !slices.ContainsFunc(root.Attr, func(a xml.Attr) bool { return a.Name == xlink }) {
			root.Attr = append(root.Attr, xml.Attr{Name: xlink, Value: NSXLink})
		}
	}
	return doc.Bytes(), removed, nil
}
