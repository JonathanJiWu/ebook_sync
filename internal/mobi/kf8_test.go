package mobi

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/epub"
	"github.com/JonathanJiWu/ebook_sync/internal/model"
	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
)

// kf8 converts a test book and returns its files. Pages are
// OEBPS/text/part0001.xhtml and so on.
func kf8(t *testing.T, s testbooks.KF8Spec) *epub.Files {
	t.Helper()
	files, variant, _, err := Convert(testbooks.KF8(s))
	if err != nil {
		t.Fatal(err)
	}
	if variant != VariantKF8 {
		t.Fatalf("variant %q", variant)
	}
	return files
}

func page8(fragments ...string) testbooks.KF8Page {
	return testbooks.KF8Page{Frame: testbooks.KF8Frame("Page", ""), Fragments: fragments}
}

func kf8File(n int) string { return fmt.Sprintf("OEBPS/text/part%04d.xhtml", n) }

var insideBody = regexp.MustCompile(`(?s)<body[^>]*>(.*)</body>`)

func body(t *testing.T, files *epub.Files, name string) string {
	t.Helper()
	m := insideBody.FindSubmatch(files.Get(name))
	if m == nil {
		t.Fatalf("%s has no body: %q", name, files.Get(name))
	}
	return string(m[1])
}

func TestKF8Pieces(t *testing.T) {
	page := func(at int, frame string, fragments ...string) testbooks.KF8Page {
		return testbooks.KF8Page{Frame: frame[:at] + "|" + frame[at:], Fragments: fragments}
	}
	const frame = `<html><body class="a" aid="0"><div aid="1"></div></body></html>`
	in := strings.Index(frame, "</div>")
	for _, c := range []struct {
		name string
		page testbooks.KF8Page
		want string
	}{
		{"one piece", page(in, frame, "<p>a</p>"), `<div><p>a</p></div>`},
		{"three pieces", page(in, frame, "<p>a", "b</p>", "<p>c</p>"), `<div><p>ab</p><p>c</p></div>`},
		{"an empty piece", page(in, frame, "", "<p>c</p>"), `<div><p>c</p></div>`},
		{"no piece", page(in, frame), `<div></div>`},
		{"a place inside a tag", page(in-3, frame, "<p>a</p>"), `<div><p>a</p></div>`},
	} {
		if got := body(t, kf8(t, testbooks.KF8Spec{Title: "T", Pages: []testbooks.KF8Page{c.page, page8("<p>end</p>")}}), kf8File(1)); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}

	// number returns where a number of an entry of an index is in a record.
	patch := func(records [][]byte, label string, old, new []byte) [][]byte {
		for i, r := range records {
			if at := bytes.Index(r, []byte(label)); at >= 0 && bytes.HasPrefix(r, []byte("INDX")) {
				records[i] = append(bytes.Clone(r[:at]), bytes.Replace(r[at:], old, new, 1)...)
				return records
			}
		}
		t.Fatalf("no %s", label)
		return nil
	}
	// The third piece goes between the first two: later pieces can have an
	// earlier place.
	files := kf8(t, testbooks.KF8Spec{Title: "T", Pages: []testbooks.KF8Page{page(in, frame, "<p>a</p>", "<p>b</p>", "<p>c</p>")},
		Change: func(records [][]byte) [][]byte {
			third, second := fmt.Sprintf("%010d", in+16), fmt.Sprintf("%010d", in+8)
			return patch(records, third, []byte(third), []byte(second))
		}})
	if got, want := body(t, files, kf8File(1)), `<div><p>a</p><p>c</p><p>b</p></div>`; got != want {
		t.Errorf("pieces out of order: %q, want %q", got, want)
	}
	// And not inside a tag, here the <p> of the first piece.
	files = kf8(t, testbooks.KF8Spec{Title: "T", Pages: []testbooks.KF8Page{page(in, frame, "<p>a</p>", "<b>b</b>")},
		Change: func(records [][]byte) [][]byte {
			second, inside := fmt.Sprintf("%010d", in+8), fmt.Sprintf("%010d", in+1)
			return patch(records, second, []byte(second), []byte(inside))
		}})
	if got, want := body(t, files, kf8File(1)), `<div><p><b>b</b>a</p></div>`; got != want {
		t.Errorf("a piece inside a tag of another one: %q, want %q", got, want)
	}
	// Without an index of the pages, the text is one page.
	files = kf8(t, testbooks.KF8Spec{Title: "T", Pages: []testbooks.KF8Page{{Frame: "<html><body><p>All</p>|</body></html>"}}, Flows: []string{"p { color: red }"},
		Change: func(records [][]byte) [][]byte {
			put32(records[0], 252, 0xFFFFFFFF)
			return records
		}})
	if got := string(files.Get(kf8File(1))); got != "<html><body><p>All</p></body></html>" {
		t.Errorf("no index: %q", got)
	}
}

