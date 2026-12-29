package epub

import (
	"bytes"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/JonathanJiWu/ebook_sync/internal/model"
)

const threeChapters = `<item id="a" href="a.xhtml" media-type="application/xhtml+xml"/><item id="b" href="t/b%20c.xhtml" media-type="application/xhtml+xml"/><item id="p" href="p.png" media-type="image/png"/>` +
	`<item id="n" href="t/n.ncx" media-type="application/x-dtbncx+xml"/><item id="x" href="x.xhtml" media-type="application/xhtml+xml"/>`

// tocOf returns the table of contents of a book whose contents list is ncx,
// one line for each entry: its label, where it leads and what is below it. In
// the book are a.xhtml, "t/b c.xhtml" and a picture that is a page of its own,
// and outside its reading order x.xhtml.
func tocOf(t *testing.T, ncx string) (b *Book, toc string) {
	t.Helper()
	b, _ = finish(t, bookOf(t, opfOf("", threeChapters, `<itemref idref="a"/><itemref idref="b"/><itemref idref="p"/>`), map[string]string{
		"a.xhtml": `<html><body><h1 id="top">A</h1><p>x</p><p id="caf&#233;">y</p></body></html>`, "t/b c.xhtml": `<html><body><h1>B</h1><a name="s&quot;1"></a></body></html>`,
		"x.xhtml": onePage, "p.png": pngOf(t, 10, 10), "t/n.ncx": ncx,
	}), true)
	data := b.Files.Get(b.Pkg.ItemByID(b.Pkg.Spine.Get("toc")).Path)
	if err := CheckXML(bytes.NewReader(data)); err != nil {
		t.Fatalf("%v: %s", err, data)
	}
	doc, err := ParseXML(data)
	if err != nil {
		t.Fatal(err)
	}
	var show func(n *XNode, indent string)
	show = func(n *XNode, indent string) {
		for _, c := range n.Elements() {
			switch {
			case c.Is("", "navPoint"), c.Is("", "pageTarget"), c.Is("", "navMap"), c.Is("", "pageList"):
			default:
				continue
			}
			if label := c.Elements(); c.Local == "navPoint" || c.Local == "pageTarget" {
				toc += indent + label[0].Text() + " > " + label[1].Get("src") + "\n"
			} else if c.Local == "pageList" {
				toc += "pages\n"
			}
			if c.Local == "navPoint" {
				show(c, indent+" ")
			} else {
				show(c, indent)
			}
		}
	}
	show(doc.Elements()[0], "")
	return b, toc
}

func ncxOf(entries string) string {
	return `<?xml version="1.0" encoding="UTF-8"?><ncx xmlns="http://www.daisy.org/z3986/2005/ncx/" version="2005-1"><head><meta name="dtb:uid" content="other"/></head>` +
		`<docTitle><text>T</text></docTitle><navMap>` + entries + `</navMap></ncx>`
}

func navPoint(label, src, below string) string {
	return `<navPoint id="i" playOrder="1"><navLabel><text>` + label + `</text></navLabel><content src="` + src + `"/>` + below + `</navPoint>`
}

