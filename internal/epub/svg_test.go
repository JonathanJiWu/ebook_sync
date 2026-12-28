package epub

import (
	"bytes"
	"encoding/xml"
	"io"
	"strings"
	"testing"
)

// drawing returns what SanitizeSVG makes of an SVG image, after checking that
// it is well-formed XML with a drawing in it and never goes online.
func drawing(t *testing.T, svg string) string {
	t.Helper()
	b, _, err := SanitizeSVG([]byte(svg), "img", nil)
	if err != nil {
		t.Fatal(err)
	}
	out := string(b)
	if cssLoads.MatchString(cssCode(out)) || strings.Contains(out, "evil.example") {
		t.Errorf("it goes online: %s", out)
	}
	if err := CheckXML(bytes.NewReader(b)); err != nil {
		t.Errorf("%v: %s", err, out)
	}
	d := xml.NewDecoder(bytes.NewReader(b))
	root := true
	for {
		tok, err := d.Token()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		if e, ok := tok.(xml.StartElement); ok {
			if root && (e.Name != xml.Name{Space: NSSVG, Local: "svg"}) {
				t.Errorf("the image is not a drawing but %v: %s", e.Name, out)
			}
			root = false
		}
	}
}

func TestDrawings(t *testing.T) {
	const ns = `xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink"`
	for name, svg := range map[string]string{
		"paint from the internet": `<svg ` + ns + `><rect id="r" fill="url(http://evil.example/a.svg#x)" filter="u\72l(//evil.example/f)" mask="url('https://evil.example/m')" cursor="url(http://evil.example/c), auto"/></svg>`,
		"HTML inside":             `<svg ` + ns + `><g id="r"/><foreignObject><img xmlns="http://www.w3.org/1999/xhtml" src="a.png" srcset="http://evil.example/a 2x"/><table xmlns="http://www.w3.org/1999/xhtml" background="http://evil.example/b"/></foreignObject></svg>`,
		"an attribute twice":      `<svg ` + ns + `><rect id="r" width="1" width="2"/></svg>`,
		"no namespaces":           `<svg><image id="r" xlink:href="a.png"/></svg>`,
		"its own prefix":          `<s:svg xmlns:s="http://www.w3.org/2000/svg"><s:rect id="r"/></s:svg>`,
		"from Adobe Illustrator": `<!DOCTYPE svg PUBLIC "-//W3C//DTD SVG 1.0//EN" "svg10.dtd" [<!ENTITY ns_svg "http://www.w3.org/2000/svg"><!ENTITY ns_xlink "http://www.w3.org/1999/xlink"><!ENTITY ns_ai "http://ns.adobe.com/AdobeIllustrator/10.0/">]>` +
			`<svg xmlns:i="&ns_ai;" i:viewOrigin="1 2" xmlns="&ns_svg;" xmlns:xlink="&ns_xlink;"><i:pgf id="secret">x</i:pgf><image id="r" xlink:href="a.png" i:knockout="Off"/></svg>`,
		"a prefix without its namespace": `<svg ` + ns + ` xmlns:bad="a b"><sodipodi:namedview inkscape:zoom="1"/><bad:x/><rect id="r" inkscape:label="x"/></svg>`,
		"a style split by comment":       `<svg ` + ns + `><style>@import "http://evil.<!-- -->example/x.css"; rect { fill: url(<!-- -->http://evil.example/x) }</style><g id="r"/></svg>`,
	} {
		t.Run(name, func(t *testing.T) {
			if out := drawing(t, svg); !strings.Contains(out, `id="r"`) {
				t.Errorf("the drawing is gone: %s", out)
			}
		})
	}
	// What a drawing needs stays as it is.
	const fine = `<rect fill="url(#g)" stroke="#fff" style="fill: url(#g)" xlink:href="b.png"/>`
	if out := drawing(t, `<svg `+ns+`>`+fine+`</svg>`); !strings.Contains(out, `fill="url(#g)" stroke="#fff"`) || !strings.Contains(out, `xlink:href="b.png"`) {
		t.Errorf("changed to %s", out)
	}
}

// A drawing of more parts than a page may have would only strain the reader.
func TestDrawingWithTooManyParts(t *testing.T) {
	drawing := func(n int) string {
		return `<svg xmlns="http://www.w3.org/2000/svg">` + repeat(n, func(i int) string { return `<path d="M` + itoa(i*7919) + ` 2h9"/>` }) + `</svg>`
	}
	b, _ := finish(t, bookOf(t, opfOf("", pageItem+`<item id="a" href="a.svg" media-type="image/svg+xml"/><item id="b" href="b.svg" media-type="image/svg+xml"/>`, pageRef),
		map[string]string{"c.xhtml": onePage, "a.svg": drawing(100_000), "b.svg": drawing(300_000)}), true)
	if !b.Files.Has("a.svg") || b.Files.Has("b.svg") {
		t.Errorf("the files are %v", b.Files.Order)
	}
}
