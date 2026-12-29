package epub

import (
	"bytes"
	"encoding/xml"
	"io"
	"strings"
	"testing"
)

// The package document is the first thing that a reader reads, as XML. One
// fault in it, and the book does not open.
func TestOddPackageDocuments(t *testing.T) {
	const plain = `<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="2.0" unique-identifier="uid">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:opf="http://www.idpf.org/2007/opf"><dc:identifier id="uid">urn:x:1</dc:identifier><dc:title>Test Book</dc:title><dc:creator opf:role="aut" opf:file-as="Austen, Jane">Jane Austen</dc:creator><dc:language>en</dc:language></metadata>
<manifest><item id="c" href="c.xhtml" media-type="application/xhtml+xml"/></manifest><spine><itemref idref="c"/></spine></package>`
	for name, change := range map[string][2]string{
		"as it should be":                      {"", ""},
		"an attribute twice":                   {`<item id="c"`, `<item id="c" id="c"`},
		"the version twice":                    {`version="2.0"`, `version="2.0" version="3.0"`},
		"a role twice":                         {`opf:role="aut"`, `opf:role="aut" opf:role="aut"`},
		"a role twice, under two names":        {`<dc:creator opf:role="aut"`, `<dc:creator xmlns:o="http://www.idpf.org/2007/opf" o:role="aut" opf:role="aut"`},
		"opf: not declared":                    {` xmlns:opf="http://www.idpf.org/2007/opf"`, ``},
		"dc: not declared":                     {` xmlns:dc="http://purl.org/dc/elements/1.1/"`, ``},
		"dc: declared with a space at the end": {`elements/1.1/"`, `elements/1.1/ "`},
		"no namespace":                         {` xmlns="http://www.idpf.org/2007/opf"`, ``},
		"dcterms: not declared":                {`<dc:language>`, `<dcterms:modified>2020-01-01</dcterms:modified><dc:language>`},
		"xsi: not declared":                    {`<dc:language>`, `<dc:date xsi:type="dcterms:W3CDTF">2020</dc:date><dc:language>`},
		"an unknown prefix not declared":       {`<dc:language>`, `<foo:bar foo:x="1">x</foo:bar><dc:type foo:y="2">z</dc:type><dc:language>`},
		"a prefix taken back":                  {`<metadata `, `<metadata xmlns:q="" `},
		"xml: declared as something else":      {`<metadata `, `<metadata xmlns:xml="http://foo.example/" `},
		"a name that ends in a colon":          {`<dc:language>`, `<b:>x</b:><dc:type c:="1">z</dc:type><dc:language>`},
		"text before":                          {`<package`, `garbage &amp; <package`},
		"text after":                           {`</package>`, "</package>\ngarbage &amp; more"},
		"a second document after":              {`</package>`, `</package><package version="3.0"/>`},
		"a stray end tag before":               {`<package`, `</meta><package`},
		"a character that XML refuses":         {`Test Book`, `Test &#1;&#x0;&#xFFFF;&#99999999999;Book`},
		"a form feed in place of a space":      {`Test Book`, `Test&#12;Book`},
		"a comment before the declaration":     {`<?xml version="1.0" encoding="UTF-8"?>`, `<!-- made by x --><?xml version="1.0" encoding="ISO-8859-1"?>`},
		"XML 1.1":                              {`<?xml version="1.0"`, `<?xml version="1.1"`},
		"an instruction in capitals":           {`<manifest>`, `<?XML foo?><?a:b c?><manifest>`},
	} {
		t.Run(name, func(t *testing.T) {
			opf := strings.Replace(plain, change[0], change[1], 1)
			if change[0] != "" && opf == plain {
				t.Fatal("nothing to change")
			}
			b, pkg := finish(t, bookOf(t, opf, map[string]string{"c.xhtml": onePage}), true)
			if err := CheckXML(bytes.NewReader(b.Pkg.Doc.Bytes())); err != nil {
				t.Errorf("%v: %s", err, b.Pkg.Doc.Bytes())
			}
			if ns := pkg.Root.NS(); ns != NSOPF {
				t.Errorf("the package is in the namespace %q", ns)
			}
			m := pkg.ExtractMetadata()
			if m.Title != "Test Book" || m.Language != "en" || len(m.Creators) != 1 || m.Creators[0] != (RawCreator{"Jane Austen", "Austen, Jane", "aut"}) || len(pkg.SpineItems()) != 1 {
				t.Errorf("read as %+v: %s", m, b.Pkg.Doc.Bytes())
			}
		})
	}
}