// The reader opens a book with its list of contents. It is written anew, so
// that nothing odd in it gets through, and leads only to what is there.
func TestContents(t *testing.T) {
	first := navPoint("One", "../a.xhtml", "")
	lol := `<!DOCTYPE ncx [<!ENTITY a "lollollol"><!ENTITY b "&a;&a;&a;&a;&a;&a;"><!ENTITY e SYSTEM "http://evil.example/x">]>`
	for name, c := range map[string]struct{ ncx, want string }{
		"as it should be":           {ncxOf(first + navPoint("Two", "b%20c.xhtml", navPoint("Three", "../a.xhtml#top", ""))), "One > a.xhtml\nTwo > t/b%20c.xhtml\n Three > a.xhtml\n"},
		"odd white space":           {ncxOf(navPoint("\n  One\n  half ", " ../a.xhtml ", "")), "One half > a.xhtml\n"},
		"entities of its own":       {strings.Replace(ncxOf(navPoint("x&b;&e;", "../a.xhtml", "")), "<ncx", lol+"<ncx", 1), "x&b;&e; > a.xhtml\n"},
		"a bare ampersand":          {ncxOf(navPoint("Tom & Jerry&nbsp;1", "../a.xhtml", "")), "Tom & Jerry 1 > a.xhtml\n"},
		"not closed":                {strings.ReplaceAll(ncxOf(first), "</navPoint>", ""), "One > a.xhtml\n"},
		"text after":                {ncxOf(first) + "garbage", "One > a.xhtml\n"},
		"a file that is not there":  {ncxOf(first + navPoint("Gone", "../gone.xhtml", "")), "One > a.xhtml\n"},
		"on the internet":           {ncxOf(first + navPoint("Evil", "http://evil.example/", "") + navPoint("Evil", "javascript:alert(1)", "") + navPoint("Evil", "", "")), "One > a.xhtml\n"},
		"outside the reading order": {ncxOf(first + navPoint("Notes", "../x.xhtml", "") + navPoint("Package", "../content.opf", "")), "One > a.xhtml\n"},
		"a part without a page":     {ncxOf(navPoint("Part 1", "../gone.xhtml", navPoint("One", "../a.xhtml#top", ""))), "Part 1 > a.xhtml\n One > a.xhtml\n"},
		"a part without a name":     {ncxOf(navPoint(" ", "../a.xhtml", first) + navPoint("Two", "b%20c.xhtml", "")), "One > a.xhtml\nTwo > t/b%20c.xhtml\n"},
		"a place that is not there": {ncxOf(navPoint("One", "../a.xhtml#nowhere", "") + navPoint("Two", "../a.xhtml#caf%C3%A9", "") + navPoint("Three", "b%20c.xhtml#s%221", "")), "One > a.xhtml\nTwo > a.xhtml#caf%C3%A9\nThree > t/b%20c.xhtml#s%221\n"},
		"other letter case":         {ncxOf(navPoint("One", "../A.XHTML", "")), "One > a.xhtml\n"},
		"a picture":                 {ncxOf(navPoint("Map", "../p.png", "")), "Map > ebsync-page-p.xhtml\n"},
		"pages": {strings.Replace(ncxOf(first), "</navMap>", `</navMap><pageList><navLabel><text>Pages</text></navLabel><pageTarget type="normal" value="1"><navLabel><text>1</text></navLabel><content src="../a.xhtml#top"/></pageTarget>`+
			`<pageTarget><navLabel><text>2</text></navLabel><content src="gone.xhtml"/></pageTarget></pageList>`, 1), "One > a.xhtml\npages\n1 > a.xhtml#top\n"},
		"a prefix, not declared":      {strings.NewReplacer("<?", "<?", "</", "</ncx:", "<", "<ncx:").Replace(strings.Replace(ncxOf(first), ` xmlns="http://www.daisy.org/z3986/2005/ncx/"`, "", 1)), "One > a.xhtml\n"},
		"invisible characters":        {ncxOf(navPoint("می\u200cخواهم Ka\u00adpi\u200btel\ufeff 1", "../a.xhtml", "")), "می\u200cخواهم Kapitel 1 > a.xhtml\n"},
		"nothing in it":               {ncxOf(""), "A > a.xhtml\nB > t/b%20c.xhtml\n"},
		"no XML at all":               {"not found", "A > a.xhtml\nB > t/b%20c.xhtml\n"},
		"nothing that leads anywhere": {ncxOf(navPoint("Gone", "gone.xhtml", "")), "A > a.xhtml\nB > t/b%20c.xhtml\n"},
	} {
		t.Run(name, func(t *testing.T) {
			if b, toc := tocOf(t, c.ncx); toc != c.want {
				t.Errorf("read as\n%swant\n%s%s", toc, c.want, b.Files.Get("toc.ncx"))
			}
		})
	}
}

