// Package txt turns plain-text books into EPUB 3: it detects the encoding,
// reflows hard-wrapped lines and finds chapters.
package txt

import (
	"bytes"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/saintfish/chardet"
	"golang.org/x/net/html/charset"
	xunicode "golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"

	"github.com/JonathanJiWu/ebook_sync/internal/epub"
	"github.com/JonathanJiWu/ebook_sync/internal/model"
)

// ConfidenceThreshold is the minimum detector confidence for publishing a TXT
// book without asking the user to confirm its encoding.
const ConfidenceThreshold = 0.8

// Result is a converted TXT book.
type Result struct {
	Files      *epub.Files
	Encoding   string
	Confidence float64
	Confirmed  bool
	Strategy   string // headings, separators, fixed_size
	Reflowed   bool
	Candidates []string // other plausible encodings, best first
	Findings   []model.Finding
}

// Detect returns the encoding of a text file, its confidence and alternatives.
func Detect(b []byte) (string, float64, []string) {
	switch {
	case bytes.HasPrefix(b, []byte{0xEF, 0xBB, 0xBF}):
		return "utf-8", 1, nil
	case bytes.HasPrefix(b, []byte{0xFF, 0xFE}):
		return "utf-16le", 1, nil
	case bytes.HasPrefix(b, []byte{0xFE, 0xFF}):
		return "utf-16be", 1, nil
	}
	if utf8.Valid(b) {
		return "utf-8", 1, nil
	}
	sample := b
	if len(sample) > 256<<10 {
		sample = sample[:256<<10]
	}
	results, err := chardet.NewTextDetector().DetectAll(sample)
	if err != nil || len(results) == 0 {
		return "windows-1252", 0, nil
	}
	sort.SliceStable(results, func(i, j int) bool { return results[i].Confidence > results[j].Confidence })
	var cands []string
	best := ""
	conf := 0.0
	for _, r := range results {
		name := normalizeCharset(r.Charset)
		if name == "" {
			continue
		}
		if best == "" {
			best, conf = name, float64(r.Confidence)/100
			continue
		}
		if !contains(cands, name) && name != best && len(cands) < 4 {
			cands = append(cands, name)
		}
	}
	if best == "" {
		return "windows-1252", 0, nil
	}
	return best, conf, cands
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func normalizeCharset(name string) string {
	n := strings.ToLower(name)
	switch n {
	case "gb-18030":
		n = "gb18030"
	case "iso-8859-8-i":
		n = "iso-8859-8"
	}
	if _, canon := charset.Lookup(n); canon != "" {
		return canon
	}
	return ""
}

// Decode converts b from the named encoding to UTF-8.
func Decode(b []byte, enc string) (string, error) {
	switch enc {
	case "utf-8":
		b = bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF})
		return strings.ToValidUTF8(string(b), "�"), nil
	case "utf-16le", "utf-16be":
		end := xunicode.LittleEndian
		if enc == "utf-16be" {
			end = xunicode.BigEndian
		}
		out, _, err := transform.Bytes(xunicode.UTF16(end, xunicode.UseBOM).NewDecoder(), b)
		return string(out), err
	}
	e, _ := charset.Lookup(enc)
	if e == nil {
		return "", fmt.Errorf("unknown encoding %q", enc)
	}
	out, _, err := transform.Bytes(e.NewDecoder(), b)
	return string(out), err
}

var (
	headingRE = regexp.MustCompile(`(?i)^\s*((chapter|part|book|section)\s+([0-9]+|[ivxlcdm]+|[a-z-]+)\b.{0,80}|(prologue|epilogue|introduction|preface|foreword|afterword|interlude)\b.{0,60}|第\s*[0-9一二三四五六七八九十百千零〇两]+\s*[章回节卷部].{0,40})\s*$`)
	romanRE   = regexp.MustCompile(`^\s*([IVXLC]{1,7})\.?\s*$`)
	numberRE  = regexp.MustCompile(`^\s*([0-9]{1,3})\.?\s*$`)
	sepRE     = regexp.MustCompile(`^\s*([*#~=_-]\s*){3,}\s*$`)
)

type block struct {
	lines []string
}