// TestKF8Links: a link leads to the element it means. An element without an
// ID gets one, and a place inside a text gets a mark.
func TestKF8Links(t *testing.T) {
	const intro = `<h1 id="top">One</h1>`
	// The last ID is what the first element would be called.
	second := `<p class="x">First.</p><p>Sécond line</p><table> <tr><td>cell</td></tr></table>` +
		`<p id="twice">1</p><p id="twice">2</p><p id="with space">3</p><p>fish &amp; chips</p>` +
		fmt.Sprintf(`<p id="ebsync-%x">taken</p>`, strings.Index(testbooks.KF8Frame("Page", ""), "|"))
	at := func(s string) int { return strings.Index(second, s) }
	links := []struct {
		name     string
		fragment int
		offset   int
		want     string // the file, and the text that follows
	}{
		{"an element with an ID", 0, 0, "part0001.xhtml|One"},
		{"an element without an ID", 1, 0, "part0002.xhtml|First."},
		{"a second one", 1, at("<p>S"), "part0002.xhtml|Sécond"},
		{"the same place again", 1, at("<p>S"), "part0002.xhtml|Sécond"},
		{"inside a tag", 1, at("lass="), "part0002.xhtml|First."},
		{"inside a text", 1, at("line"), "part0002.xhtml|line"},
		{"inside a letter", 1, at("cond") - 1, "part0002.xhtml|écond"},
		{"the end of an element", 1, at("</p>"), "part0002.xhtml|Sécond"},
		{"a row of a table", 1, at("<tr>"), "part0002.xhtml|cell"},
		{"a space in a table", 1, at(" <tr>"), "part0002.xhtml|cell"},
		{"an ID that is there twice", 1, at(`<p id="twice">2`), "part0002.xhtml|2"},
		{"an ID with a space", 1, at(`<p id="with`), "part0002.xhtml|3"},
		{"inside an entity", 1, at("mp;"), "part0002.xhtml|&amp; chips"},
		{"the second piece of a page", 2, 0, "part0002.xhtml|Later."},
		{"beyond a piece", 1, 100000, ""},
		{"a piece that is not there", 77, 0, ""},
	}
	var page strings.Builder
	for i, l := range links {
		fmt.Fprintf(&page, `<p><a class="l%d" href="%s">x</a></p>`, i, testbooks.KindlePos(l.fragment, l.offset))
	}
	files := kf8(t, testbooks.KF8Spec{Title: "T", Pages: []testbooks.KF8Page{page8(intro), page8(second, `<p>Later.</p>`), page8(page.String())}})
	from := body(t, files, kf8File(3))
	for i, l := range links {
		m := regexp.MustCompile(fmt.Sprintf(`<a class="l%d"( href="([^"]*)")?>`, i)).FindStringSubmatch(from)
		if m == nil {
			t.Fatalf("%s: the link is gone", l.name)
		}
		if l.want == "" {
			if m[2] != "" {
				t.Errorf("%s: leads to %q", l.name, m[2])
			}
			continue
		}
		file, id, _ := strings.Cut(m[2], "#")
		wantFile, wantText, _ := strings.Cut(l.want, "|")
		to := string(files.Get(path.Join("OEBPS/text", file)))
		if n := strings.Count(to, ` id="`+id+`"`); file != wantFile || n != 1 || strings.Contains(id, " ") {
			t.Errorf("%s: %q, which is there %d times", l.name, m[2], n)
			continue
		}
		_, rest, _ := strings.Cut(to, ` id="`+id+`"`)
		_, rest, _ = strings.Cut(rest, ">")
		if text := tagRE.ReplaceAllString(rest, ""); !strings.HasPrefix(text, wantText) {
			t.Errorf("%s: leads to %.30q, want %q", l.name, text, wantText)
		}
	}
	if p := body(t, files, kf8File(2)); !strings.Contains(p, "<table> <tr id=") {
		t.Errorf("a mark in a table, where none may be: %s", p)
	}
}

func TestMarkup(t *testing.T) {
	for _, c := range [][2]string{
		{`<?xml version="1.0"?><!DOCTYPE html><p>a</p>`, `other <?xml version="1.0"?>|other <!DOCTYPE html>|start <p>|text a|end </p>`},
		{`<P title="a > b" id='c>'>x<br/>y`, `start <P title="a > b" id='c>'>|text x|start <br/>|text y`},
		{`<p title="never closed>x</p>`, `start <p title="never closed>|text x|end </p>`},
		{`<p title=it's>x</p>`, `start <p title=it's>|text x|end </p>`},
		{`1 < 2 <!-- <p> --> <![CDATA[<p>]]>`, `text 1 < 2 |other <!-- <p> -->|text  |other <![CDATA[<p>]]>`},
		{`<style>p > a {}<b></style >z`, `start <style>|inside p > a {}<b>|end </style >|text z`},
		{`<STYLE>p > a {}<b></STYLE>z`, `start <STYLE>|inside p > a {}<b>|end </STYLE>|text z`},
		{`<title/><b>x`, `start <title/>|start <b>|text x`},
		{`<style>no end <b>`, `start <style>|text no end |start <b>`},
		{`<!-- no end <b>x`, `other <!-- no end <b>|text x`},
		{`a<`, `text a<`},
		{`</`, `text </`},
	} {
		kinds := map[pieceKind]string{pieceText: "text", pieceStart: "start", pieceEnd: "end", pieceInside: "inside", pieceOther: "other"}
		var got []string
		for m := (&markup{page: []byte(c[0])}); m.next(); {
			got = append(got, kinds[m.kind]+" "+string(m.piece))
		}
		if strings.Join(got, "|") != c[1] {
			t.Errorf("%s:\n got %s\nwant %s", c[0], strings.Join(got, "|"), c[1])
		}
	}
}