// Whatever a book names as its list of contents, no chapter and no picture is
// written over.
func TestContentsOverChapter(t *testing.T) {
	const chapter = `<html><body><h1>A</h1><p>The words of A.</p></body></html>`
	pic := pngOf(t, 10, 10)
	for name, c := range map[string]struct{ kind, toc string }{
		"the chapter itself":       {"application/xhtml+xml", "a"},
		"a picture":                {"application/xhtml+xml", "p"},
		"a chapter, called a list": {"application/x-dtbncx+xml", "a"},
		"the same, not named":      {"application/x-dtbncx+xml", ""},
		"nothing":                  {"application/xhtml+xml", "gone"},
	} {
		opf := opfOf("", `<item id="a" href="a.xhtml" media-type="`+c.kind+`"/><item id="b" href="b.xhtml" media-type="application/xhtml+xml"/><item id="p" href="p.png" media-type="image/png"/>`, `<itemref idref="a"/><itemref idref="b"/>`)
		b, pkg := finish(t, bookOf(t, strings.Replace(opf, "<spine", `<spine toc="`+c.toc+`"`, 1), map[string]string{"a.xhtml": chapter, "b.xhtml": `<html><body><h1>B</h1><img src="p.png"/></body></html>`, "p.png": pic}), true)
		spine := pkg.SpineItems()
		if len(spine) != 2 || !strings.Contains(string(b.Files.Get(spine[0].Path)), "The words of A.") {
			t.Errorf("%s: the chapter is gone: %s", name, b.Files.Get("a.xhtml"))
		}
		if string(b.Files.Get("p.png")) != pic {
			t.Errorf("%s: the picture is gone", name)
		}
		list := pkg.ItemByID(pkg.Spine.Get("toc"))
		if list == nil || list.MediaType != "application/x-dtbncx+xml" || strings.Count(string(b.Files.Get(list.Path)), "<navPoint") != 2 {
			t.Errorf("%s: the list of contents is %+v", name, list)
		}
	}
}

// The list of contents of EPUB 3 is a page of the book. Not all are as strict
// as the standard.
func TestContentsOfEPUB3(t *testing.T) {
	const want = "One\n Two\n Three\nPart\n Four\n"
	for name, list := range map[string]string{
		"as it should be":    `<ol><li><a href="a.xhtml">One</a><ol><li><a href="a.xhtml#2">Two</a></li><li><a href="a.xhtml#3">Three</a></li></ol></li><li><span>Part</span><ol><li><a href="a.xhtml#4">Four</a></li></ol></li></ol>`,
		"in boxes":           `<div><div><ol><li><p><a href="a.xhtml">One</a></p><div><ol><li><b><a href="a.xhtml#2">Two</a></b></li><li><div><a href="a.xhtml#3">Three</a></div></li></ol></div></li><li><p><span>Part</span></p><section><ol><li><a href="a.xhtml#4">Four</a></li></ol></section></li></ol></div></div>`,
		"without numbers":    `<ul><li><a href="a.xhtml">One</a><ul><li><a href="a.xhtml#2">Two</a></li><li><a href="a.xhtml#3">Three</a></li></ul></li><li>Part<ul><li><a href="a.xhtml#4">Four</a></li></ul></li></ul>`,
		"a link beside it":   `<ol><li><a href="a.xhtml"></a><span>One</span><ol><li><a href="a.xhtml#2"><img src="p.png"/></a> Two</li><li><a href="a.xhtml#3"> </a><a href="a.xhtml#3">Three</a></li></ol></li><li><a>Part</a> of the book<ol><li><p>Four</p><a href="a.xhtml#4"></a></li></ol></li></ol>`,
		"a number before it": `<ol><li><span></span><a href="a.xhtml">One</a><ol><li><a href="a.xhtml#2">Two</a></li><li><a href="a.xhtml#3">Three</a></li></ol></li><li><span>Part</span><a href="a.xhtml#4"></a><ol><li><a href="a.xhtml#4">Four</a></li></ol></li></ol>`,
	} {
		b, _ := finish(t, bookOf(t, opfOf("", `<item id="a" href="a.xhtml" media-type="application/xhtml+xml"/><item id="n" href="n.xhtml" media-type="application/xhtml+xml" properties="nav"/>`, `<itemref idref="a"/>`), map[string]string{
			"a.xhtml": `<html><body><h1>A</h1><p id="2">x</p><p id="3">x</p><p id="4">x</p></body></html>`,
			"n.xhtml": `<html><body><nav epub:type="landmarks"><ol><li><a href="a.xhtml">Start</a></li></ol></nav><nav epub:type="toc"><h2>Contents</h2>` + list + `</nav></body></html>`,
		}), true)
		doc, err := ParseXML(b.Files.Get("toc.ncx"))
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		var show func(n *XNode, indent string)
		show = func(n *XNode, indent string) {
			for _, c := range n.Elements() {
				if c.Is("", "navPoint") {
					got += indent + c.Elements()[0].Text() + "\n"
					show(c, indent+" ")
				}
			}
		}
		show(doc.Find("", "navMap"), "")
		if got != want {
			t.Errorf("%s: read as\n%swant\n%s", name, got, want)
		}
	}
}