// Convert builds an EPUB from a TXT file. encOverride, if set, is the
// encoding the user confirmed.
func Convert(data []byte, filename, encOverride string) (*Result, error) {
	res := &Result{}
	if encOverride != "" {
		res.Encoding, res.Confidence, res.Confirmed = strings.ToLower(encOverride), 1, true
	} else {
		res.Encoding, res.Confidence, res.Candidates = Detect(data)
	}
	text, err := Decode(data, res.Encoding)
	if err != nil {
		return nil, model.Rejectf("TXT-001", model.RejectDamaged, "This text file cannot be decoded as %s.", res.Encoding)
	}
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	text = strings.ReplaceAll(text, "\f", "\n\n")
	if strings.TrimSpace(text) == "" {
		return nil, model.Rejectf("TXT-002", model.RejectDamaged, "This text file is empty.")
	}
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	// Paragraph blocks: blank-line separated, unless the file has (almost)
	// no blank lines, in which case every line is a paragraph.
	blank := 0
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			blank++
		}
	}
	var blocks []block
	if float64(blank) > 0.05*float64(len(lines)) {
		var cur block
		for _, l := range lines {
			if strings.TrimSpace(l) == "" {
				if len(cur.lines) > 0 {
					blocks = append(blocks, cur)
					cur = block{}
				}
				continue
			}
			cur.lines = append(cur.lines, l)
		}
		if len(cur.lines) > 0 {
			blocks = append(blocks, cur)
		}
	} else {
		for _, l := range lines {
			if strings.TrimSpace(l) != "" {
				blocks = append(blocks, block{lines: []string{l}})
			}
		}
	}
	// Decide whether multi-line blocks are hard-wrapped prose.
	long, multi := 0, 0
	for _, bl := range blocks {
		if len(bl.lines) < 2 {
			continue
		}
		multi++
		n := 0
		for _, l := range bl.lines[:len(bl.lines)-1] {
			if utf8.RuneCountInString(strings.TrimSpace(l)) >= 45 {
				n++
			}
		}
		if n*2 >= len(bl.lines)-1 {
			long++
		}
	}
	res.Reflowed = multi > 0 && long*2 >= multi
	type para struct {
		html    string
		heading bool
		sep     bool
		text    string
	}
	var paras []para
	for _, bl := range blocks {
		first := strings.TrimSpace(bl.lines[0])
		if len(bl.lines) == 1 && sepRE.MatchString(first) {
			paras = append(paras, para{sep: true})
			continue
		}
		if len(bl.lines) <= 2 && isHeading(first) {
			t := strings.TrimSpace(strings.Join(bl.lines, " "))
			paras = append(paras, para{heading: true, text: t, html: epub.EscapeText(t)})
			continue
		}
		var h string
		if res.Reflowed || len(bl.lines) == 1 {
			parts := make([]string, len(bl.lines))
			for i, l := range bl.lines {
				parts[i] = strings.TrimSpace(l)
			}
			h = epub.EscapeText(strings.Join(parts, " "))
		} else {
			parts := make([]string, len(bl.lines))
			for i, l := range bl.lines {
				parts[i] = epub.EscapeText(strings.TrimSpace(l))
			}
			h = strings.Join(parts, "<br/>")
		}
		paras = append(paras, para{html: h, text: first})
	}
	headings, seps := 0, 0
	for _, p := range paras {
		if p.heading {
			headings++
		}
		if p.sep {
			seps++
		}
	}
	title, author := textMeta(lines, filename)
	var chapters []epub.GenChapter
	var body strings.Builder
	chTitle := ""
	size := 0
	flush := func(force bool) {
		if body.Len() == 0 && !force {
			return
		}
		chapters = append(chapters, epub.GenChapter{Title: chTitle, Body: body.String()})
		body.Reset()
		chTitle = ""
		size = 0
	}
	switch {
	case headings >= 2:
		res.Strategy = "headings"
	case seps >= 2:
		res.Strategy = "separators"
	default:
		res.Strategy = "fixed_size"
	}
	section := 0
	for _, p := range paras {
		switch {
		case p.heading && res.Strategy == "headings":
			flush(false)
			chTitle = p.text
			body.WriteString("<h1>" + p.html + "</h1>\n")
		case p.sep && res.Strategy == "separators":
			flush(false)
		case p.sep:
			body.WriteString("<hr class=\"scene\"/>\n")
		case p.heading:
			body.WriteString("<h2>" + p.html + "</h2>\n")
		default:
			if chTitle == "" && res.Strategy != "headings" && body.Len() == 0 {
				section++
				chTitle = fmt.Sprintf("Part %d", section)
			}
			body.WriteString("<p>" + p.html + "</p>\n")
			size += len(p.html)
			if size > 150<<10 {
				flush(false)
			}
		}
	}
	flush(false)
	if len(chapters) == 0 {
		return nil, model.Rejectf("TXT-002", model.RejectDamaged, "This text file is empty.")
	}
	if res.Strategy == "headings" && chapters[0].Title == "" {
		chapters[0].Title = "Opening"
	}
	authors := []string{}
	if author != "" {
		authors = append(authors, author)
	}
	res.Files = epub.Generate(epub.GenBook{Title: title, Authors: authors, Language: "", Chapters: chapters})
	if !res.Confirmed && res.Confidence < ConfidenceThreshold {
		res.Findings = append(res.Findings, model.NewFinding("TXT-003", model.SevWarn, "", "The text encoding looks like %s, but only with %.0f%% confidence; please confirm it before the book is sent.", res.Encoding, res.Confidence*100))
	}
	return res, nil
}