// Drawings that are not quite XML are still shown.
func TestOddDrawings(t *testing.T) {
	const ns = `xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink"`
	for name, svg := range map[string]string{
		"text after it":                    `<svg ` + ns + `><rect id="r"/></svg>garbage`,
		"text before it":                   `x<svg ` + ns + `><rect id="r"/></svg>`,
		"two drawings":                     `<svg ` + ns + `><rect id="r"/></svg><svg ` + ns + `><rect/></svg>`,
		"its own prefix, not declared":     `<svg:svg><svg:rect id="r"/></svg:svg>`,
		"a link twice, under two names":    `<svg ` + ns + ` xmlns:xl="http://www.w3.org/1999/xlink"><image id="r" xlink:href="a.png" xl:href="b.png"/></svg>`,
		"a character that XML refuses":     `<svg ` + ns + `><text id="r">a&#2;b</text></svg>`,
		"a stylesheet in an instruction":   `<?xml-stylesheet href="http://evil.example/x.css"?><svg ` + ns + `><rect id="r"/></svg>`,
		"another namespace, without a URI": `<svg ` + ns + ` xmlns:bad="a b"><g xmlns=""><desc/></g><rect id="r" bad:x="1"/></svg>`,
	} {
		t.Run(name, func(t *testing.T) {
			if out := drawing(t, svg); !strings.Contains(out, `id="r"`) {
				t.Errorf("the drawing is gone: %s", out)
			}
		})
	}
	for name, svg := range map[string]string{
		"a page":           `<html xmlns="http://www.w3.org/1999/xhtml"><body><svg ` + ns + `/></body></html>`,
		"nothing":          ` `,
		"broken in itself": `<svg ` + ns + `><rect <</svg>`,
	} {
		if out, _, err := SanitizeSVG([]byte(svg), "", nil); err == nil {
			t.Errorf("%s was taken for a drawing: %s", name, out)
		}
	}
}

// Programs such as draw.io write the labels of a drawing as HTML inside it.
func TestLabelsInDrawings(t *testing.T) {
	out := drawing(t, `<svg xmlns="http://www.w3.org/2000/svg" xmlns:h="http://www.w3.org/1999/xhtml"><switch><foreignObject>`+
		`<div xmlns="http://www.w3.org/1999/xhtml"><meta http-equiv="refresh" content="0;url=http://evil.example/"/><link rel="stylesheet" href="a.css"/>`+
		`<script>alert(1)</script><p>Start <b>here</b></p><video poster="http://evil.example/p.png" src="a.mp4" onplay="x()"> or <i>there</i></video>`+
		`<button onclick="x()">, now</button></div><h:p>!</h:p></foreignObject><text>Start</text></switch></svg>`)
	labels := ""
	d := xml.NewDecoder(strings.NewReader(out))
	var open []xml.Name
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		switch tok := tok.(type) {
		case xml.StartElement:
			open = append(open, tok.Name)
			switch tok.Name.Local {
			case "meta", "link", "script", "video", "button":
				t.Errorf("<%s> is still there: %s", tok.Name.Local, out)
			}
		case xml.EndElement:
			open = open[:len(open)-1]
		case xml.CharData:
			if len(open) > 0 && open[len(open)-1].Space == NSXHTML {
				labels += string(tok)
			}
		}
	}
	if want := "Start here or there, now!"; labels != want {
		t.Errorf("the labels are %q, want %q: %s", labels, want, out)
	}
	if strings.Contains(out, "evil") || strings.Contains(out, "x()") {
		t.Errorf("not clean: %s", out)
	}
}