// A Kobo keeps a highlight under the name of the page that the list of contents
// gives. It shows only highlights under a page's own name, and so not those
// under "page.xhtml#place". So a place at the top of its page is left out, and
// the list names pages as the package document does.
func TestPlacesInContents(t *testing.T) {
	for name, c := range map[string]struct {
		body string
		top  bool
	}{
		"the heading":                  {`<h1 id="x">A</h1>`, true},
		"an empty link before it":      {`<h1><a id="x"></a>A</h1>`, true},
		"an old link":                  {`<p><a name="x"></a></p><h1>A</h1>`, true},
		"the chapter around it":        {`<section id="x"><h1>A</h1></section>`, true},
		"after nothing to see":         {"<div>\n<!-- c --><p>&#160;</p><br/><span id=\"page1\"></span><h1 id=\"x\">A</h1></div>", true},
		"the picture":                  {`<p><img id="x" src="p.png"/></p><p>A</p>`, true},
		"the drawing":                  {`<svg xmlns="http://www.w3.org/2000/svg" id="x"><path d="M0 0"/></svg><p>A</p>`, true},
		"the body":                     {`x`, true},
		"after a style":                {`<style>p { color: red }</style><h1 id="x">A</h1>`, true},
		"after a word":                 {`<p>A</p><h1 id="x">B</h1>`, false},
		"after a word of its own line": {`<p>A <a id="x"></a>B</p>`, false},
		"after a picture":              {`<p><img src="p.png"/></p><h1 id="x">A</h1>`, false},
		"after a drawing":              {`<svg xmlns="http://www.w3.org/2000/svg"><path d="M0 0"/></svg><h1 id="x">A</h1>`, false},
		"after a line":                 {`<hr/><h1 id="x">A</h1>`, false},
		"after a thousand places":      {repeat(1000, func(i int) string { return `<a id="a` + strconv.Itoa(i) + `"></a>` }) + `<h1 id="x">A</h1>`, false},
	} {
		t.Run(name, func(t *testing.T) {
			body := "<body>"
			if name == "the body" {
				body = `<body id="x">`
			}
			for list, content := range map[string]string{ // of EPUB 2 and of EPUB 3
				`href="lists/n.ncx" media-type="application/x-dtbncx+xml"`:                 ncxOf(navPoint("One", "../ab.xhtml#x", navPoint("End", "../ab.xhtml#end", ""))),
				`href="lists/n.xhtml" media-type="application/xhtml+xml" properties="nav"`: `<html><body><nav epub:type="toc"><ol><li><a href="../ab.xhtml#x">One</a><ol><li><a href="../ab.xhtml#end">End</a></li></ol></li></ol></nav></body></html>`,
			} {
				name := strings.Split(list, `"`)[1]
				b, _ := finish(t, bookOf(t, opfOf("", `<item id="a" href="./t/../a%62.xhtml" media-type="application/xhtml+xml"/><item id="p" href="p.png" media-type="image/png"/><item id="n" `+list+`/>`, `<itemref idref="a"/>`), map[string]string{
					"ab.xhtml": `<html><head><title>T</title></head>` + body + c.body + `<p id="end">end</p></body></html>`, "p.png": pngOf(t, 10, 10), name: content,
				}), true)
				ncx := b.Pkg.ItemByID(b.Pkg.Spine.Get("toc"))
				want := `<content src="ab.xhtml#x"/>`
				if c.top {
					want = `<content src="ab.xhtml"/>`
				}
				got := string(b.Files.Get(ncx.Path))
				if !strings.Contains(got, want) || !strings.Contains(got, `<content src="ab.xhtml#end"/>`) {
					t.Errorf("want %s in\n%s", want, got)
				}
				if href := b.Pkg.ItemByID("a").Href; href != "ab.xhtml" {
					t.Errorf("the package document calls the page %s", href)
				}
				if dirOf(ncx.Path) != "" || b.Files.Has("lists/n.ncx") {
					t.Errorf("the list is in %s", ncx.Path)
				}
				if slices.ContainsFunc(b.Findings, func(f model.Finding) bool { return f.Code == "EPUB-029" }) {
					t.Errorf("it says that a file is left out: %+v", b.Findings)
				}
			}
		})
	}
}

