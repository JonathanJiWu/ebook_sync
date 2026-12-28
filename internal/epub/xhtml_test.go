package epub

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/pgaskin/kepubify/v4/kepub"
)

// xhtmlWriter writes chapters in correct XHTML at random. Each word of the
// text is written once.
type xhtmlWriter struct {
	*rand.Rand
	strings.Builder
	words int
	noA   int // a link does not hold another one
}

func (w *xhtmlWriter) one(names ...string) string { return names[w.IntN(len(names))] }

// element writes an element. One with nothing inside is written in either of
// the two ways that XML has for it.
func (w *xhtmlWriter) element(name string, inside ...func()) {
	attrs := ""
	switch name {
	case "img":
		attrs = ` src="a.png" alt=""`
	case "object":
		attrs = ` data="a.swf"`
	case "iframe", "audio", "video", "script":
		attrs = ` src="a"`
	case "style":
		attrs = ` type="text/css"`
	case "svg":
		attrs = ` xmlns="` + NSSVG + `"`
	case "math":
		attrs = ` xmlns="` + NSMathML + `"`
	case "a":
		attrs = fmt.Sprintf(` id="a%d"`, w.words)
	}
	at := w.Len()
	w.WriteString("<" + name + attrs + ">")
	empty := w.Len()
	for _, f := range inside {
		f()
	}
	if w.Len() == empty && w.IntN(3) > 0 {
		s := w.String()[:at]
		w.Reset()
		w.WriteString(s + "<" + name + attrs + "/>")
		return
	}
	w.WriteString("</" + name + ">")
}

func (w *xhtmlWriter) text() {
	w.words++
	fmt.Fprintf(w, " w%d ", w.words)
}

// some calls f up to n times, or not at all.
func (w *xhtmlWriter) some(n int, f func()) func() {
	return func() {
		for range w.IntN(n + 1) {
			f()
		}
	}
}

func (w *xhtmlWriter) inline(depth int) {
	more := w.some(3, func() { w.inline(depth - 1) })
	switch k := w.IntN(20); {
	case k < 7 || depth == 0:
		w.text()
	case k < 9:
		w.element(w.one("br", "img", "wbr"))
	case k < 14:
		w.element(w.one("i", "b", "em", "strong", "sup", "sub", "u", "small", "big", "s", "strike", "tt", "font", "code", "span", "q", "cite", "abbr",
			"label", "ins", "del", "kbd", "bdo", "ruby", "o:p"), more)
	case k == 14 && w.noA == 0:
		w.noA++
		w.element("a", more)
		w.noA--
	case k == 15:
		w.element(w.one("object", "applet", "audio", "video", "canvas", "noscript", "button"), more)
	case k == 16:
		w.element(w.one("iframe", "script", "style", "textarea", "noembed", "progress"))
	case k == 17:
		w.element("select", w.some(2, func() { w.element("option") }))
	case k == 18:
		w.element("svg", w.some(2, func() {
			w.element(w.one("g", "a", "text", "title", "desc"), w.some(1, w.text))
			w.element(w.one("path", "script", "use"))
			w.element("foreignObject", more)
		}))
	default:
		w.element("math", w.some(2, func() {
			w.element("mrow", func() { w.element(w.one("mi", "mo", "mtext"), w.some(1, w.text)); w.element("mspace") })
		}))
	}
}

func (w *xhtmlWriter) block(depth int) {
	words := w.some(3, func() { w.inline(3) })
	more := words
	if depth > 0 && w.IntN(3) > 0 {
		more = w.some(3, func() { w.block(depth - 1) })
	}
	switch w.IntN(9) {
	case 0, 1, 2:
		w.element(w.one("p", "p", "p", "h1", "h2", "h6", "pre", "address"), words)
	case 3, 4:
		w.element(w.one("div", "div", "blockquote", "section", "article", "aside", "header", "footer", "nav", "center", "figure", "form", "fieldset", "details"), more)
	case 5:
		w.element("hr")
	case 6:
		w.element(w.one("ul", "ol"), w.some(3, func() { w.element("li", more) }))
	case 7:
		w.element("dl", w.some(2, func() { w.element("dt", words); w.element("dd", more) }))
	case 8:
		row := func() { w.element("tr", w.some(3, func() { w.element(w.one("td", "td", "th"), more) })) }
		w.element("table", w.some(1, func() { w.element("caption", words) }), w.some(1, func() { w.element("colgroup", w.some(2, func() { w.element("col") })) }),
			w.some(1, func() { w.element("thead", row) }), w.some(2, func() { w.element("tbody", w.some(2, row)) }))
	}
}

