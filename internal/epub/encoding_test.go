package epub

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/unicode"

	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
)

// TestWrongEncoding: some chapters say that they are UTF-8, and are not, or
// not everywhere. A reader would show an error; here, no letter is lost.
func TestWrongEncoding(t *testing.T) {
	in := func(e encoding.Encoding, s string) string {
		out, err := e.NewEncoder().String(s)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	const (
		utf8Says  = `<?xml version="1.0" encoding="utf-8"?>`
		latinSays = `<?xml version="1.0" encoding="iso-8859-1"?>`
		text      = "Café “naïve” — it’s é"
		odd       = " caf\xe9 \x93x\x94"
	)
	page := func(first, head, body string) string {
		return first + `<html xmlns="http://www.w3.org/1999/xhtml"><head>` + head + `<title>T</title></head><body><p>` + body + `</p></body></html>`
	}
	for _, c := range []struct {
		name, chapter, want string
		codes               []string
	}{
		{"UTF-8", page(utf8Says, "", text), text, nil},
		{"windows-1252 that says UTF-8", in(charmap.Windows1252, page(utf8Says, "", text)), text, []string{"EPUB-012"}},
		{"windows-1252 with the mark of UTF-8", "\xef\xbb\xbf" + in(charmap.Windows1252, page("", "", text)), text, []string{"EPUB-012"}},
		{"windows-1252 with a meta tag that says UTF-8", in(charmap.Windows1252, page("", `<meta charset="utf-8"/>`, text)), text, []string{"EPUB-012"}},
		{"capital letters before marks", in(charmap.Windows1252, page(utf8Says, "", "“CAFÉ” — “CAFÉ—”")), "“CAFÉ” — “CAFÉ—”", []string{"EPUB-012"}},
		{"UTF-8 with odd letters", page(utf8Says, "", text+odd), text + " café “x”", []string{"EPUB-030"}},
		{"UTF-8 with odd letters that says nothing", page("", "", text+odd), text + " café “x”", []string{"EPUB-030"}},
		{"UTF-8 with odd letters that says Latin-1", page(latinSays, "", text+odd), text + " café “x”", []string{"EPUB-030"}},
		{"as many odd letters as others", page(utf8Says, "", "é caf\xe9"), "é café", []string{"EPUB-030"}},
		{"UTF-8 with an odd letter, and an old meta tag", page(utf8Says, `<meta http-equiv="Content-Type" content="text/html; charset=gb2312"/>`, "他慢慢地走过了那条小路，看见远处的灯光。\xe9"), "他慢慢地走过了那条小路，看见远处的灯光。é", []string{"EPUB-030"}},
		{"UTF-8 with an odd letter, and only an old meta tag", page("", `<meta charset="windows-1251"/>`, "Все счастливые семьи похожи друг на друга.\xe9"), "Все счастливые семьи похожи друг на друга.é", []string{"EPUB-030"}},
		{"UTF-8 with an odd letter that says Latin-2", page(`<?xml version="1.0" encoding="iso-8859-2"?>`, "", "Zażółć gęślą jaźń, powiedział.\xe9"), "Zażółć gęślą jaźń, powiedział.é", []string{"EPUB-030"}},
		{"Russian that says so in a meta tag only", in(charmap.Windows1251, page("", `<meta charset="windows-1251"/>`, "Все «счастливые» семьи")), "Все «счастливые» семьи", []string{"EPUB-012"}},
		{"Polish that says so in a meta tag only", in(charmap.ISO8859_2, page(utf8Says, `<meta charset="iso-8859-2"/>`, "Zażółć gęślą jaźń")), "Zażółć gęślą jaźń", []string{"EPUB-012"}},
		{"Japanese that says so in a meta tag only", in(japanese.ShiftJIS, page(utf8Says, `<meta charset="shift_jis"/>`, "つつじのつぼみがひとつ")), "つつじのつぼみがひとつ", []string{"EPUB-012"}},
		{"Japanese that says so", in(japanese.EUCJP, page(`<?xml version="1.0" encoding="EUC-JP"?>`, "", "そのところにいたのは")), "そのところにいたのは", []string{"EPUB-012"}},
		{"Chinese that says so in a meta tag only", in(simplifiedchinese.GBK, page(utf8Says, `<meta http-equiv="Content-Type" content="text/html; charset=gb2312"/>`, "中文书")), "中文书", []string{"EPUB-012"}},
		{"windows-1252 that says UTF-16", in(charmap.Windows1252, page(`<?xml version="1.0" encoding="UTF-16"?>`, "", text)), text, []string{"EPUB-012"}},
		{"windows-1252 that says UTF-16, the other way round", in(charmap.Windows1252, page(`<?xml version="1.0" encoding="utf-16be"?>`, "", text)), text, []string{"EPUB-012"}},
		{"windows-1252 that says what no page is in", in(charmap.Windows1252, page("", `<meta charset="iso-2022-kr"/>`, text)), text, []string{"EPUB-012"}},
		{"UTF-8 with odd letters that says UTF-16", page(`<?xml version="1.0" encoding="UTF-16"?>`, "", text+odd), text + " café “x”", []string{"EPUB-030"}},
		{"Chinese that says UTF-16, and more in a meta tag", in(simplifiedchinese.GBK, page(`<?xml version="1.0" encoding="UTF-16"?>`, `<meta charset="gb2312"/>`, "中文书")), "中文书", []string{"EPUB-012"}},
		{"UTF-16 without a mark", in(unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM), page(`<?xml version="1.0" encoding="utf-16"?>`, "", text)), text, []string{"EPUB-012"}},
		{"UTF-16 without a mark, the other way round", in(unicode.UTF16(unicode.BigEndian, unicode.IgnoreBOM), page(`<?xml version="1.0" encoding="utf-16"?>`, "", text)), text, []string{"EPUB-012"}},
	} {
		d, findings, err := SanitizeDoc("OEBPS/ch1.xhtml", []byte(c.chapter), nil)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		var codes []string
		for _, f := range findings {
			codes = append(codes, f.Code)
		}
		if !slices.Equal(d.Paragraphs, []string{c.want}) || !slices.Equal(codes, c.codes) {
			t.Errorf("%s: %q and %q, want %q and %q", c.name, d.Paragraphs, codes, c.want, c.codes)
		}
	}

	// The same is true of the package document and the lists of contents.
	n, err := ParseXML([]byte(in(charmap.Windows1252, utf8Says+`<title>Café</title>`)))
	if err != nil || strings.TrimSpace(n.Text()) != "Café" {
		t.Errorf("a title: %v, %v", n, err)
	}
}

