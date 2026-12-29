package epub

import (
	"encoding/xml"
	"io"
	"strings"
	"testing"

	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/unicode"
)

func wellFormed(doc []byte) error {
	d := xml.NewDecoder(strings.NewReader(string(doc)))
	for {
		if _, err := d.Token(); err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
	}
}

// Package documents in the wild are not always valid XML. What can be read is
// read, and what is written is well-formed.
func TestParseXMLIsLenient(t *testing.T) {
	enc := func(e interface{ String(string) (string, error) }, s string) string {
		out, err := e.String(s)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	for name, c := range map[string]struct{ doc, text string }{
		"plain":                              {`<a>été</a>`, "été"},
		"Latin-1, as declared":               {enc(charmap.ISO8859_1.NewEncoder(), `<?xml version="1.0" encoding="ISO-8859-1"?><a>été</a>`), "été"},
		"UTF-8 that says it is Latin-1":      {`<?xml version="1.0" encoding="ISO-8859-1"?><a>été</a>`, "été"},
		"UTF-16":                             {enc(unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewEncoder(), `<?xml version="1.0" encoding="UTF-16"?><a>été</a>`), "été"},
		"UTF-8 with a BOM and an odd letter": {"\xEF\xBB\xBF<a>x\xE9y</a>", "xéy"},
		"control characters":                 {"<a>one\x01\x1a two\x0bthree\x0cfour\uFFFE</a>", "one two three four"},
		"CDATA between text":                 {`<a>one <![CDATA[<two>]]> three</a>`, "one <two> three"},
		"an entity of HTML":                  {`<a>x&nbsp;y</a>`, "x\u00a0y"},
		"a comment before the declaration":   {enc(charmap.ISO8859_2.NewEncoder(), "<!-- made by x -->\n<?xml version=\"1.1\" encoding=\"ISO-8859-2\"?><a>ł été</a>"), "ł été"},
		"references to old separators":       {`<a>one&#12;two&#x0B;three&#1;</a>`, "one two three"},
		"comments that end in dashes":        {`<a>x<!-- a -- b ---><!-- c - --><!-----></a>`, "x"},
	} {
		t.Run(name, func(t *testing.T) {
			doc, err := ParseXML([]byte(c.doc))
			if err != nil {
				t.Fatal(err)
			}
			if got := doc.Text(); got != c.text {
				t.Errorf("text %q, want %q", got, c.text)
			}
			out := doc.Bytes()
			if err := wellFormed(out); err != nil {
				t.Errorf("%v in %q", err, out)
			}
		})
	}
}

// An SVG image is converted to UTF-8 once, not twice.
func TestSVGEncoding(t *testing.T) {
	svg, err := charmap.ISO8859_1.NewEncoder().String(`<?xml version="1.0" encoding="ISO-8859-1"?><svg xmlns="http://www.w3.org/2000/svg"><text>été</text></svg>`)
	if err != nil {
		t.Fatal(err)
	}
	out, _, err := SanitizeSVG([]byte(svg), "", nil)
	if err != nil || !strings.Contains(string(out), "<text>été</text>") {
		t.Errorf("%v: %s", err, out)
	}
}
