package pipeline

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/JonathanJiWu/ebook_sync/internal/epub"
	"github.com/JonathanJiWu/ebook_sync/internal/model"
	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
)

// What a book says about itself is shown in the app, in a terminal and on the
// Kobo, so it has to be readable text on one line.
func TestDetailsAreTidied(t *testing.T) {
	m, _ := NormalizeMetadata(epub.RawMeta{
		Title:       "The \x00Long\x1b[31m\r\n Cafe\u0301\u0085 \ufeffNight",
		Creators:    []epub.RawCreator{{Name: "Ada\x07 Writer\t", FileAs: "Writer,\nAda\x00"}, {Name: "\u200b\x01"}},
		Publisher:   " Small\x00 \n Press ",
		Subjects:    []string{"Sea\x1b", "sea", "\x02", "Boats\nand  nets"},
		SeriesName:  "\t\x03Harbour\n Books ",
		SeriesIndex: "2",
		UniqueID:    "id\x00-1",
	}, "x.epub")
	if m.Title != "The Long[31m Café Night" || m.SortTitle != "Long[31m Café Night, The" {
		t.Errorf("title %q, sorted as %q", m.Title, m.SortTitle)
	}
	if len(m.Authors) != 1 || m.Authors[0].Name != "Ada Writer" || m.Authors[0].FileAs != "Writer, Ada" {
		t.Errorf("authors %+v", m.Authors)
	}
	if m.Publisher == nil || *m.Publisher != "Small Press" {
		t.Errorf("publisher %v", m.Publisher)
	}
	if strings.Join(m.Tags, "|") != "Sea|Boats and nets" {
		t.Errorf("tags %q", m.Tags)
	}
	if m.Series == nil || m.Series.Name != "Harbour Books" || m.Series.Index == nil || *m.Series.Index != 2 {
		t.Errorf("series %+v", m.Series)
	}
	if m.Identifiers.EPUBUniqueID != "id-1" {
		t.Errorf("identifier %q", m.Identifiers.EPUBUniqueID)
	}
}

// Some programs write "&eacute;" where plain text belongs.
func TestEscapedDetails(t *testing.T) {
	m, _ := NormalizeMetadata(epub.RawMeta{Title: "Jane&apos;s &lt;Small&gt; Hours &amp; Rock&reggae &nothing; &#1; ", Publisher: "Caf&eacute;", SeriesName: "Tom &amp; Jerry",
		Subjects: []string{"Sea &amp; Sand", "sea & sand"}, Creators: []epub.RawCreator{{Name: "Ren&eacute;e", FileAs: "Ren&eacute;e"}}}, "x.epub")
	if want := "Jane's <Small> Hours & Rock&reggae &nothing;"; m.Title != want {
		t.Errorf("title %q, want %q", m.Title, want)
	}
	if m.Publisher == nil || *m.Publisher != "Café" || m.Series == nil || m.Series.Name != "Tom & Jerry" || strings.Join(m.Tags, "|") != "Sea & Sand" {
		t.Errorf("publisher %v, series %v, tags %q", m.Publisher, m.Series, m.Tags)
	}
	if len(m.Authors) != 1 || m.Authors[0].Name != "Renée" || m.Authors[0].FileAs != "Renée" {
		t.Errorf("authors %+v", m.Authors)
	}
}

// Text with nothing to see in it is as good as none.
func TestInvisibleDetails(t *testing.T) {
	const nothing = " \u200b\u00ad\x00\ufeff\u2060"
	m, f := NormalizeMetadata(epub.RawMeta{Title: nothing, Creators: []epub.RawCreator{{Name: nothing}}, Publisher: nothing, SeriesName: nothing, Subjects: []string{nothing}}, "Mara Quill - Small Hours.epub")
	if m.Title != "Small Hours" || m.Authors[0].Name != "Mara Quill" || m.Series != nil || m.Publisher != nil || len(m.Tags) != 0 {
		t.Errorf("details %+v", m)
	}
	if len(f) < 2 || f[0].Code != "META-001" || f[1].Code != "META-002" {
		t.Errorf("findings %+v", f)
	}
}

