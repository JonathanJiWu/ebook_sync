package epub

import (
	"strings"
)

const errNoDrawing = xmlError("there is no drawing in it")

// SanitizeSVG removes scripts, animation, event handlers and remote
// references from a standalone SVG image. It returns the number of removals.
func SanitizeSVG(data []byte, dir string, renames map[string]string) ([]byte, int, error) {
	doc, err := ParseXML(data)
	if err != nil {
		return nil, 0, err
	}
	roots := doc.Elements()
	if len(roots) == 0 || roots[0].Local != "svg" {
		return nil, 0, errNoDrawing
	}
	if roots[0].Prefix == "" {
		// Without the right namespace it is no drawing. Some forget it; others,
		// such as Adobe Illustrator, define it in a DTD, which is never read.
		roots[0].Set("xmlns", NSSVG)
	}
	removed := 0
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
	attrs := func(c *XNode) {
		local := strings.ToLower(c.Local)
		out := c.Attr[:0]
		for _, a := range c.Attr {
			key := strings.ToLower(a.Name.Local)
			switch {
			case a.Name.Space == "xmlns" && a.Name.Local == "xlink":
				a.Value = NSXLink
			case a.Name.Space == "xmlns", a.Name.Space == "" && key == "xmlns":
				// ParseXML has seen to these.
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
			if c.Kind != XElement {
				return false
			}
			switch name := strings.ToLower(c.Local); {
			case dropElements[name], name == "meta", name == "link":
				removed++
				return true
			case unwrapElements[name]:
				// From a page inside the drawing. What is inside it stays, in
				// the namespace that it is in.
				removed++
				c.Local = "span"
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
	return doc.Bytes(), removed, nil
}
