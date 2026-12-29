package mobi

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/epub"
	"github.com/JonathanJiWu/ebook_sync/internal/model"
	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
)

func put16(b []byte, off, v int)        { binary.BigEndian.PutUint16(b[off:], uint16(v)) }
func put32(b []byte, off int, v uint32) { binary.BigEndian.PutUint32(b[off:], v) }

// header returns the first record of a MOBI 6 file: UTF-8, no compression, no
// title, no list of contents and no pictures. change sets what a test is about.
func header(textRecs int, change func(h []byte)) []byte {
	h := make([]byte, 16+0xE8)
	put16(h, 0, 1)
	put16(h, 8, textRecs)
	put16(h, 10, 4096)
	copy(h[16:], "MOBI")
	put32(h, 20, 0xE8)
	put32(h, 24, 2)
	put32(h, 28, 65001)
	put32(h, 36, 6)
	put32(h, 108, 0xFFFFFFFF)
	put32(h, 244, 0xFFFFFFFF)
	if change != nil {
		change(h)
	}
	return h
}

// file puts records into a Palm database, the container of a MOBI file.
func file(records ...[]byte) []byte {
	var out bytes.Buffer
	head := make([]byte, 78)
	copy(head[60:], "BOOKMOBI")
	put16(head, 76, len(records))
	out.Write(head)
	off := 78 + 8*len(records)
	for i, r := range records {
		e := make([]byte, 8)
		put32(e, 0, uint32(off))
		put32(e, 4, uint32(2*i))
		out.Write(e)
		off += len(r)
	}
	for _, r := range records {
		out.Write(r)
	}
	return out.Bytes()
}

// textFile is a MOBI file with the given markup and no compression.
func textFile(markup string, change func(h []byte)) []byte {
	var recs [][]byte
	for off := 0; off < len(markup); off += 60000 {
		recs = append(recs, []byte(markup[off:min(off+60000, len(markup))]))
	}
	return file(append([][]byte{header(len(recs), change)}, recs...)...)
}

// exth builds a block of details that follows the header: number, value, …
func exth(count int, records []byte) []byte {
	b := append([]byte("EXTH"), make([]byte, 8)...)
	put32(b, 4, uint32(12+len(records)))
	put32(b, 8, uint32(count))
	return append(b, records...)
}

func detail(number uint32, value string) []byte {
	b := make([]byte, 8, 8+len(value))
	put32(b, 0, number)
	put32(b, 4, uint32(8+len(value)))
	return append(b, value...)
}

// huffTable is a HUFF record in which every byte b stands for phrase 255-b.
func huffTable() []byte {
	h := make([]byte, 24+256*4+64*4)
	copy(h, "HUFF\x00\x00\x00\x18")
	put32(h, 8, 24)
	put32(h, 12, 24+256*4)
	for i := 0; i < 256; i++ {
		put32(h, 24+4*i, 8|0x80|255<<8)
	}
	return h
}

// phrases is a CDIC record. A phrase starting with "=" is finished text; any
// other one is made of further phrases.
func phrases(list ...string) []byte {
	c := make([]byte, 16+2*len(list))
	copy(c, "CDIC\x00\x00\x00\x10")
	put32(c, 8, uint32(len(list)))
	put32(c, 12, 8)
	for i, p := range list {
		put16(c, 16+2*i, len(c)-16)
		size := make([]byte, 2)
		if done, ok := strings.CutPrefix(p, "="); ok {
			p = done
			put16(size, 0, 0x8000|len(p))
		} else {
			put16(size, 0, len(p))
		}
		c = append(append(c, size...), p...)
	}
	return c
}

// huffFile is a MOBI file with one text record made of the given phrases.
func huffFile(text string, tables ...[]byte) []byte {
	h := header(1, func(h []byte) {
		put16(h, 0, 17480)
		put32(h, 112, 2)
		put32(h, 116, uint32(len(tables)))
	})
	return file(append([][]byte{h, []byte(text)}, tables...)...)
}