// One entry can name several people.
func TestJointAuthors(t *testing.T) {
	for in, want := range map[string]string{
		"Neil Gaiman & Terry Pratchett":                                 "Neil Gaiman|Terry Pratchett",
		"Neil Gaiman and Terry Pratchett":                               "Neil Gaiman|Terry Pratchett",
		"Gaiman, Neil; Pratchett, Terry;":                               "Neil Gaiman|Terry Pratchett",
		"Gaiman, Neil & Pratchett, Terry":                               "Neil Gaiman|Terry Pratchett",
		"Plato; Aristotle":                                              "Plato|Aristotle",
		"Erich Gamma, Richard Helm, Ralph Johnson and John Vlissides":   "Erich Gamma|Richard Helm|Ralph Johnson|John Vlissides",
		"Erich Gamma, Richard Helm, Ralph Johnson, & John Vlissides":    "Erich Gamma|Richard Helm|Ralph Johnson|John Vlissides",
		"Neil Gaiman & Terry Pratchett & neil gaiman":                   "Neil Gaiman|Terry Pratchett",
		"Penn & Teller":                                                 "Penn & Teller",
		"Crosby, Stills & Nash":                                         "Crosby, Stills & Nash",
		"Arkady and Boris Strugatsky":                                   "Arkady and Boris Strugatsky",
		"Department of Health and Human Services":                       "Department of Health and Human Services",
		"National Academies of Sciences, Engineering, and Medicine":     "National Academies of Sciences, Engineering, and Medicine",
		"Martin Luther King, Jr. and Coretta Scott King":                "Martin Luther King, Jr. and Coretta Scott King",
		"Martin Luther King, Jr.":                                       "Martin Luther King, Jr.",
		"Small Press, Inc.":                                             "Small Press, Inc.",
		"AT&T Laboratories":                                             "AT&T Laboratories",
		"Jos&eacute; Saramago":                                          "José Saramago",
		"Karel &#268;apek &amp; Josef &#x10c;apek":                      "Karel Čapek|Josef Čapek",
		"Anderson Sandoval":                                             "Anderson Sandoval",
		"Gaiman, Neil":                                                  "Neil Gaiman",
		strings.Repeat("Ada Writer & Bo Reader; Someone Else; ", 1<<20): "Ada Writer|Bo Reader|Someone Else",
		strings.Repeat("Ada Writer and ", 1<<20) + "Bo Reader":          "Ada Writer",
		";;": "Unknown",
	} {
		m, _ := NormalizeMetadata(epub.RawMeta{Creators: []epub.RawCreator{{Name: in, Role: "aut"}}}, "x.epub")
		if got := strings.Join(m.AuthorNames(), "|"); got != want {
			t.Errorf("%.80q: %q, want %q", in, got, want)
		}
	}
	m, _ := NormalizeMetadata(epub.RawMeta{Creators: []epub.RawCreator{
		{Name: "Neil Gaiman & Terry Pratchett", FileAs: "Gaiman, Neil & Pratchett, Terry"},
		{Name: "Ada Writer & Bo Reader", FileAs: "Writer"},
		{Name: "Cy Drawer and Di Painter", Role: "ill"},
	}}, "x.epub")
	want := []model.Person{{Name: "Neil Gaiman", FileAs: "Gaiman, Neil", Role: "author"}, {Name: "Terry Pratchett", FileAs: "Pratchett, Terry", Role: "author"},
		{Name: "Ada Writer", Role: "author"}, {Name: "Bo Reader", Role: "author"}}
	if !slices.Equal(m.Authors, want) {
		t.Errorf("%+v, want %+v", m.Authors, want)
	}
	many := make([]string, 40)
	for i := range many {
		many[i] = "Ada " + itoa(i)
	}
	if m, _ = NormalizeMetadata(epub.RawMeta{Creators: []epub.RawCreator{{Name: strings.Join(many, " & ")}}}, "x.epub"); len(m.Authors) != MaxAuthors {
		t.Errorf("%d authors", len(m.Authors))
	}
}

// The limits are those of the revision format (docs/schemas).
func TestDetailsHaveLimits(t *testing.T) {
	long := strings.Repeat("ab ", 3000)
	raw := epub.RawMeta{
		Title: long, Publisher: long, SeriesName: long, UniqueID: long, Subjects: []string{long}, Language: "en" + strings.Repeat("-abcdefgh", 100),
		Description: strings.Repeat("Tom & Jerry <3 \"é\" ", 1000),
	}
	for i := range 40 {
		raw.Creators = append(raw.Creators, epub.RawCreator{Name: long + itoa(i), FileAs: long})
		raw.Identifiers = append(raw.Identifiers, model.EmbeddedID{Scheme: "isbn", Value: itoa(i) + long})
	}
	check := func(what, s string, limit int) {
		t.Helper()
		if n := utf8.RuneCountInString(s); n == 0 || n > limit {
			t.Errorf("%s has %d characters, the limit is %d", what, n, limit)
		}
	}
	m, _ := NormalizeMetadata(raw, "x.epub")
	check("title", m.Title, 512)
	check("sort title", m.SortTitle, 512)
	check("publisher", *m.Publisher, 256)
	check("series", m.Series.Name, 256)
	check("identifier", m.Identifiers.EPUBUniqueID, 512)
	check("tag", m.Tags[0], 64)
	check("language", m.Language, 35)
	check("description", *m.DescriptionHTML, 8000)
	if len(m.Authors) == 0 || len(m.Authors) > 32 {
		t.Errorf("%d authors", len(m.Authors))
	}
	for _, a := range m.Authors {
		check("author", a.Name, 256)
		check("author, sorted", a.FileAs, 256)
	}
	if ids := EmbeddedIDs(raw.Identifiers); len(ids) != 16 {
		t.Errorf("%d identifiers", len(ids))
	}
	m, _ = NormalizeMetadata(epub.RawMeta{}, long+" - "+long+".epub")
	check("title from the file name", m.Title, 512)
	check("author from the file name", m.Authors[0].Name, 256)
}

func itoa(i int) string { return string(rune('a'+i/26)) + string(rune('a'+i%26)) }