// Books with more than 5,000 entries in their list of contents have made a
// Kobo Libra 2 restart.
func TestHugeContents(t *testing.T) {
	many := func(n int, below string) string {
		return repeat(n, func(i int) string { return navPoint(strconv.Itoa(i+1), "../a.xhtml", below) })
	}
	for name, c := range map[string]struct {
		entries     string
		want, first int // entries that are left, and those at the first level
	}{
		"as many as fit":           {many(MaxContents, ""), MaxContents, MaxContents},
		"chapters only":            {many(31_102, ""), 1944, 1944},
		"one part of all chapters": {navPoint("All", "../a.xhtml", many(5000, "")), 1 + 1667, 1},
		"parts with chapters":      {many(26, many(400, many(3, ""))), 26 + 1734, 26},
		"mostly upper levels":      {many(1990, many(3, "")), 1990, 1990},
		"deep":                     {strings.Repeat(`<navPoint><navLabel><text>x</text></navLabel><content src="../a.xhtml"/>`, 200) + strings.Repeat("</navPoint>", 200), 200, 1},
	} {
		t.Run(name, func(t *testing.T) {
			b, toc := tocOf(t, ncxOf(c.entries))
			lines := strings.Split(strings.TrimSuffix(toc, "\n"), "\n")
			first, deepest := 0, 0
			for _, l := range lines {
				indent := len(l) - len(strings.TrimLeft(l, " "))
				deepest = max(deepest, indent)
				if indent == 0 {
					first++
				}
			}
			if len(lines) != c.want || first != c.first || len(lines) > MaxContents || deepest >= maxContentsDepth {
				t.Errorf("%d entries, %d at the first level, %d levels; want %d and %d", len(lines), first, deepest+1, c.want, c.first)
			}
			cut := slices.ContainsFunc(b.Findings, func(f model.Finding) bool { return f.Code == "EPUB-028" && f.Severity == model.SevWarn })
			if cut != (name != "as many as fit" && name != "deep") {
				t.Errorf("the warning is there: %v", cut)
			}
		})
	}
	// The chapters that are left lie at even distances.
	_, toc := tocOf(t, ncxOf(many(5000, "")))
	if want := "1 > a.xhtml\n4 > a.xhtml\n7 > a.xhtml\n"; !strings.HasPrefix(toc, want) || !strings.Contains(toc, "\n4999 > ") {
		t.Errorf("the chapters are\n%.200s", toc)
	}
}