// A file can be crafted, or damaged, so that a few bytes ask for enormous
// amounts of memory or time. Every such file has to end quickly, with a
// message or with a book.
func TestHostileFiles(t *testing.T) {
	if testbooks.RaceDetector {
		t.Skip("the race detector is too slow for the time limits")
	}
	manyLinks := func() []byte {
		var b strings.Builder
		b.WriteString("<html><body>")
		for i := 0; i < 200000; i++ {
			fmt.Fprintf(&b, "<a filepos=%d>x</a>", 20+i*20)
		}
		return textFile(b.String()+"</body></html>", nil)
	}
	// Each phrase says "the next phrase", and the last one is 16 MB of text.
	chain := func() []byte {
		var list []string
		for i := 0; i < 28; i++ {
			list = append(list, string([]byte{byte(255 - (i + 1))}))
		}
		big := strings.Repeat(string([]byte{255 - 29}), 32000)
		list = append(list, big, "="+strings.Repeat("x", 512))
		return huffFile("\xff", huffTable(), phrases(list...))
	}
	for _, c := range []struct {
		name string
		data func() []byte
		code string // the expected refusal, "" for a book
	}{
		{"four billion tables", func() []byte {
			return textFile("x", func(h []byte) {
				put16(h, 0, 17480)
				put32(h, 112, 1)
				put32(h, 116, 0xFFFFFFFF)
			})
		}, "MOBI-001"},
		{"four billion phrases in tables without room for one", func() []byte {
			tables := [][]byte{huffTable()}
			for i := 0; i < 20000; i++ {
				c := make([]byte, 20)
				copy(c, "CDIC\x00\x00\x00\x10")
				put32(c, 8, 0xFFFFFFFF)
				put32(c, 12, 16)
				tables = append(tables, c)
			}
			return huffFile("\xff", tables...)
		}, "MOBI-001"},
		{"a phrase in a phrase in a phrase", chain, "MOBI-005"},
		{"one text record of 40 MB", func() []byte {
			rec := append([]byte("x"), bytes.Repeat([]byte{0x80, 0x0F}, 20<<20)...)
			return file(header(1, func(h []byte) { put16(h, 0, 2) }), rec)
		}, "MOBI-005"},
		{"60 MB without compression, twice", func() []byte {
			rec := bytes.Repeat([]byte("x"), 60<<20)
			return file(header(2, nil), rec, rec)
		}, "MOBI-005"},
		{"200,000 links to 200,000 places", manyLinks, ""},
		{"a million page breaks", func() []byte {
			return textFile(strings.Repeat("a<mbp:pagebreak/>", 1<<20), nil)
		}, "MOBI-011"},
		{"12,000 pictures", func() []byte {
			recs := [][]byte{header(1, func(h []byte) { put32(h, 108, 2) }), []byte("<p>x</p>")}
			for i := 0; i < 12000; i++ {
				recs = append(recs, []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;"))
			}
			return file(recs...)
		}, "MOBI-011"},
		{"a million authors and subjects", func() []byte {
			d := bytes.Repeat(append(detail(100, "a"), detail(105, "b")...), 500000)
			h := header(1, func(h []byte) { put32(h, 128, 0x40) })
			return file(append(h, exth(1000000, d)...), []byte("<p>x</p>"))
		}, ""},
		{"half a million headings that never end", func() []byte {
			return textFile(strings.Repeat("<h1>a", 500000), nil)
		}, ""},
		{"half a million heads that never end", func() []byte {
			return textFile(strings.Repeat("<head><html>a", 500000), nil)
		}, ""},
		{"half a million bodies that never end", func() []byte {
			return textFile(strings.Repeat("a<body</body", 500000), nil)
		}, ""},
		{"a list of 100,000 contents, all at the end of a long page", func() []byte {
			markup := "<p>" + strings.Repeat("long ", 1<<20) + "</p>" + strings.Repeat("<br/>", 100000)
			toc := make([]testbooks.KindleEntry, 100000)
			for i := range toc {
				toc[i] = testbooks.KindleEntry{Label: "x", Offset: len(markup) - 5*(len(toc)-i), Parent: min(i, 1)}
			}
			return testbooks.MOBI(testbooks.MOBISpec{HTML: markup, TOC: toc})
		}, ""},
		{"a list of 19,000 contents, all at one long heading", func() []byte {
			markup := strings.Repeat("<h1>a</h1><mbp:pagebreak/>", 9800) + "<h1>"
			toc := slices.Repeat([]testbooks.KindleEntry{{Label: "b", Offset: len(markup)}}, 19000)
			return testbooks.MOBI(testbooks.MOBISpec{HTML: markup + strings.Repeat("long ", 200000) + "</h1>", TOC: toc})
		}, ""},
		{"four million attributes, below a heading that the list of contents leaves out", func() []byte {
			markup := strings.Repeat("<h1>a</h1><mbp:pagebreak/>", 100) + "<h1>b</h1><p " + strings.Repeat("a ", 4<<20) + ">x</p>"
			return testbooks.MOBI(testbooks.MOBISpec{HTML: markup, TOC: []testbooks.KindleEntry{{Label: "x", Offset: 1}, {Label: "y", Offset: 2600}}})
		}, ""},
		{"a book made of pictures of pages", func() []byte {
			return textFile("%MOP\x00\x00\x00\x02%PDF-1.4", func(h []byte) { put32(h, 4, 1<<30) })
		}, "MOBI-013"},
	} {
		t.Run(c.name, func(t *testing.T) {
			data := c.data()
			testbooks.Within(t, 20*time.Second, func() {
				var before, after runtime.MemStats
				runtime.ReadMemStats(&before)
				start := time.Now()
				files, _, _, err := Convert(data)
				runtime.ReadMemStats(&after)
				mb := (after.TotalAlloc - before.TotalAlloc) >> 20
				t.Logf("%.1f MB in %v, %d MB allocated: %v", float64(len(data))/(1<<20), time.Since(start).Round(time.Millisecond), mb, err)
				if mb > 900 {
					t.Errorf("used %d MB", mb)
				}
				var rej *model.Reject
				switch {
				case err != nil && !errors.As(err, &rej):
					t.Errorf("not a message for the user: %v", err)
				case c.code == "" && err != nil:
					t.Errorf("refused: %v", err)
				case c.code != "" && (err == nil || rej.Code != c.code):
					t.Errorf("got %v, want %s", err, c.code)
				case c.code == "" && len(files.Order) > epub.DefaultLimits.MaxEntries:
					t.Errorf("%d files", len(files.Order))
				}
			})
		})
	}
}

// Every number in the header can be wrong. That must never stop the program,
// on 32-bit computers either, where a large number turns negative.
func TestWrongNumbers(t *testing.T) {
	img := []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;")
	good := testbooks.MOBI(testbooks.MOBISpec{Title: "Title", Author: "Ada", HTML: `<html><body><p>One <img recindex="1"/> <a filepos=0000000012>two</a></p></body></html>`, Images: [][]byte{img}, CoverIdx: 1,
		TOC: []testbooks.KindleEntry{{Label: "One", Offset: 15}, {Label: "Two", Offset: 40, Parent: 1}}})
	huff := huffFile("\xff\xfe", huffTable(), phrases("=<p>one ", "=two</p>"))
	for name, data := range map[string][]byte{"PalmDOC": good, "HUFF": huff} {
		if _, _, _, err := Convert(data); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		// Everything before the text, and the tables after it.
		for _, v := range []uint32{0, 1, 0x7F, 0xFFFF, 0x10000, 0x7FFFFFF0, 0x7FFFFFFF, 0x80000000, 0x80000010, 0xFFFFFF00, 0xFFFFFFF0, 0xFFFFFFFF} {
			for off := 60; off+4 <= len(data); off += 2 {
				bad := bytes.Clone(data)
				put32(bad, off, v)
				func() {
					defer func() {
						if r := recover(); r != nil {
							t.Errorf("%s: %#x at %d: %v", name, v, off, r)
						}
					}()
					_, _, _, err := Convert(bad)
					var rej *model.Reject
					if err != nil && !errors.As(err, &rej) {
						t.Errorf("%s: %#x at %d: not a message for the user: %v", name, v, off, err)
					}
				}()
			}
			if t.Failed() {
				return
			}
		}
	}
}

// readText unpacks the text of the book in a file.
func readText(data []byte) (*Book, error) {
	p, err := open(data)
	if err != nil {
		return nil, err
	}
	b, err := p.header()
	if err != nil {
		return nil, err
	}
	return b, p.readText(b)
}

func TestHUFF(t *testing.T) {
	// "ab" is a finished phrase, the next one is the first phrase twice.
	data := huffFile("\xfe\xff\xfd", huffTable(), phrases("=ab", "\xff\xff", "=<p>c</p>"))
	b, err := readText(data)
	if err != nil {
		t.Fatal(err)
	}
	if string(b.Text) != "ababab<p>c</p>" {
		t.Fatalf("text: %q", b.Text)
	}
	if _, err := readText(huffFile("\xff", huffTable(), phrases("\xff"))); err == nil {
		t.Error("a phrase that contains itself was accepted")
	}
}

// Links in a MOBI file are byte positions. Each one has to land where it
// points, in the right chapter.
func TestLinks(t *testing.T) {
	const mark = "<html><body><p>Start <a filepos=%010d>two</a> <a filepos=%010d>é</a> <a filepos=%010d>in a tag</a></p><mbp:pagebreak/>"
	build := func(a, b, c int) string {
		return fmt.Sprintf(mark, a, b, c) + "<h1>Two</h1><p>Café olé</p><mbp:pagebreak/><p class=\"x\">Three</p></body></html>"
	}
	s := build(0, 0, 0)
	s = build(strings.Index(s, "<h1>Two"), strings.Index(s, "é olé")+1, strings.Index(s, `class="x"`))
	files, _, _, err := Convert(textFile(s, nil))
	if err != nil {
		t.Fatal(err)
	}
	var ch []string
	for _, n := range files.Order {
		if strings.HasPrefix(n, "OEBPS/text/") {
			ch = append(ch, string(files.Data[n]))
		}
	}
	if len(ch) != 3 {
		t.Fatalf("%d chapters", len(ch))
	}
	hrefs := regexp.MustCompile(`href="(ch[^"]*)"`).FindAllStringSubmatch(ch[0], -1)
	if len(hrefs) != 3 {
		t.Fatalf("links: %v in %s", hrefs, ch[0])
	}
	for i, want := range []struct{ file, after string }{
		{"ch002.xhtml", "<h1>Two"},
		{"ch002.xhtml", "é olé"}, // the position is in the middle of the letter
		{"ch003.xhtml", `<p class="x">Three`},
	} {
		file, id, _ := strings.Cut(hrefs[i][1], "#")
		if file != want.file {
			t.Errorf("link %d goes to %s, want %s", i+1, file, want.file)
			continue
		}
		text := ch[file[4]-'1']
		if anchor := `<a id="` + id + `"></a>`; !strings.Contains(text, anchor+want.after) {
			t.Errorf("link %d: no %q before %q in %s", i+1, anchor, want.after, text)
		}
	}
}

var navLink = regexp.MustCompile(`<a href="text/([^"#]*)#?([^"]*)">([^<]*)</a>`)

// contents shows the list of contents of a book. Each entry is in parentheses,
// with those below it: its label, its page, and the first word at its place.
func contents(t *testing.T, files *epub.Files) string {
	t.Helper()
	nav := string(files.Get("OEBPS/nav.xhtml"))
	nav = nav[strings.Index(nav, "<ol>"):strings.LastIndex(nav, "</nav>")]
	nav = navLink.ReplaceAllStringFunc(nav, func(link string) string {
		m := navLink.FindStringSubmatch(link)
		page := strings.ReplaceAll(body(t, files, "OEBPS/text/"+m[1]), "'", `"`)
		if m[2] != "" {
			_, rest, found := strings.Cut(page, `id="`+m[2]+`"`)
			if !found {
				t.Errorf("%s leads nowhere in %s", link, page)
			}
			_, page, _ = strings.Cut(rest, ">")
		}
		word, _, _ := strings.Cut(strings.TrimSpace(tagRE.ReplaceAllString(page, " "))+" ", " ")
		return m[3] + "=" + strings.TrimSuffix(m[1], ".xhtml") + ":" + word
	})
	return strings.NewReplacer("\n", "", "<li>", "(", "</li>", ")", "<ol>", "", "</ol>", "").Replace(nav)
}

// TestContents: beside the text, a MOBI 6 file has a list of contents. Often
// its chapters have no headings that could tell their names.
func TestContents(t *testing.T) {
	const plain = `<html><head><title>Top</title><guide><reference type="toc" filepos=0000000012 /></guide></head><body><p><b>Preface</b></p><p>Café!</p>` +
		`<mbp:pagebreak/><a></a><p align="center"><b>ONE</b></p><p>First.</p><p><b>Halfway</b></p><p>Second.</p><p>&nbsp;</p>` +
		`<mbp:pagebreak/><p><b>TWO</b></p><p>Third.</p></body></html>`
	const headed = `<html><head></head><body><h1>Un</h1><p>First.</p><mbp:pagebreak/><h2>Deux</h2><p>Second.</p></body></html>`
	const bare = `<html><head></head><body><p>First.</p><mbp:pagebreak/><p>Second.</p></body></html>`
	many, headings := `<html><head></head><body><p>Cover</p>`, ""
	for i := 2; i < 10; i++ {
		many += fmt.Sprintf("<mbp:pagebreak/><h2>No.%d</h2><p>Text.</p>", i)
		if i > 2 {
			headings += fmt.Sprintf("(No.%d=ch%03d:No.%d)", i, i, i)
		}
	}
	five := "<html><head></head><body><p>Cover</p><mbp:pagebreak/><p>Rights</p><mbp:pagebreak/><p>Thanks</p><mbp:pagebreak/><p>Contents</p>"
	for _, name := range []string{"I", "II", "III", "IV", "About"} {
		five += "<mbp:pagebreak/><h2>" + name + "</h2><p>Text.</p>"
	}
	const theFive = "(I – Start=ch005:I)(II=ch006:II)(III=ch007:III)(IV=ch008:IV)(About=ch009:About)"
	sections, chapters, theChapters := "<html><head></head><body>", "<html><head></head><body>", ""
	for i, part := range []string{"Pier", "Boats", "Lamp"} {
		sections += "<p>" + part + "</p>"
		chapters += "<p>" + part + "</p>"
		theChapters += fmt.Sprintf("(%s=ch%03d:%[1]s)", part, 4*i+1)
		for n := 1; n <= 3; n++ {
			sections += fmt.Sprintf("<mbp:pagebreak/><h3>%d</h3><p>Text.</p>", n)
			chapters += fmt.Sprintf("<mbp:pagebreak/><h3>%d</h3><p>Text.</p>", 3*i+n)
			theChapters += fmt.Sprintf("(%d=ch%03d:%[1]d)", 3*i+n, 4*i+n+1)
		}
		sections += "<mbp:pagebreak/>"
		chapters += "<mbp:pagebreak/>"
	}
	const notes = `<html><head></head><body><p>First.</p><mbp:pagebreak/><p>Second.</p><mbp:pagebreak/><h2>Notes</h2><p>Text.</p></body></html>`
	const bold = `<html><head></head><body><h2>Rights</h2><mbp:pagebreak/><h2>Thanks</h2><mbp:pagebreak/><p>One</p><mbp:pagebreak/><p>Two</p><mbp:pagebreak/><p>Three</p>` +
		`<mbp:pagebreak/><h2>Author</h2><mbp:pagebreak/><h2>Newsletter</h2></body></html>`
	const numbered = `<html><head></head><body><h2>1</h2><p>Pier</p><mbp:pagebreak/><h2>2</h2><p>Lamp</p><mbp:pagebreak/><h2>Notes 1</h2><mbp:pagebreak/><h2>Notes 2</h2><mbp:pagebreak/><h2>Index</h2></body></html>`
	maps := strings.NewReplacer("No.4</h2><p>Text.</p>", "No.4</h2><p>Text.</p><p>Map</p>", "<h2>No.6", "<p>Motto</p><h2>No.6").Replace(many)
	const together = `<html><head></head><body><h2>Boats</h2><p>One</p><p>Two</p><p>Three</p><mbp:pagebreak/><h2>Thanks</h2><mbp:pagebreak/><h2>Author</h2></body></html>`
	at := func(s string) int {
		i := strings.Index(plain, s)
		if i < 0 {
			t.Fatalf("no %s", s)
		}
		return i
	}
	type entries = []testbooks.KindleEntry
	// list has an entry for each name, where the name stands or what is after "=".
	list := func(markup string, names ...string) (out entries) {
		for _, name := range names {
			label, place, found := strings.Cut(name, "=")
			if !found {
				place = "<p>" + label
			}
			i := strings.Index(markup, place)
			if i < 0 {
				i = strings.Index(markup, "<h2>"+label)
			}
			out = append(out, testbooks.KindleEntry{Label: label, Offset: i})
		}
		return out
	}
	for _, c := range []struct {
		name   string
		markup string
		toc    entries
		want   string
	}{
		{"names and levels", plain, entries{{Label: "Preface", Offset: at("<p><b>Pre")}, {Label: "Chapter 1", Offset: at("<a></a>")}, {Label: "Chapter 2", Offset: at("<p><b>TWO")}, {Label: "A break", Offset: at("<p><b>Half"), Parent: 2}},
			"(Preface=ch001:Preface)(Chapter 1=ch002:ONE(A break=ch002:Halfway))(Chapter 2=ch003:TWO)"},
		{"places before the page breaks", plain, entries{{Label: "1", Offset: at("<mbp:")}, {Label: "2", Offset: at("<p>&nbsp;")}, {Label: "2", Offset: at("&nbsp;</p><mbp:")}},
			"(1=ch002:ONE)(2=ch003:TWO)(2=ch003:TWO)"},
		{"the last word of a page, and of the book", plain, entries{{Label: "1", Offset: at("Second.")}, {Label: "2", Offset: at("Third.")}, {Label: "3", Offset: at("</html>")}},
			"(1=ch002:Second.)(2=ch003:Third.)(3=ch003:)"},
		{"places before the text", plain, entries{{Label: "1", Offset: 0}, {Label: "2", Offset: at("Top")}, {Label: "3", Offset: at("body>")}},
			"(1=ch001:Preface)(2=ch001:Preface)(3=ch001:Preface)"},
		{"places that are not there", plain, entries{{Label: "1", Offset: at("<p><b>TWO")}, {Label: "2", Offset: 1 << 20}, {Offset: at("<p><b>Half")}, {Label: " ", Offset: at("<p><b>Half")}, {Label: "5", Offset: at("<p><b>Half")}},
			"(1=ch003:TWO)(5=ch002:Halfway)"},
		{"marks in a name", plain, entries{{Label: "Q&amp;A <i>&#233;</i>", Offset: at("<p><b>TWO")}, {Label: "2", Offset: at("Third.")}},
			"(Q&amp;A &lt;i&gt;é&lt;/i&gt;=ch003:TWO)(2=ch003:Third.)"},
		{"what only begins like such a mark", plain, entries{{Label: "Rock&reggae", Offset: at("<p><b>TWO")}, {Label: "&copyright; &amp", Offset: at("Third.")}},
			"(Rock&amp;reggae=ch003:TWO)(&amp;copyright; &amp;amp=ch003:Third.)"},
		{"no list, but headings", headed, nil, "(Un=ch001:Un)(Deux=ch002:Deux)"},
		{"one name for all, but headings", headed, entries{{Label: "Start", Offset: strings.Index(headed, "<h1>")}}, "(Un – Start=ch001:Un)(Deux=ch002:Deux)"},
		{"neither a list nor headings", bare, nil, "(Section 1=ch001:First.)(Section 2=ch002:Second.)"},
		{"one name for all, and no headings", bare, entries{{Label: "License", Offset: strings.Index(bare, "Second")}}, "(Section 1=ch001:First.)(Section 2=ch002:Second.)"},
		{"one name for one page", "<html><body><p>First.</p></body></html>", entries{{Label: "Story", Offset: 12}}, "(Story=ch001:First.)"},
		{"far fewer names than headings", many, list(many, "Cover", "Table of Contents=<h2>", "Start=<h2>"),
			"(Cover=ch001:Cover)(Table of Contents=ch002:No.2)(Start=ch002:No.2)(No.2=ch002:No.2)" + headings},
		{"a place below a heading", maps, list(maps, "Cover", "Map of No.4=<p>Map"),
			"(Cover=ch001:Cover)(No.2=ch002:No.2)(No.3=ch003:No.3)(No.4=ch004:No.4)(Map of No.4=ch004:Map)(No.5=ch005:No.5)(No.6=ch006:Motto)(No.7=ch007:No.7)(No.8=ch008:No.8)(No.9=ch009:No.9)"},
		{"a heading, and a place below it", maps, list(maps, "The Pier=<h2>No.4", "Map"),
			"(No.2=ch002:No.2)(No.3=ch003:No.3)(No.4 – The Pier=ch004:No.4)(Map=ch004:Map)(No.5=ch005:No.5)(No.6=ch006:Motto)(No.7=ch007:No.7)(No.8=ch008:No.8)(No.9=ch009:No.9)"},
		{"a place above a heading", maps, list(maps, "Cover", "Motto"),
			"(Cover=ch001:Cover)(No.2=ch002:No.2)(No.3=ch003:No.3)(No.4=ch004:No.4)(No.5=ch005:No.5)(Motto=ch006:Motto)(No.6=ch006:Motto)(No.7=ch007:No.7)(No.8=ch008:No.8)(No.9=ch009:No.9)"},
		{"headings that the list has, one of them with more words and one below it", maps, list(maps, "Start=<h2>No.2", "Part 1, No.2=<h2>No.2", "No.4=<p>Map"),
			"(Start=ch002:No.2)(Part 1, No.2=ch002:No.2)(No.3=ch003:No.3)(No.4=ch004:Map)(No.5=ch005:No.5)(No.6=ch006:Motto)(No.7=ch007:No.7)(No.8=ch008:No.8)(No.9=ch009:No.9)"},
		{"a cover, a list and a start", five, list(five, "Cover", "Contents", "Start=<h2>"), "(Cover=ch001:Cover)(Contents=ch004:Contents)" + theFive},
		{"a cover, a start and an end", five, list(five, "Cover", "Start=<h2>", "About"), "(Cover=ch001:Cover)" + theFive},
		{"a name for every page before the start", five, list(five, "Cover", "Rights", "Thanks", "Contents", "Start=<h2>"),
			"(Cover=ch001:Cover)(Rights=ch002:Rights)(Thanks=ch003:Thanks)(Contents=ch004:Contents)" + theFive},
		{"parts whose sections have the same headings", sections, list(sections, "Pier", "Boats", "Lamp"), "(Pier=ch001:Pier)(Boats=ch005:Boats)(Lamp=ch009:Lamp)"},
		{"parts whose chapters go on counting", chapters, list(chapters, "Pier", "Boats", "Lamp"), theChapters},
		{"all chapters, which have no headings, but not what is around them", bold, list(bold, "One", "Two", "Three"),
			"(Rights=ch001:Rights)(Thanks=ch002:Thanks)(One=ch003:One)(Two=ch004:Two)(Three=ch005:Three)(Author=ch006:Author)(Newsletter=ch007:Newsletter)"},
		{"better names than the headings, but not for the notes", numbered, list(numbered, "The Pier=<h2>1", "The Lamp=<mbp:pagebreak/><h2>2"),
			"(1 – The Pier=ch001:1)(2 – The Lamp=ch002:2)(Notes 1=ch003:Notes)(Notes 2=ch004:Notes)(Index=ch005:Index)"},
		{"several chapters in one page, but not what comes after it", together, list(together, "One", "Two", "Three"),
			"(Boats=ch001:Boats)(One=ch001:One)(Two=ch001:Two)(Three=ch001:Three)(Thanks=ch002:Thanks)(Author=ch003:Author)"},
		{"a heading that has no name, and pages without headings", notes, list(notes, "First", "Second"), "(First=ch001:First.)(Second=ch002:Second.)"},
		{"half as many names as headings", many, entries{{Label: "I", Offset: strings.Index(many, "<h2>No.2")}, {Label: "II", Offset: strings.Index(many, "<h2>No.4")}, {Label: "III", Offset: strings.Index(many, "<h2>No.6")}, {Label: "IV", Offset: strings.Index(many, "<h2>No.8")}},
			"(I=ch002:No.2)(II=ch004:No.4)(III=ch006:No.6)(IV=ch008:No.8)"},
	} {
		files, _, findings, err := Convert(testbooks.MOBI(testbooks.MOBISpec{Title: "T", HTML: c.markup, TOC: c.toc}))
		if err != nil || len(findings) > 0 {
			t.Errorf("%s: %v, %v", c.name, err, findings)
			continue
		}
		if got := contents(t, files); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}

	// A place counts bytes, and a file can have other letters than UTF-8.
	latin := func(s string) string { return strings.ReplaceAll(s, "é", "\xe9") }
	spec := testbooks.MOBISpec{Title: "T", HTML: latin(plain), TOC: entries{{Label: latin("Préface"), Offset: at("<p><b>Pre")}, {Label: latin("Entrée"), Offset: at("<p><b>TWO") - 1}}}
	data := testbooks.MOBI(spec)
	first := int(binary.BigEndian.Uint32(data[78:]))
	put32(data, first+28, 1252)
	if files, _, _, err := Convert(data); err != nil {
		t.Error(err)
	} else if got, want := contents(t, files), "(Préface=ch001:Preface)(Entrée=ch003:TWO)"; got != want {
		t.Errorf("windows-1252: %s, want %s", got, want)
	}

	// A damaged list is worth a word, but the book is there. Zero is no place
	// for a list, but some programs may well write it.
	spec = testbooks.MOBISpec{Title: "T", HTML: headed, TOC: entries{{Label: "A", Offset: strings.Index(headed, "<h1>")}, {Label: "B", Offset: strings.Index(headed, "<h2>")}}}
	for name, c := range map[string]struct {
		change func(data []byte)
		want   string
		code   string
	}{
		"an undamaged list": {func(data []byte) {}, "(A=ch001:Un)(B=ch002:Deux)", ""},
		"a damaged list":    {func(data []byte) { copy(data[bytes.Index(data, []byte("TAGX")):], "XXXX") }, "(Un=ch001:Un)(Deux=ch002:Deux)", "MOBI-012"},
		"no such record":    {func(data []byte) { put32(data, int(binary.BigEndian.Uint32(data[78:]))+244, 1<<20) }, "(Un=ch001:Un)(Deux=ch002:Deux)", "MOBI-012"},
		"record 0":          {func(data []byte) { put32(data, int(binary.BigEndian.Uint32(data[78:]))+244, 0) }, "(Un=ch001:Un)(Deux=ch002:Deux)", ""},
		"a header that is too short for it": {func(data []byte) { put32(data, int(binary.BigEndian.Uint32(data[78:]))+20, 0xE4) },
			"(Un=ch001:Un)(Deux=ch002:Deux)", ""},
	} {
		data := testbooks.MOBI(spec)
		c.change(data)
		files, _, findings, err := Convert(data)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		code := ""
		for _, f := range findings {
			code += f.Code
		}
		if got := contents(t, files); got != c.want || code != c.code {
			t.Errorf("%s: %s and %q, want %s and %q", name, got, code, c.want, c.code)
		}
	}
}

// TestBothNames: a page's heading and its name in the list of contents are only
// joined if neither says all that the other does.
func TestBothNames(t *testing.T) {
	for _, c := range [][3]string{
		{"1", "The Pier", "1 – The Pier"},
		{"I", "In the Beginning", "I – In the Beginning"},
		{"In the Beginning", "I", "In the Beginning – I"},
		{"The Pier", "the pier", "the pier"},
		{"CHAPTER 1", "Chapter 1: The Pier", "Chapter 1: The Pier"},
		{"Chapter 1. The Pier", "“The Pier”", "Chapter 1. The Pier"},
		{"", "The Pier", "The Pier"},
		{"* * *", "The Pier", "The Pier"},
		{"The Pier", "* * *", "The Pier"},
	} {
		if got := bothNames(c[0], c[1]); got != c[2] {
			t.Errorf("%q and %q: %q, want %q", c[0], c[1], got, c[2])
		}
	}
}

// TestSeveralPages: some files hold several pages one after the other, each
// with a head and a body of its own.
func TestSeveralPages(t *testing.T) {
	const two = `<html><head><title>Hidden</title></head><body bgcolor="white"><h1>Two</h1><p>Second.</p></body></html>`
	markup := func(place int) string {
		return `<?xml version="1.0"?><!DOCTYPE html><html><head><title>Hidden</title></head><body><h1>One</h1><p><a filepos=` + fmt.Sprintf("%010d", place) + `>First.</a></p></body></html>` + two + `<p>After.</p>`
	}
	for name, place := range map[string]int{"the page": strings.Index(markup(0), two), "its head": strings.Index(markup(0), two) + 20, "its heading": strings.Index(markup(0), "<h1>Two")} {
		files, _, _, err := Convert(textFile(markup(place), nil))
		if err != nil {
			t.Fatal(err)
		}
		text := body(t, files, "OEBPS/text/ch001.xhtml")
		if got, want := strings.Join(strings.Fields(tagRE.ReplaceAllString(text, " ")), " "), "One First. Two Second. After."; got != want {
			t.Errorf("a link to %s: the page says %q, want %q", name, got, want)
		}
		if mark := fmt.Sprintf(`<a id="filepos%d"></a>`, place); !strings.Contains(text, mark+"<h1>Two") {
			t.Errorf("a link to %s: no %s before the heading in %s", name, mark, text)
		}
		if regexp.MustCompile(`(?i)<(/?(html|body|head)\b|[?!])`).MatchString(text) {
			t.Errorf("a page in a page: %s", text)
		}
	}
	// A head that has no end ends where the body begins.
	files, _, _, err := Convert(textFile(`<html><head><title>Hidden</title><body><p>One.</p></body></html>`+two, nil))
	if err != nil {
		t.Fatal(err)
	}
	if text := body(t, files, "OEBPS/text/ch001.xhtml"); strings.Contains(text, "Hidden") || !strings.Contains(text, "One.") || !strings.Contains(text, "Second.") {
		t.Errorf("a head without an end: %s", text)
	}
}

// A chapter's title is plain text in the list of contents.
func TestChapterTitles(t *testing.T) {
	files, _, _, err := Convert(testbooks.MOBI(testbooks.MOBISpec{Title: "Small &amp; Large&copy", Author: "Mara &amp; Tom",
		HTML: "<h2>Tom &amp; Jerry&#8217;s<br/>first&nbsp;<i>day</i></h2><p>Night.</p>"}))
	if err != nil {
		t.Fatal(err)
	}
	if page := string(files.Get("OEBPS/text/ch001.xhtml")); !strings.Contains(page, "<title>Tom &amp; Jerry’s first day</title>") {
		t.Errorf("the page is %s", page)
	}
	if nav := string(files.Get("OEBPS/nav.xhtml")); !strings.Contains(nav, ">Tom &amp; Jerry’s first day</a>") {
		t.Errorf("the contents are %s", nav)
	}
	if opf := string(files.Get("OEBPS/content.opf")); !strings.Contains(opf, "<dc:title>Small &amp; Large&amp;copy</dc:title>") || !strings.Contains(opf, ">Mara &amp; Tom</dc:creator>") {
		t.Errorf("the package document is %s", opf)
	}
}

func FuzzConvert(f *testing.F) {
	img := []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;")
	f.Add(testbooks.MOBI(testbooks.MOBISpec{Title: "Title", Author: "Ada", ASIN: "B000000001", CoverIdx: 1, Images: [][]byte{img},
		HTML: `<html><head><guide><reference type="toc" filepos=0000000100 /></guide></head><body><h1>One</h1><p>Text <img recindex="1"/></p><mbp:pagebreak/><p><a filepos=0000000012>two</a></p></body></html>`,
		TOC:  []testbooks.KindleEntry{{Label: "One", Offset: 80}, {Label: "Two", Offset: 150, Parent: 1}}}))
	f.Add(huffFile("\xfe\xff\xfd", huffTable(), phrases("=ab", "\xff\xff", "=<p>c</p>")))
	f.Add(textFile("<p>x</p><mbp:pagebreak/><p filepos=1>y</p>", nil))
	f.Add(testbooks.KF8(testbooks.KF8Spec{Title: "Title", Author: "Ada", CoverIdx: 1, Resources: [][]byte{img, testbooks.KindleFont([]byte("OTTO font"))},
		Flows: []string{"p { src: url(" + testbooks.KindleEmbed(2) + ") }", `<svg><image href="` + testbooks.KindleEmbed(1) + `"/></svg>`},
		TOC:   []testbooks.KindleEntry{{Label: "One"}, {Label: "Two", Fragment: 1, Offset: 3, Parent: 1}},
		Pages: []testbooks.KF8Page{page8(`<h1 aid="1">One</h1><a href="` + testbooks.KindlePos(1, 4) + `">two</a>`), page8("<p>Two</p>", `<img src="`+testbooks.KindleFlow(2, "image/svg+xml")+`"/>`)}}))
	f.Add(testbooks.Hybrid(testbooks.MOBISpec{Title: "Title", HTML: "<p>Older</p>"}, testbooks.KF8Spec{Title: "Title", Resources: [][]byte{img}, Pages: []testbooks.KF8Page{page8(`<p>Newer</p><img src="` + testbooks.KindleEmbed(1) + `"/>`)}}))
	f.Fuzz(func(t *testing.T, data []byte) {
		files, _, _, err := Convert(data)
		var rej *model.Reject
		if err != nil {
			if !errors.As(err, &rej) {
				t.Fatalf("not a message for the user: %v", err)
			}
			return
		}
		if len(files.Order) > epub.DefaultLimits.MaxEntries {
			t.Fatalf("%d files", len(files.Order))
		}
	})
}