// TestOwnEntities: a page can declare short names for characters of its own.
// HTML knows nothing like it.
func TestOwnEntities(t *testing.T) {
	const doctype = `<!DOCTYPE html PUBLIC "-//W3C//DTD XHTML 1.1//EN" "http://www.w3.org/TR/xhtml11/DTD/xhtml11.dtd"`
	const page = `><html xmlns="http://www.w3.org/1999/xhtml"><head><title>T &D;</title><link rel="stylesheet" href="a.css"/></head><body><p title="&D;">a &D; b</p><p>`
	const end = `</p></body></html>`
	for name, c := range map[string]struct {
		subset, text, want string
	}{
		"a character":                 {`<!ENTITY D "&#8212;">`, "x", "x"},
		"words, and hexadecimal":      {`<!ENTITY D '&#x2014;'> <!ENTITY who "Ada &#38; Bo">`, "&who; [1]> it's", "Ada & Bo [1]> it's"},
		"brackets inside":             {`<!-- it's ]> --> <!ENTITY D "&#8212;"> <!ENTITY end ']>'>`, "&end;", "]>"},
		"declared twice":              {`<!ENTITY D "&#8212;"> <!ENTITY D "no">`, "x", "x"},
		"a name that HTML knows":      {`<!ENTITY D "&#8212;"> <!ENTITY eacute "no"> <!ENTITY lt "&#38;#60;">`, "&eacute;&lt;", "é<"},
		"a name that begins like one": {`<!ENTITY D "&#8212;"> <!ENTITY copyright "© 2020"> <!ENTITY notes "ff.">`, "&copyright; &notes;", "© 2020 ff."},
		"files, markup and nesting":   {`<!ENTITY D "&#8212;"> <!ENTITY f SYSTEM "file:///etc/passwd"> <!ENTITY m "<b>no</b>"> <!ENTITY n "&D;&D;"> <!ENTITY % p SYSTEM "http://example.com/a.dtd"> %p;`, "&f; &m; &n;", "&f; &m; &n;"},
	} {
		d := checkChapter(t, `<?xml version="1.0"?>`+"\n<!-- a page -->\n"+doctype+" [\n"+c.subset+"\n]\n"+page+c.text+end)
		if want := []string{"a — b", c.want}; !slices.Equal(d.Paragraphs, want) || d.Title != "T —" || len(d.Styles) != 1 || !strings.Contains(string(d.Bytes), `title="—"`) {
			t.Errorf("%s: %q, want %q, in %s", name, d.Paragraphs, want, d.Bytes)
		}
	}
	// A quote does not end the attribute that it is in.
	if d := checkChapter(t, doctype+` [<!ENTITY D '"'>]`+page+end); !strings.Contains(string(d.Bytes), `title="&#34;"`) || d.Title != `T "` {
		t.Errorf("a quote: %s", d.Bytes)
	}
	// No page without such names loses a word, even an odd one.
	for _, text := range []string{"[ &lt;!ENTITY D \"x\"&gt; ]&gt; &D;", "a ]> b"} {
		if d := checkChapter(t, doctype+page+text+end); len(d.Paragraphs) != 2 || d.Paragraphs[0] != "a &D; b" {
			t.Errorf("without a list: %q in %s", d.Paragraphs, d.Bytes)
		}
	}
	// A short name can stand for a long text, but not again and again.
	testbooks.Within(t, 10*time.Second, func() {
		chapter := doctype + ` [<!ENTITY D "` + strings.Repeat("long ", 10_000) + `">]` + page + strings.Repeat("&D;", 100_000) + end
		d, _, err := SanitizeDoc("OEBPS/ch1.xhtml", []byte(chapter), nil)
		if err != nil || len(d.Bytes) > 3<<20 || bytes.Contains(d.Bytes, []byte("ENTITY")) {
			t.Errorf("a long text again and again: %d bytes, %v", len(d.Bytes), err)
		}
	})
}