// What no step of the conversion has read and written again does not get to
// the Kobo, and nothing in the package document leads to it.
func TestOtherFiles(t *testing.T) {
	const page = `<html xmlns="http://www.w3.org/1999/xhtml"><body onload="alert(1)"><p>x</p></body></html>`
	bomb := `<!DOCTYPE x [<!ENTITY a "lollollol"><!ENTITY b "&a;&a;&a;&a;&a;&a;">]>`
	files := map[string]string{
		"c.xhtml": onePage, "META-INF/evil.xhtml": page, "META-INF/metadata.xml": bomb + `<x>&b;</x>`, "META-INF/signatures.xml": bomb + `<x>&b;</x>`,
		"x.xml": page, "y.php": page, "z.xht": page, "z.shtml": page, "a.smil": bomb + `<smil/>`, "l.pls": bomb + `<x/>`, "m.mp3": "ID3", "f.swf": "FWS", "p.pdf": "%PDF-1.4",
		"e.exe": "MZ", "n.epub": "PK\x03\x04", "d.dat": "?", "notes.txt": "x", "onix.xml": "<x/>",
		"META-INF/com.kobobooks.display-options.xml":    bomb + `<display_options><platform name="*"><option name="specified-fonts">true</option>&b;</platform></display_options>`,
		"META-INF/com.apple.ibooks.display-options.xml": "not found",
		"map.xml": bomb + `<page-map xmlns="http://www.idpf.org/2007/opf"><page name="1&b;" href="c.xhtml"/></page-map>`,
		"t.xpgt":  `<ade:template xmlns:ade="http://ns.adobe.com/2006/ade"><?x y?></ade:template>`,
		"t2.xpgt": "not found",
	}
	items := pageItem
	for i, l := range []string{"map.xml application/oebps-page-map+xml", "t.xpgt application/vnd.adobe-page-template+xml", "t2.xpgt application/vnd.adobe-page-template+xml",
		"a.smil application/smil+xml", "l.pls application/pls+xml", "x.xml application/xml", "z.xht application/x-dtbook+xml", "m.mp3 audio/mpeg", "f.swf application/x-shockwave-flash", "d.dat application/octet-stream"} {
		name, mt, _ := strings.Cut(l, " ")
		items += fmt.Sprintf(`<item id="i%d" href="%s" media-type="%s"/>`, i, name, mt)
	}
	opf := opfOf(`<meta refines="#i3" property="media:duration">1</meta><meta refines="#uid" property="identifier-type">x</meta><link rel="record" href="onix.xml"/><link rel="record" href="http://evil.example/onix"/>`,
		strings.Replace(items, `id="c"`, `id="c" media-overlay="i3" fallback="i5"`, 1), pageRef)
	opf = strings.Replace(opf, "<spine>", `<spine page-map="i0">`, 1)
	opf = strings.Replace(opf, "</package>", `<guide><reference type="text" href="c.xhtml#x"/><reference type="toc" href="gone.xhtml"/><reference type="notes" href="javascript:alert(1)"/><reference type="x" href="http://evil.example/"/></guide><bindings><mediaType handler="c" media-type="x/y"/></bindings></package>`, 1)
	b, pkg := finish(t, bookOf(t, opf, files), true)
	var left []string
	for _, name := range b.Files.Order {
		if name == "mimetype" || name == "content.opf" {
			continue
		}
		left = append(left, name)
		if s := string(b.Files.Get(name)); strings.Contains(s, "ENTITY") || strings.Contains(s, "alert(") || strings.Contains(s, "<?x y") {
			t.Errorf("%s is as it was: %s", name, s)
		}
	}
	slices.Sort(left)
	if want := []string{"META-INF/com.kobobooks.display-options.xml", "META-INF/container.xml", "c.xhtml", "map.xml", "t.xpgt", "toc.ncx"}; !slices.Equal(left, want) {
		t.Errorf("the files are %q, want %q", left, want)
	}
	if s := string(b.Files.Get("META-INF/com.kobobooks.display-options.xml")); !strings.Contains(s, `<option name="specified-fonts">true</option>`) {
		t.Errorf("the display options are %s", s)
	}
	for _, it := range pkg.Items() {
		if !b.Files.Has(it.Path) {
			t.Errorf("%s is still listed", it.Path)
		}
	}
	s := string(b.Pkg.Doc.Bytes())
	for _, gone := range []string{"media-overlay", "fallback", "media:duration", "onix", "gone.xhtml", "alert", "evil", "bindings"} {
		if strings.Contains(s, gone) {
			t.Errorf("%q is still there: %s", gone, s)
		}
	}
	for _, there := range []string{`page-map="i0"`, `<reference type="text" href="c.xhtml#x"/>`, "identifier-type"} {
		if !strings.Contains(s, there) {
			t.Errorf("%q is gone: %s", there, s)
		}
	}
	if !slices.ContainsFunc(b.Findings, func(f model.Finding) bool { return f.Code == "EPUB-029" }) {
		t.Errorf("nothing says that files were left out: %+v", b.Findings)
	}
}
