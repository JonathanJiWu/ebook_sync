package epub

import (
	"strings"
	"testing"
)

func TestCheckXML(t *testing.T) {
	for _, doc := range []string{
		`<a/>`,
		"<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<!DOCTYPE html>\n<!-- x --><html xmlns=\"http://www.w3.org/1999/xhtml\"><p title=\"1 &gt; 0\">a &amp; b&#160;<br/></p></html>\n<!-- y -->\n",
		`<a xmlns:x="http://x.example/" xmlns="http://y.example/"><b xmlns=""><x:c x:d="1" d="2" xml:lang="en"/></b></a>`,
		`<a xmlns:x="http://x.example/" xmlns:y="http://y.example/" x:d="1" y:d="2"/>`,
	} {
		if err := CheckXML(strings.NewReader(doc)); err != nil {
			t.Errorf("%v: %s", err, doc)
		}
	}
	for name, doc := range map[string]string{
		"nothing":                        "  \n",
		"text before":                    `x<a/>`,
		"text after":                     `<a/>x`,
		"two documents":                  `<a/><b/>`,
		"not closed":                     `<a><b></b>`,
		"closed in the wrong order":      `<a><b></a></b>`,
		"closed twice":                   `<a></a></a>`,
		"a bare ampersand":               `<a>x & y</a>`,
		"an entity of HTML":              `<a>x&nbsp;y</a>`,
		"a character that XML refuses":   "<a>\x01</a>",
		"a reference to such a one":      `<a>&#1;</a>`,
		"broken UTF-8":                   "<a>\xff</a>",
		"an attribute without quotes":    `<a b=c/>`,
		"an attribute without a value":   `<a b/>`,
		"an attribute twice":             `<a b="1" b="2"/>`,
		"an attribute twice, two names":  `<a xmlns:x="http://x.example/" xmlns:y="http://x.example/" x:d="1" y:d="2"/>`,
		"a prefix nobody declared":       `<x:a/>`,
		"a prefix declared elsewhere":    `<a><b xmlns:x="http://x.example/"/><x:c/></a>`,
		"an attribute with such a one":   `<a x:b="1"/>`,
		"a namespace taken back":         `<a xmlns:x=""/>`,
		"a namespace that is no address": `<a xmlns:x="a b"/>`,
		"a name with two colons":         `<a:b:c/>`,
		"a name that ends in a colon":    `<a:/>`,
		"two dashes in a comment":        `<a><!-- a -- b --></a>`,
		"a declaration in the middle":    `<a><?xml version="1.0"?></a>`,
		"a declaration after a space":    ` <?xml version="1.0"?><a/>`,
		"a declaration in capitals":      `<a><?XML x?></a>`,
	} {
		if CheckXML(strings.NewReader(doc)) == nil {
			t.Errorf("%s: not found in %s", name, doc)
		}
	}
	if err := CheckXML(strings.NewReader("<a>\n<b>\n<c x=\"1\" x=\"2\"/></b></a>")); err == nil || !strings.Contains(err.Error(), "line 3") {
		t.Errorf("the line is missing: %v", err)
	}
}
