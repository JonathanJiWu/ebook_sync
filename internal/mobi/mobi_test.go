package mobi

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"regexp"
	"runtime"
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
// title and no pictures. change sets what a test is about.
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
	good := testbooks.MOBI(testbooks.MOBISpec{Title: "Title", Author: "Ada", HTML: `<html><body><p>One <img recindex="1"/> <a filepos=0000000012>two</a></p></body></html>`, Images: [][]byte{img}, CoverIdx: 1})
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

// A chapter's title is plain text in the list of contents.
func TestChapterTitles(t *testing.T) {
	files, _, _, err := Convert(testbooks.MOBI(testbooks.MOBISpec{Title: "Small &amp; Large", Author: "Mara &amp; Tom",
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
	if opf := string(files.Get("OEBPS/content.opf")); !strings.Contains(opf, "<dc:title>Small &amp; Large</dc:title>") || !strings.Contains(opf, ">Mara &amp; Tom</dc:creator>") {
		t.Errorf("the package document is %s", opf)
	}
}

func FuzzConvert(f *testing.F) {
	img := []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;")
	f.Add(testbooks.MOBI(testbooks.MOBISpec{Title: "Title", Author: "Ada", ASIN: "B000000001", CoverIdx: 1, Images: [][]byte{img},
		HTML: `<html><head><guide><reference type="toc" filepos=0000000100 /></guide></head><body><h1>One</h1><p>Text <img recindex="1"/></p><mbp:pagebreak/><p><a filepos=0000000012>two</a></p></body></html>`}))
	f.Add(huffFile("\xfe\xff\xfd", huffTable(), phrases("=ab", "\xff\xff", "=<p>c</p>")))
	f.Add(textFile("<p>x</p><mbp:pagebreak/><p filepos=1>y</p>", nil))
	f.Add(testbooks.KF8(testbooks.KF8Spec{Title: "Title", Author: "Ada", CoverIdx: 1, Resources: [][]byte{img, testbooks.KindleFont([]byte("OTTO font"))},
		Flows: []string{"p { src: url(" + testbooks.KindleEmbed(2) + ") }", `<svg><image href="` + testbooks.KindleEmbed(1) + `"/></svg>`},
		TOC:   []testbooks.KF8Entry{{Label: "One"}, {Label: "Two", Fragment: 1, Offset: 3, Parent: 1}},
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