func (w *xhtmlWriter) chapter() string {
	w.Reset()
	w.WriteString(`<?xml version="1.0" encoding="utf-8"?><!DOCTYPE html><html xmlns="` + NSXHTML + `" xmlns:o="urn:schemas-microsoft-com:office:office">`)
	w.element("head", w.some(2, func() { w.element(w.one("title", "style", "script", "meta", "link")) }))
	w.element("body", func() {
		w.block(3)
		w.block(3)
		w.element("p", w.text)
	})
	w.WriteString("</html>")
	return w.String()
}

// whereTextIs lists the words of a chapter that is read as XML, each with the
// elements that it is in. The elements that go leave no trace.
func whereTextIs(t *testing.T, chapter []byte) []string {
	t.Helper()
	gone := []string{"object", "applet", "audio", "video", "canvas", "noscript", "button", "form"}
	var out, in []string
	d := xml.NewDecoder(bytes.NewReader(chapter))
	for {
		tok, err := d.Token()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatalf("%v in %s", err, chapter)
		}
		switch tok := tok.(type) {
		case xml.StartElement:
			name := tok.Name.Local
			for _, a := range tok.Attr {
				if a.Value == "koboSpan" || a.Value == "book-columns" || a.Value == "book-inner" {
					name = "" // kepubify's own
				}
			}
			if slices.Contains(gone, name) {
				name = ""
			}
			in = append(in, name)
		case xml.EndElement:
			in = in[:len(in)-1]
		case xml.CharData:
			if slices.Contains(in, "style") { // kepubify adds one
				continue
			}
			for _, word := range strings.Fields(string(tok)) {
				out = append(out, strings.Join(slices.DeleteFunc(slices.Clone(in), func(s string) bool { return s == "" }), " ")+": "+word)
			}
		}
	}
}

// TestXHTML: a chapter is XHTML, but is read the way HTML is, because many are
// not correct. A correct one keeps every word, inside the elements that it was
// in: one that is empty holds nothing of what follows it.
func TestXHTML(t *testing.T) {
	w := &xhtmlWriter{Rand: rand.New(rand.NewPCG(1, 2))}
	for i := range 3000 {
		w.words = 0
		chapter := w.chapter()
		want := whereTextIs(t, []byte(chapter))
		d, _, err := SanitizeDoc("OEBPS/ch1.xhtml", []byte(chapter), nil)
		if err != nil {
			t.Fatalf("%v: %s", err, chapter)
		}
		var k bytes.Buffer
		if err := kepub.NewConverter().TransformContent(&k, bytes.NewReader(d.Bytes)); err != nil {
			t.Fatal(err)
		}
		for what, got := range map[string][]string{"": whereTextIs(t, d.Bytes), " as a KEPUB": whereTextIs(t, k.Bytes())} {
			if !slices.Equal(got, want) {
				k := 0
				for k < min(len(got), len(want)) && got[k] == want[k] {
					k++
				}
				t.Fatalf("chapter %d changed%s: want %q, got %q\n%s\nbecame\n%s", i, what, append(want, "the end")[k], append(got, "the end")[k], chapter, d.Bytes)
			}
		}
	}
}

// TestFallback: what is there for readers that cannot show something stays.
// What only such a reader would not show either goes.
func TestFallback(t *testing.T) {
	d := checkChapter(t, `<html><head><noscript><link rel="stylesheet" href="a.css"/></noscript></head><body>`+
		`<object data="a.swf"><param name="a" value="b"/><embed src="a.swf"/><img src="a.png"/></object>`+
		`<p>One<template/><template><b>no</b></template><select><option>no</option></select><textarea>no</textarea></p>`+
		`<video src="a.mp4"><source src="b.mp4"/><p>A film: <a href="https://example.com/">see it here</a>.</p></video>`+
		`<noscript><p onclick="no()">Two</p></noscript><button type="submit">Answers</button></body></html>`)
	if want := []string{"One", "A film: see it here.", "Two", "Answers"}; !slices.Equal(d.Paragraphs, want) {
		t.Errorf("the text is %q, want %q", d.Paragraphs, want)
	}
	if len(d.Images) != 1 || len(d.Styles) != 1 {
		t.Errorf("pictures: %q, stylesheets: %q, want one of each: %s", d.Images, d.Styles, d.Bytes)
	}
}

// TestLineBreaks: XHTML can write a line break as <br></br>, and it is one.
func TestLineBreaks(t *testing.T) {
	for in, want := range map[string]int{
		"a<br/>b": 1, "a<br></br>b": 1, "a<br>b": 1, "a</br>b": 1, "a<br/><br/>b": 2, "a<br></br><br></br>b": 2, "a<br><br></br>b": 2, "a<br/>b</br>c": 2,
	} {
		d := checkChapter(t, "<html><body><p>"+in+"</p></body></html>")
		if n := bytes.Count(d.Bytes, []byte("<br/>")); n != want {
			t.Errorf("%s: %d line breaks, want %d: %s", in, n, want, d.Bytes)
		}
	}
}