// TestMarkTextOnly: a link can lead to an element that holds text only. Its
// text stays as it is, wherever it ends.
func TestMarkTextOnly(t *testing.T) {
	for _, c := range []struct {
		page   string
		places []string // what stands at each place
		want   string
	}{
		{`<style>p > a {}<b></style>x`, []string{"<style", "x"}, `<style id="ebsync-0">p > a {}<b></style><a id="ebsync-1a"></a>x`},
		{`<title>1 <b> 2</title>x`, []string{"<title", "<b>"}, `<title id="ebsync-0">1 <b> 2</title><a id="ebsync-9"></a>x`},
		{`<STYLE id="a b">q</STYLE>`, []string{"<STYLE"}, `<STYLE id="ebsync-0">q</STYLE>`},
		{`<style>p`, []string{"<style"}, `<style id="ebsync-0">p`},
		{`<script>`, []string{"<script"}, `<script id="ebsync-0">`},
	} {
		var places []int
		for _, s := range c.places {
			places = append(places, strings.Index(c.page, s))
		}
		if got, _ := mark([]byte(c.page), places); string(got) != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.page, got, c.want)
		}
	}
}

// TestKF8LinksToTheEnd: a new chapter begins on a new page, but the place that
// links to it mean can be left behind, at the end of the page before. calibre
// makes such files.
func TestKF8LinksToTheEnd(t *testing.T) {
	const one = `<p>Last words.</p><p>&#160;<a id="two"></a> </p><div><br/><hr/></div>`
	const two = `<p>More.</p><a id="picture"></a><img alt="" src="kindle:embed:0001?mime=image/jpeg"/><a id="three"></a>`
	const three = `<p>The end.</p><a id="end"></a>`
	links := []struct {
		name      string
		fragment  int
		text, tag string
		want      string
	}{
		{"the last words", 0, one, "words", "part0001.xhtml#ebsync-"},
		{"a place after them", 0, one, `<a id="two"`, "part0002.xhtml"},
		{"the last line", 0, one, "<hr/>", "part0002.xhtml"},
		{"a place before a picture", 1, two, `<a id="picture"`, "part0002.xhtml#picture"},
		{"a place after a picture", 1, two, `<a id="three"`, "part0003.xhtml"},
		{"a page with nothing that is known to show", 2, `<div class="art"></div>`, "<div", "part0003.xhtml#ebsync-"},
		{"the end of the book", 4, three, `<a id="end"`, "part0004.xhtml#end"},
	}
	var toc []testbooks.KindleEntry
	from := ""
	for i, l := range links {
		at := strings.Index(l.text, l.tag)
		from += fmt.Sprintf(`<p><a class="l%d" href="%s">x</a></p>`, i, testbooks.KindlePos(l.fragment, at))
		toc = append(toc, testbooks.KindleEntry{Label: l.name, Fragment: l.fragment, Offset: at})
	}
	files := kf8(t, testbooks.KF8Spec{Title: "T", TOC: toc, Resources: [][]byte{[]byte("\xff\xd8\xff\xe0 a picture")},
		Pages: []testbooks.KF8Page{page8(one), page8(two), page8(`<div class="art"></div>`), page8(from, three)}})
	last, nav := body(t, files, kf8File(4)), string(files.Get("OEBPS/nav.xhtml"))
	for i, l := range links {
		m := regexp.MustCompile(fmt.Sprintf(`<a class="l%d" href="([^"]*)">`, i)).FindStringSubmatch(last)
		if m == nil || m[1] != l.want && (!strings.HasSuffix(l.want, "-") || !strings.HasPrefix(m[1], l.want)) {
			t.Errorf("%s: the link leads to %q, want %q", l.name, m, l.want)
		}
		if m != nil && !strings.Contains(nav, `<a href="text/`+m[1]+`">`+l.name+`</a>`) {
			t.Errorf("%s: the list of contents leads elsewhere: %s", l.name, nav)
		}
	}
}

