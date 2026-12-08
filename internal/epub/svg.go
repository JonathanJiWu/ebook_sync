package epub

import (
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
	var walk func(n *XNode)
	walk = func(n *XNode) {
		for _, c := range append([]*XNode(nil), n.Children...) {
			if c.Kind == XProcInst {
				n.Remove(c) // xml-stylesheet could load remote CSS
				continue
			}
			if c.Kind != XElement {
				continue
			}
			local := strings.ToLower(c.Local)
			if dropElements[local] || local == "script" {
				removed++
				n.Remove(c)
				continue
			}
			attrs := c.Attr[:0]
			for _, a := range c.Attr {
				key := strings.ToLower(a.Name.Local)
				switch {
				case strings.HasPrefix(key, "on"):
					removed++
					continue
				case a.Name.Space == "xml" && key == "base":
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
					clean, st := SanitizeCSS([]byte(a.Value), rewrite)
					removed += st.Remote + st.Imports + st.Unsafe
					a.Value = strings.TrimSpace(string(clean))
				}
				attrs = append(attrs, a)
			}
			c.Attr = attrs
			if local == "style" {
				clean, st := SanitizeCSS([]byte(c.Text()), rewrite)
				removed += st.Remote + st.Imports + st.Unsafe
				c.SetText(string(clean))
				continue
			}
			walk(c)
		}
	}
	walk(doc)
	return doc.Bytes(), removed, nil
}