// The name of a file can hold anything. It ends up in the book, in the list
// of files and in a terminal.
func TestOddFileNames(t *testing.T) {
	for name, want := range map[string]string{
		"\xcd.a":                               "\ufffd",
		"Small\x1b[2J Hours\n.txt":             "Small[2J Hours",
		"\x00.txt":                             "Untitled",
		"harbour":                              "harbour",
		strings.Repeat("ab ", 9000) + ".txt":   strings.TrimSpace(strings.Repeat("ab ", 9000)[:500]),
		strings.Repeat("长", 5000) + ".txt":     strings.Repeat("长", 200),
		"dir/sub\\Night & Day <1>\u2028 .text": "Night & Day <1>",
	} {
		r, err := Analyze([]byte("It was a cold evening."), name, Options{})
		if err != nil {
			t.Errorf("%.40q: %v", name, err)
			continue
		}
		if got := r.Metadata.Title; got != want && !(len(name) > 1000 && strings.HasPrefix(got, want[:200])) {
			t.Errorf("%.40q: the title is %.60q, want %.60q", name, got, want)
		}
		if n := r.Source.OriginalFilename; !utf8.ValidString(n) || n == "" || utf8.RuneCountInString(n) > 255 || strings.ContainsAny(n, "\x00\x1b\n/\\") {
			t.Errorf("%.40q: recorded as %.60q", name, n)
		}
		a, err := r.Build(bookID, false)
		if err != nil {
			t.Fatalf("%.40q: %v", name, err)
		}
		checkXML(t, a.Data)
	}
}

func TestDescriptions(t *testing.T) {
	for in, want := range map[string]string{
		"Tom &amp; Jerry&#8217;s day.\n\nIt \x00rains.":                    "<p>Tom &amp; Jerry’s day.</p><p>It rains.</p>",
		"&lt;p&gt;One&lt;/p&gt;&lt;p&gt;Two &amp;amp; three":               "<p>One</p><p>Two &amp; three</p>",
		"It is 5 < 6 & 7 > 6":                                              "<p>It is 5 &lt; 6 &amp; 7 &gt; 6</p>",
		"I <3 it.\n\nIf a<b or b>a, &amp; <Name> too":                      "<p>I &lt;3 it.</p><p>If a&lt;b or b&gt;a, &amp; &lt;Name&gt; too</p>",
		"<B>Cut off in the mid":                                            "<b>Cut off in the mid</b>",
		"One<BR/>two":                                                      "One<br/>two",
		`One <span class="x">two`:                                          "One two",
		"One <o:p>two</o:p>":                                               "One two",
		`<p onclick="x()">A <b>bold</b> <a href="javascript:x">link</a>`:   "<p>A <b>bold</b> link</p>",
		"<script>alert(1)</script><style>p{}</style><p>Night</p>":          "<p>Night</p>",
		"<div>One</div><div>Two<br>Three</div>":                            "One<br/>Two<br/>Three",
		"<div>\n<div>One <i>and</i> </div>\n<div><b>Two</b></div>\n</div>": "One <i>and</i> \n<b><br/>Two</b>",
		"<h3>Praise</h3><p>Good.</p><div>Buy it.</div><hr>Now":             "Praise<p>Good.</p>Buy it.<br/>Now",
		"<div><p>One</p></div><div><p>Two</p></div><div><br></div>":        "<p>One</p><p>Two</p><br/>",
		"<table><tr><td>One</td><td>Two</td></tr></table>":                 "One<br/>Two",
		"<p> </p>\n":       "",
		" \u200b\x01 ":     "",
		"<!-- nothing -->": "",
		"<img src=x><hr>":  "",
	} {
		if got := SanitizeDescription(in); got != want {
			t.Errorf("%q\n became %q\n    want %q", in, got, want)
		}
	}
}

// A description is read by a parser for web pages, which a few hundred
// kilobytes can keep busy for minutes.
func TestHostileDescriptions(t *testing.T) {
	if testbooks.RaceDetector {
		t.Skip("it measures time")
	}
	different := func(n int, format string) string {
		var b strings.Builder
		for i := range n {
			b.WriteString(strings.ReplaceAll(format, "%d", strconv.Itoa(i)))
		}
		return b.String()
	}
	for name, s := range map[string]string{
		"fonts reopened in every paragraph": different(12000, "<b x=%d>") + strings.Repeat("<p>x", 20000),
		"nested blocks":                     strings.Repeat("<div>", 50000) + "Night",
		"nested tables":                     strings.Repeat("<table><tr><td>", 15000) + "Night",
		"links in links":                    strings.Repeat("<a href=x><p>", 18000) + "Night",
		"60 MB of text":                     strings.Repeat("Night & day. ", 5_000_000),
		"60 MB of tags":                     strings.Repeat("<i>x</i>", 8_000_000),
	} {
		t.Run(name, func(t *testing.T) {
			var got string
			testbooks.Within(t, 10*time.Second, func() { got = SanitizeDescription(s) })
			if n := utf8.RuneCountInString(got); n == 0 || n > 8000 {
				t.Errorf("%d characters are left", n)
			}
		})
	}
}