// TestKF8Contents: the list of contents keeps its levels, whatever a damaged
// file says about them.
func TestKF8Contents(t *testing.T) {
	list := func(entries ...testbooks.KindleEntry) string {
		files := kf8(t, testbooks.KF8Spec{Title: "T", TOC: entries, Pages: []testbooks.KF8Page{page8(`<h1 id="a">A</h1>`), page8(`<h1 id="b">B</h1><h2 id="c">C</h2>`)}})
		nav := string(files.Get("OEBPS/nav.xhtml"))
		nav = nav[strings.Index(nav, "<ol>"):strings.LastIndex(nav, "</nav>")]
		return strings.NewReplacer("\n", "", `<a href="text/`, "", `">`, " ", "</a>", "", "<li>", "(", "</li>", ")", "<ol>", "", "</ol>", "").Replace(nav)
	}
	const h2 = len(`<h1 id="b">B</h1>`)
	var five []testbooks.KF8Page
	for _, name := range []string{"A", "B", "C", "D", "E"} {
		five = append(five, page8("<h1>"+name+"</h1>"))
	}
	nav := kf8(t, testbooks.KF8Spec{Title: "T", TOC: []testbooks.KindleEntry{{Label: "Cover"}, {Label: "Start", Fragment: 1}}, Pages: five})
	if got, want := contents(t, nav), "(A – Cover=part0001:A)(B – Start=part0002:B)(C=part0003:C)(D=part0004:D)(E=part0005:E)"; got != want {
		t.Errorf("two names for five headings: %s, want %s", got, want)
	}
	five[0] = page8(`<h1 id="top">A</h1><p id="top">Text.</p>`)
	const second = `<h1 class="map">B</h1><p>Text.</p><p id='map'>Map</p>`
	five[1] = page8(second)
	nav = kf8(t, testbooks.KF8Spec{Title: "T", TOC: []testbooks.KindleEntry{{Label: "Cover"}, {Label: "Map", Fragment: 1, Offset: strings.Index(second, "<p id")}}, Pages: five})
	if got, want := contents(t, nav), "(A – Cover=part0001:A)(B=part0002:B)(Map=part0002:Map)(C=part0003:C)(D=part0004:D)(E=part0005:E)"; got != want {
		t.Errorf("a place below a heading: %s, want %s", got, want)
	}
	for _, c := range []struct {
		name    string
		entries []testbooks.KindleEntry
		want    string
	}{
		{"flat", []testbooks.KindleEntry{{Label: "A & A"}, {Label: "B", Fragment: 1}}, "(part0001.xhtml#a A &amp; A)(part0002.xhtml#b B)"},
		{"two levels", []testbooks.KindleEntry{{Label: "A"}, {Label: "B", Fragment: 1}, {Label: "C", Fragment: 1, Offset: h2, Parent: 2}},
			"(part0001.xhtml#a A)(part0002.xhtml#b B(part0002.xhtml#c C))"},
		{"an entity", []testbooks.KindleEntry{{Label: "Q&amp;A &#233;"}, {Label: "B", Fragment: 1}}, "(part0001.xhtml#a Q&amp;A é)(part0002.xhtml#b B)"},
		{"nothing", nil, "(part0001.xhtml A)(part0002.xhtml B)"},
		{"one name for all", []testbooks.KindleEntry{{Label: "Start"}}, "(part0001.xhtml#a A – Start)(part0002.xhtml B)"},
		{"a place that is not there", []testbooks.KindleEntry{{Label: "A"}, {Label: "Z", Fragment: 9}, {Label: "C", Fragment: 1, Offset: h2}}, "(part0001.xhtml#a A)(part0002.xhtml#c C)"},
	} {
		if got := list(c.entries...); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
	// Entries that belong to each other, or to themselves, or to one that is
	// left out, or are nested far too deep, end up somewhere in the list.
	var entries []tocEntry
	for i, parent := range []int{1, 0, 2, 9, -1, 4, 2} {
		entries = append(entries, tocEntry{label: fmt.Sprint(i), target: "x", parent: parent})
	}
	entries[2].target = "" // this one leads nowhere
	var show func(list []epub.TOCEntry) string
	show = func(list []epub.TOCEntry) string {
		s := ""
		for _, e := range list {
			s += "(" + e.Label + show(e.Children) + ")"
		}
		return s
	}
	if got, want := show(nest(entries)), "(0(1))(3)(4(5))(6)"; got != want {
		t.Errorf("loops: %s, want %s", got, want)
	}
	entries = nil
	for i := range 40 {
		entries = append(entries, tocEntry{label: "x", target: "x", parent: i - 1})
	}
	got := show(nest(entries))
	if n := strings.Count(got, "x"); n != 40 || strings.Contains(got, strings.Repeat("(x", maxLevels+1)) {
		t.Errorf("40 levels: %d entries, %s", n, got)
	}
}

func TestKF8Resources(t *testing.T) {
	jpg := []byte("\xff\xd8\xff\xe0 a picture")
	font := append([]byte{0, 1, 0, 0}, bytes.Repeat([]byte("true type "), 300)...)
	drawing := `<?xml version="1.0"?><!DOCTYPE svg><svg viewBox="0 0 1 1"><image xlink:href="` + testbooks.KindleEmbed(1) + `?mime=image/jpeg"/></svg>`
	head := `<link rel="stylesheet" type="text/css" href="` + testbooks.KindleFlow(1, "text/css") + `"/>`
	img := func(src string) string { return `<img alt="x" src="` + src + `"/>` }
	files := kf8(t, testbooks.KF8Spec{Title: "T", CoverIdx: 1,
		Flows: []string{"@font-face { src: url(" + testbooks.KindleEmbed(3) + ") } b { background: url('" + testbooks.KindleEmbed(1) + "?mime=image/jpg') }", drawing,
			`i { background: url("data:image/svg+xml,<svg xmlns='http://www.w3.org/2000/svg'></svg>"), url(` + testbooks.KindleEmbed(9) + `) }`},
		Resources: [][]byte{jpg, []byte("RESC, not a picture"), testbooks.KindleFont(font), []byte("FONT, damaged")},
		Pages: []testbooks.KF8Page{{Frame: testbooks.KF8Frame("Page", head), Fragments: []string{
			img(testbooks.KindleEmbed(1)+"?mime=image/jpeg") + img(testbooks.KindleFlow(2, "image/svg+xml")) + img(testbooks.KindleEmbed(2)) + img(testbooks.KindleEmbed(9)) + img(testbooks.KindleFlow(7, "image/svg+xml")) +
				`<a class="b" href="` + testbooks.KindleFlow(2, "image/svg+xml") + `">the drawing</a>`}}}})
	page := string(files.Get(kf8File(1)))
	for _, want := range []string{
		`<link rel="stylesheet" type="text/css" href="../styles/flow0001.css"/>`,
		`<img alt="x" src="../images/00001.jpg"/><svg viewBox="0 0 1 1"><image xlink:href="../images/00001.jpg"/></svg><img alt="x"/><img alt="x"/><img alt="x"/><a class="b">the drawing</a>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page has no %s: %s", want, page)
		}
	}
	if strings.Contains(page, "kindle:") || strings.Contains(page, "aid=") {
		t.Errorf("marks of the Kindle file are left: %s", page)
	}
	if got, want := string(files.Get("OEBPS/styles/flow0001.css")), "@font-face { src: url(../fonts/00003.ttf) } b { background: url('../images/00001.jpg') }"; got != want {
		t.Errorf("stylesheet: %s, want %s", got, want)
	}
	if got := string(files.Get("OEBPS/styles/flow0003.css")); !strings.Contains(got, "data:image/svg+xml,<svg") || strings.Contains(got, "kindle:") {
		t.Errorf("a stylesheet with a drawing in it: %q", got)
	}
	if !bytes.Equal(files.Get("OEBPS/fonts/00003.ttf"), font) {
		t.Errorf("the font was not unpacked; files %v", files.Order)
	}
	opf := string(files.Get("OEBPS/content.opf"))
	for _, want := range []string{`href="styles/flow0001.css" media-type="text/css"`, `href="fonts/00003.ttf" media-type="font/ttf"`, `href="images/00001.jpg" media-type="image/jpeg" properties="cover-image"`} {
		if !strings.Contains(opf, want) {
			t.Errorf("the package does not list %s: %s", want, opf)
		}
	}
	if _, err := epub.OpenFiles(files); err != nil {
		t.Error(err)
	}
	if strings.Contains(opf, "rtl") || strings.Contains(opf, "pre-paginated") {
		t.Errorf("package: %s", opf)
	}
	opf = string(kf8(t, testbooks.KF8Spec{Title: "T", RightToLeft: true, FixedLayout: true, Pages: []testbooks.KF8Page{page8("<p>x</p>")}}).Get("OEBPS/content.opf"))
	for _, want := range []string{`<spine toc="ncx" page-progression-direction="rtl">`, `<meta property="rendition:layout">pre-paginated</meta>`} {
		if !strings.Contains(opf, want) {
			t.Errorf("the package has no %s: %s", want, opf)
		}
	}
}

// TestHybrid: a file can hold a book twice. The KF8 one is the better one, but
// if it is damaged, the older one is there.
func TestHybrid(t *testing.T) {
	jpg := []byte("\xff\xd8\xff\xe0 a picture")
	font := []byte("OTTO a font")
	old := testbooks.MOBISpec{Title: "Older", Author: "Ada", CoverIdx: 1, HTML: `<h1>Older</h1><p>The older one.</p><p><img recindex="00001"/></p>`}
	newer := testbooks.KF8Spec{Title: "Newer", Author: "Ada", CoverIdx: 1, RightToLeft: true, Resources: [][]byte{jpg, testbooks.KindleFont(font)},
		Flows: []string{"@font-face { src: url(" + testbooks.KindleEmbed(2) + ") }"}, TOC: []testbooks.KindleEntry{{Label: "One"}, {Label: "Two", Fragment: 1}},
		Pages: []testbooks.KF8Page{page8(`<h1 id="one">One</h1><p>The newer one.</p>`), page8(`<h1 id="two">Two</h1><img src="` + testbooks.KindleEmbed(1) + `?mime=image/jpeg"/>`)}}
	files, variant, findings, err := Convert(testbooks.Hybrid(old, newer))
	if err != nil || variant != VariantHybrid || len(findings) > 0 {
		t.Fatalf("variant %q, findings %v, %v", variant, findings, err)
	}
	opf, page := string(files.Get("OEBPS/content.opf")), string(files.Get(kf8File(2)))
	if !strings.Contains(opf, "<dc:title>Newer</dc:title>") || !strings.Contains(opf, `page-progression-direction="rtl"`) || !strings.Contains(opf, `href="images/00001.jpg" media-type="image/jpeg" properties="cover-image"`) {
		t.Errorf("package: %s", opf)
	}
	if !strings.Contains(page, `<img src="../images/00001.jpg"/>`) || !bytes.Equal(files.Get("OEBPS/images/00001.jpg"), jpg) {
		t.Errorf("the page has no picture: %s", page)
	}
	if css := string(files.Get("OEBPS/styles/flow0001.css")); css != "@font-face { src: url(../fonts/00002.otf) }" || !bytes.Equal(files.Get("OEBPS/fonts/00002.otf"), font) {
		t.Errorf("the font is missing: %s", css)
	}
	if nav := string(files.Get("OEBPS/nav.xhtml")); !strings.Contains(nav, `<a href="text/part0002.xhtml#two">Two</a>`) {
		t.Errorf("contents: %s", nav)
	}

	for name, change := range map[string]func(r [][]byte){
		"a damaged table":       func(r [][]byte) { put32(r[0], 252, 0xFFFFFFF0) },
		"copy protection":       func(r [][]byte) { put16(r[0], 12, 2) },
		"an older one":          func(r [][]byte) { put32(r[0], 36, 6) },
		"no text":               func(r [][]byte) { put16(r[0], 8, 0) },
		"nothing of a KF8 book": func(r [][]byte) { clear(r[0]) },
		"far too long":          func(r [][]byte) { put32(r[0], 4, 1<<30) },
	} {
		newer.Change = func(r [][]byte) [][]byte { change(r); return r }
		files, variant, findings, err := Convert(testbooks.Hybrid(old, newer))
		if err != nil || variant != VariantHybrid || len(findings) != 1 || findings[0].Code != "MOBI-010" {
			t.Errorf("%s: variant %q, findings %v, %v", name, variant, findings, err)
			continue
		}
		if page := string(files.Get("OEBPS/text/ch001.xhtml")); !strings.Contains(page, "The older one.") || !strings.Contains(page, `<img src="../images/00001.jpg"/>`) || files.Has(kf8File(1)) {
			t.Errorf("%s: %s", name, page)
		}
	}
}

// TestKF8Table: bits that are all set mean that the length of a list, in
// bytes, comes first.
func TestKF8Table(t *testing.T) {
	about := make([]byte, 192)
	copy(about, "INDX")
	put32(about, 4, 192)
	put32(about, 24, 1)
	about = append(about, "TAGX\x00\x00\x00\x18\x00\x00\x00\x01"...)
	about = append(about, 1, 1, 0x03, 0, 6, 2, 0x0C, 0, 0, 0, 0, 1)
	entries := make([]byte, 192)
	copy(entries, "INDX")
	put32(entries, 4, 192)
	put32(entries, 24, 1)
	// The name "A", bits 3 and 1: three bytes of tag 1, then one pair of tag 6.
	entry := []byte{1, 'A', 0x03 | 1<<2, 0x83, 0x85, 0x01, 0x80, 0x87, 0x88}
	put32(entries, 20, uint32(192+len(entry)))
	entries = append(append(entries, entry...), "IDXT\x00\xC0"...)
	p := &pdb{}
	p.data = append(append([]byte{}, about...), entries...)
	p.offsets = []int{0, len(about)}
	table, err := p.table(0)
	if err != nil {
		t.Fatal(err)
	}
	got := ""
	err = table.each(func(name []byte, numbers map[int][]int) error {
		got += fmt.Sprintf("%s %v;", name, numbers)
		return nil
	})
	if want := "A map[1:[5 128] 6:[7 8]];"; got != want || err != nil {
		t.Errorf("table: %s, want %s (%v)", got, want, err)
	}
	// Texts are in records of their own; the upper half of a place is the
	// record.
	table.texts = [][]byte{[]byte("\x83one\x83two"), []byte("\x85three\x89cut")}
	for at, want := range map[int]string{0: "one", 4: "two", 0x10000: "three", 0x10006: "cut", 0x10090: "", 0x20000: ""} {
		if got := string(table.text(at)); got != want {
			t.Errorf("text at %x: %q, want %q", at, got, want)
		}
	}
}

// TestHostileKF8 is TestHostileFiles for KF8.
func TestHostileKF8(t *testing.T) {
	if testbooks.RaceDetector {
		t.Skip("the race detector is too slow for the time limits")
	}
	pages := func(n int, fragments ...string) []testbooks.KF8Page {
		var out []testbooks.KF8Page
		for range n {
			out = append(out, page8(fragments...))
		}
		return out
	}
	// all sets every number of 4 bytes in a record from off on.
	all := func(r []byte, off int, v uint32) {
		for ; off+4 <= len(r); off += 4 {
			put32(r, off, v)
		}
	}
	find := func(records [][]byte, magic string, skip int) []byte {
		for _, r := range records {
			if bytes.HasPrefix(r, []byte(magic)) {
				if skip == 0 {
					return r
				}
				skip--
			}
		}
		t.Fatalf("no %s record", magic)
		return nil
	}
	base := testbooks.KF8Spec{Title: "T", Pages: pages(3, "<p>one</p>", "<p>two</p>"), TOC: []testbooks.KindleEntry{{Label: "A"}, {Label: "B", Fragment: 2}},
		Flows: []string{"p { color: red }"}, Resources: [][]byte{[]byte("\xff\xd8\xff"), testbooks.KindleFont([]byte("OTTO"))}}
	with := func(change func(records [][]byte) [][]byte) testbooks.KF8Spec {
		s := base
		s.Change = change
		return s
	}
	inPlace := func(change func(records [][]byte)) testbooks.KF8Spec {
		return with(func(r [][]byte) [][]byte { change(r); return r })
	}
	type hostile struct {
		name string
		spec testbooks.KF8Spec
	}
	cases := []hostile{
		{"flows with impossible places", inPlace(func(r [][]byte) { all(find(r, "FDST", 0), 12, 0xFFFFFFFE) })},
		{"four billion flows", inPlace(func(r [][]byte) { put32(find(r, "FDST", 0), 8, 0xFFFFFFFF) })},
		{"four billion empty flows", inPlace(func(r [][]byte) { all(find(r, "FDST", 0), 12, 0); put32(find(r, "FDST", 0), 8, 0xFFFFFFFF) })},
		{"an index of four billion records", inPlace(func(r [][]byte) { put32(find(r, "INDX", 0), 24, 0xFFFFFFFF) })},
		{"four billion entries", inPlace(func(r [][]byte) { put32(find(r, "INDX", 1), 24, 0xFFFFFFFF) })},
		{"an index that begins far away", inPlace(func(r [][]byte) { put32(find(r, "INDX", 1), 20, 0xFFFFFFFF) })},
		{"an index with a huge header", inPlace(func(r [][]byte) { put32(find(r, "INDX", 0), 4, 0xFFFFFFFF) })},
		{"an index with no kinds of values", inPlace(func(r [][]byte) { put32(find(r, "INDX", 0), 192+4, 0) })},
		{"entries of the same bytes", inPlace(func(r [][]byte) {
			e := find(r, "INDX", 1)
			at := int(binary.BigEndian.Uint32(e[20:])) + 4
			for ; at+2 <= len(e); at += 2 {
				put16(e, at, 192)
			}
		})},
		{"texts of an index that are not there", inPlace(func(r [][]byte) { put32(find(r, "INDX", 0), 52, 0xFFFFFFFF) })},
		{"every record is the same index", inPlace(func(r [][]byte) {
			for _, off := range []int{192, 244, 248, 252} {
				put32(r[0], off, 2)
			}
		})},
		{"indexes beyond the file", inPlace(func(r [][]byte) {
			for _, off := range []int{192, 244, 248, 252} {
				put32(r[0], off, 0xFFFFFFF0)
			}
		})},
		{"numbers without an end", inPlace(func(r [][]byte) {
			e := find(r, "INDX", 1)
			for i := 192; i < int(binary.BigEndian.Uint32(e[20:])); i++ {
				e[i] &= 0x7F
			}
		})},
	}
	// The same drawing on every page, and a picture that says it is huge.
	big := `<svg>` + strings.Repeat(`<path d="M0 0"/>`, 1<<16) + `</svg>`
	cases = append(cases,
		hostile{"a drawing used 100,000 times", testbooks.KF8Spec{Title: "T", Flows: []string{big}, Pages: pages(1, strings.Repeat(`<img src="`+testbooks.KindleFlow(1, "image/svg+xml")+`"/>`, 100_000))}},
		hostile{"a drawing in itself", testbooks.KF8Spec{Title: "T", Flows: []string{`<svg><img src="` + testbooks.KindleFlow(1, "image/svg+xml") + `"/></svg>`}, Pages: pages(1, `<img src="`+testbooks.KindleFlow(1, "image/svg+xml")+`"/>`)}},
		hostile{"eight million attributes, and a link to them", testbooks.KF8Spec{Title: "T", Pages: append(pages(1, "<p "+strings.Repeat("a ", 8<<20)+">x</p>"), pages(1, `<a href="`+testbooks.KindlePos(0, 5)+`">x</a>`)...)}},
		hostile{"12,000 pages", testbooks.KF8Spec{Title: "T", Pages: pages(12_000, "<p>x</p>")}},
		hostile{"a font that unpacks without an end", testbooks.KF8Spec{Title: "T", Pages: pages(1, "<p>x</p>"), Resources: [][]byte{testbooks.KindleFont(append([]byte("OTTO"), make([]byte, 200<<20)...))}}},
	)
	// Pieces that each go before the one before them, and links to every
	// letter of a long text.
	many := strings.Split(strings.Repeat("<p>x</p>|", 250_000), "|")
	cases = append(cases, hostile{"250,000 pieces, each before the last", testbooks.KF8Spec{Title: "T", Pages: pages(1, many...), Change: func(r [][]byte) [][]byte {
		first := fmt.Sprintf("%010d", strings.Index(testbooks.KF8Frame("Page", ""), "|"))
		for _, rec := range r {
			if !bytes.HasPrefix(rec, []byte("INDX")) || !bytes.HasPrefix(rec[min(len(rec), 193):], []byte("0")) {
				continue
			}
			table := int(binary.BigEndian.Uint32(rec[20:]))
			for at := table + 4; at+2 <= len(rec); at += 2 {
				copy(rec[int(binary.BigEndian.Uint16(rec[at:]))+1:], first)
			}
		}
		return r
	}}})
	var links strings.Builder
	for i := range 200_000 {
		fmt.Fprintf(&links, `<a href="%s">x</a>`, testbooks.KindlePos(0, i))
	}
	cases = append(cases, hostile{"links to every letter", testbooks.KF8Spec{Title: "T", Pages: append(pages(1, "<p>"+strings.Repeat("abcdefgh", 25_000)+"</p>"), pages(1, links.String())...)}})

	// These must be refused; the rest may also come out as a smaller book.
	refused := map[string]string{
		"flows with impossible places": "MOBI-001", "four billion flows": "MOBI-001", "four billion empty flows": "MOBI-001",
		"an index of four billion records": "MOBI-001", "four billion entries": "MOBI-001", "numbers without an end": "MOBI-001",
		"250,000 pieces, each before the last": "MOBI-001", "a drawing used 100,000 times": "MOBI-005", "12,000 pages": "MOBI-011",
	}
	for _, c := range cases {
		data := testbooks.KF8(c.spec)
		var err error
		var files *epub.Files
		testbooks.Within(t, 10*time.Second, func() {
			if mb := testbooks.PeakMB(func() { files, _, _, err = Convert(data) }); mb > 400 {
				t.Errorf("%s: %d MB", c.name, mb)
			}
		})
		var rej *model.Reject
		if err != nil && !errors.As(err, &rej) {
			t.Errorf("%s: %v", c.name, err)
		}
		if code := refused[c.name]; code != "" && (rej == nil || rej.Code != code) {
			t.Errorf("%s: %v, want the code %s", c.name, err, code)
		}
		if err == nil {
			if _, err := epub.OpenFiles(files); err != nil {
				t.Errorf("%s: %v", c.name, err)
			}
		}
	}
}

// FuzzPages: giving names to places in a page, and finishing it, changes
// nothing else in it.
func FuzzPages(f *testing.F) {
	for _, page := range []string{
		`<html><head><title>T</title></head><body aid="0"><p id="a">Text &amp; more</p><img src="kindle:embed:0001?mime=image/gif"/></body></html>`,
		`<p class="x>y">a</p><!-- <p> --><![CDATA[ <p> ]]><br/>é<style>p > a { }</style>`,
		`<p title="never closed>text</p> 1 < 2 <a href='kindle:pos:fid:0000:off:0000000001'>x</a>`,
		`text only`, `<`, `</p`, `<p a='`, `<body><p>x</body></html>`,
	} {
		f.Add(page, uint16(3), uint16(40))
	}
	f.Add("<p>a</p><style>p", uint16(3), uint16(8))
	ours := regexp.MustCompile(`<a id="ebsync[0-9]*-[0-9a-f]+"></a>| id="ebsync[0-9]*-[0-9a-f]+"`)
	f.Fuzz(func(t *testing.T, page string, a, b uint16) {
		places := []int{min(int(a), int(b)), max(int(a), int(b))}
		if places[1] >= len(page) || places[0] == places[1] || strings.Contains(page, "ebsync") {
			return
		}
		out, names := mark([]byte(page), places)
		if len(names) != len(places) {
			t.Fatalf("%d names for %d places", len(names), len(places))
		}
		for _, n := range names {
			if strings.HasPrefix(n, "ebsync") && strings.Count(string(out), ` id="`+n+`"`) != 1 || !strings.Contains(string(out), n) {
				t.Fatalf("the name %q is not on the page once: %q", n, out)
			}
		}
		// An ID that no link can use gives way to one of ours.
		if got := ours.ReplaceAllString(string(out), ""); got != page && !strings.Contains(strings.ToLower(page), "id") {
			t.Fatalf("the page changed: %q became %q", page, got)
		}
		if n := shown([]byte(page)); n < 0 || n > len(page) {
			t.Fatalf("the last thing to see ends at %d of %d", n, len(page))
		}
		k := &kf8Book{}
		done, err := k.finish([]byte(page), false)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(done, []byte(page)) && !strings.Contains(page, "kindle:") && !strings.Contains(page, "aid") {
			t.Fatalf("finishing changed %q to %q", page, done)
		}
	})
}