func isHeading(s string) bool {
	if utf8.RuneCountInString(s) > 90 {
		return false
	}
	return headingRE.MatchString(s) || romanRE.MatchString(s) || numberRE.MatchString(s)
}

var (
	headerRE = regexp.MustCompile(`(?i)^(title|author)\s*:\s*(\S.*)$`)
	byRE     = regexp.MustCompile(`(?i)^by\s+(\S.*)$`)
	seriesRE = regexp.MustCompile(`\([^()]*\d\s*\)$`) // "Title (Series #2)"
)

// textMeta finds the title and author (plan section 4.7): a header block
// ("Title:", "Author:"), then the file name, then a title page (a first line
// followed by "by Author"). A file name "A - B" is read as "Author - Title"
// unless the opening lines or a "(Series #2)" on the left show that it is
// "Title - Author".
func textMeta(lines []string, filename string) (title, author string) {
	var opening []string
	for _, l := range lines {
		if t := strings.TrimSpace(l); t != "" {
			opening = append(opening, t)
			if len(opening) == 40 {
				break
			}
		}
	}
	for _, l := range opening {
		if m := headerRE.FindStringSubmatch(l); m != nil {
			if v := clip(m[2]); strings.EqualFold(m[1], "title") && title == "" {
				title = v
			} else if strings.EqualFold(m[1], "author") && author == "" {
				author = v
			}
		}
	}
	if title != "" {
		return title, author
	}
	var pageTitle, pageAuthor string
	if len(opening) >= 2 && utf8.RuneCountInString(opening[0]) <= 120 && !isHeading(opening[0]) {
		if m := byRE.FindStringSubmatch(opening[1]); m != nil {
			pageTitle, pageAuthor = clip(opening[0]), clip(m[1])
		}
	}
	stem := fileStem(filename)
	if l, r, ok := strings.Cut(stem, " - "); ok && norm(l) != "" && norm(r) != "" {
		l, r = strings.TrimSpace(l), strings.TrimSpace(r)
		top := map[string]bool{}
		for _, o := range opening[:min(len(opening), 8)] {
			if m := byRE.FindStringSubmatch(o); m != nil {
				top["by "+norm(m[1])] = true
			}
		}
		first := ""
		if len(opening) > 0 {
			first = norm(opening[0])
		}
		switch {
		case top["by "+norm(r)], first == norm(l), seriesRE.MatchString(l) && !top["by "+norm(l)]:
			return l, r
		}
		return r, l
	}
	if stem == "" {
		stem = pageTitle
	}
	if stem == "" {
		stem = "Untitled"
	}
	return stem, pageAuthor
}

func fileStem(name string) string {
	base := name
	if i := strings.LastIndexAny(base, `/\`); i >= 0 {
		base = base[i+1:]
	}
	if i := strings.LastIndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	return strings.TrimSpace(strings.ReplaceAll(base, "_", " "))
}

// norm compares names: lower case, letters and digits, single spaces.
func norm(s string) string {
	var b strings.Builder
	gap := false
	for _, r := range strings.ToLower(s) {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			gap = true
			continue
		}
		if gap && b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteRune(r)
		gap = false
	}
	return b.String()
}

func clip(s string) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > 300 {
		s = string(r[:300])
	}
	return s
}
