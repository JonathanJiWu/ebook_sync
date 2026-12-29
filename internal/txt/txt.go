// Package txt turns plain-text books into EPUB 3: it detects the encoding,
// reflows hard-wrapped lines and finds chapters.
package txt

import (
	"bytes"
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/saintfish/chardet"
	"golang.org/x/net/html/charset"
	"golang.org/x/text/encoding/charmap"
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
	// The detector lists equally good ones in any order.
	slices.SortFunc(results, func(a, b chardet.Result) int {
		return cmp.Or(cmp.Compare(b.Confidence, a.Confidence), cmp.Compare(a.Charset, b.Charset))
	})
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
		if !slices.Contains(cands, name) && name != best && len(cands) < 4 {
			cands = append(cands, name)
		}
	}
	if best == "" {
		return "windows-1252", 0, nil
	}
	// The detector does not know these, and takes them for the first.
	if best == "windows-1252" {
		cands = append(cands, "windows-1250", dos, "macintosh")
	}
	return best, conf, cands
}

// dos is the encoding of western European text files made with DOS.
const dos = "ibm850"

// Sample returns up to n bytes from the first line on that is not plain
// English, for the user to see what an encoding makes of it.
func Sample(b []byte, n int) []byte {
	if i := bytes.IndexFunc(b, func(r rune) bool { return r >= utf8.RuneSelf }); i > 0 {
		b = b[1+bytes.LastIndexAny(b[:i], "\r\n"):]
	}
	return b[:min(len(b), n)]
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
	case dos:
		out, err := charmap.CodePage850.NewDecoder().Bytes(b)
		return string(out), err
	}
	e, _ := charset.Lookup(enc)
	if e == nil {
		return "", fmt.Errorf("unknown encoding %q", enc)
	}
	out, _, err := transform.Bytes(e.NewDecoder(), b)
	return string(out), err
}

// Limits of a text file.
const (
	MaxFile      = 50 << 20  // bytes (plan section 4.3)
	maxParagraph = 100 << 10 // bytes; a longer one is split
	maxPage      = 150 << 10 // bytes of text in one page file
	maxPageFile  = 1 << 20   // bytes of a page file, with its markup
	partSize     = 40_000    // characters in a part of a book without chapters, or a little more
	maxChapters  = 9000      // an EPUB can have 10,000 files
	maxLines     = 4000      // lines of verse in one paragraph
)

var empty = model.Rejectf("TXT-002", model.RejectDamaged, "This text file is empty.")

var tooLong = model.Rejectf("TXT-004", model.RejectTooLarge, "This text file is too long to be one book. Split it into parts and add them one by one.")

// Convert builds an EPUB from a TXT file. encOverride, if set, is the
// encoding the user confirmed.
func Convert(data []byte, filename, encOverride string) (*Result, error) {
	if len(data) > MaxFile {
		return nil, model.Rejectf("TXT-004", model.RejectTooLarge, "This text file has %d MB; the limit is %d MB.", (len(data)+1<<20-1)>>20, MaxFile>>20)
	}
	res := &Result{}
	if encOverride != "" {
		res.Encoding, res.Confidence, res.Confirmed = strings.ToLower(encOverride), 1, true
	} else {
		res.Encoding, res.Confidence, res.Candidates = Detect(data)
	}
	decoded, err := Decode(data, res.Encoding)
	if err != nil {
		return nil, model.Rejectf("TXT-001", model.RejectDamaged, "This text file cannot be decoded as %s.", res.Encoding)
	}
	text, binary, undecoded := clean(decoded)
	few := 10 + len(text)/1000 // plan section 4.2
	if binary > few {
		return nil, model.Rejectf("TXT-005", model.RejectUnsupported, "This file holds more than text, so it cannot be read as a TXT book.")
	}
	if (undecoded > few || res.Encoding == "windows-1252" && misread(text) > few) && !res.Confirmed {
		res.Confidence = min(res.Confidence, 0.5) // it must be another encoding
	}
	if strings.TrimSpace(text) == "" {
		return nil, empty
	}
	l := layoutOf(text)
	res.Reflowed = l.wrapped
	chapters, breaks := l.findNumbers(text)
	switch {
	case chapters >= 2 && chapters <= maxChapters:
		res.Strategy = "headings"
	case breaks >= 2 && breaks <= maxChapters:
		res.Strategy = "separators"
	default:
		res.Strategy = "fixed_size"
	}
	w := &writer{strategy: res.Strategy}
	l.walk(text, w.add)
	w.endPage()
	switch {
	case w.full():
		return nil, tooLong
	case len(w.chapters) == 0: // nothing but lines of marks
		return nil, empty
	}
	if w.chapters[0].Title == "" {
		w.chapters[0].Title = "Opening"
	}
	title, author := textMeta(text, filename)
	authors := []string{}
	if author != "" {
		authors = append(authors, author)
	}
	res.Files = epub.Generate(epub.GenBook{Title: title, Authors: authors, Language: "", Chapters: w.chapters})
	if !res.Confirmed && res.Confidence < ConfidenceThreshold {
		res.Findings = append(res.Findings, model.NewFinding("TXT-003", model.SevWarn, "", "The text encoding looks like %s, but only with %.0f%% confidence; please confirm it before the book is sent.", res.Encoding, res.Confidence*100))
	}
	return res, nil
}

// clean gives every line the same end, makes an empty line of a page break,
// and drops control characters. It counts those that only binary files have,
// and the characters that only come from decoding with the wrong encoding.
func clean(s string) (text string, binary, undecoded int) {
	var b strings.Builder
	b.Grow(len(s))
	start := 0
	for i, r := range s {
		put := ""
		switch {
		case r == '\n' && i > 0 && s[i-1] == '\r': // the line has ended already
		case r == '\r', r == '\v', r == 0x85, r == 0x2028, r == 0x2029:
			put = "\n"
		case r == '\f':
			put = "\n\n"
		case r == '\n', r == '\t':
			continue
		case r < 0x20:
			binary++
		case unicode.IsControl(r):
			undecoded++
		case r == utf8.RuneError:
			undecoded++
			continue
		case r == 0xFEFF, r == 0xFFFE, r == 0xFFFF:
		default:
			continue
		}
		b.WriteString(s[start:i])
		b.WriteString(put)
		start = i + utf8.RuneLen(r)
	}
	b.WriteString(s[start:])
	return b.String(), binary, undecoded
}

// misread counts signs that stand in the middle of a word only when a text
// from DOS or an old Mac is read as windows-1252: "pr‚sent", "grŸn".
func misread(text string) int {
	n := 0
	before, sign := ' ', false // the letter before, and whether such a sign follows it
	for _, r := range text {
		switch {
		case r < 0x80 && !sign:
		case sign && unicode.IsLetter(r):
			n++
			sign = false
		default:
			sign = unicode.IsLetter(before) && strings.ContainsRune("‚ƒ„†‡ˆ‰‹•˜™›¡¢£¤¥§¾¿€", r) ||
				unicode.IsLower(before) && strings.ContainsRune("ŠŒŽŸ", r)
		}
		before = r
	}
	return n
}

// layout is how the lines of a file make up its paragraphs.
type layout struct {
	spaced  bool // empty lines separate them
	marked  bool // if not: an indented line begins them
	wrapped bool // lines are cut at a fixed width, so they have to be joined
	edge    int  // that width, in columns

	arabic, roman kind // what a line with nothing but such a number is
}

// longLine is how many columns the lines of a paragraph have at least that
// was cut into lines (plan section 4.7). Verse has shorter ones.
const longLine = 45

// layoutOf finds out how a file is laid out.
func layoutOf(text string) layout {
	const most = 200             // columns that are told apart
	var widths [most + 1]int     // of the lines that another line of their paragraph follows
	lines, empty, gap := 0, 0, 0 // gap: empty lines since the last line
	size, long, last := 0, 0, "" // of this block: lines, long lines, the last line
	blocks, longBlocks := 0, 0   // blocks of more than one line; those made of long lines
	starts := 0                  // indented lines
	isLong := func(line string) bool { return columns(strings.TrimSpace(line), longLine) >= longLine }
	endBlock := func() {
		if size > 1 {
			blocks++
			if isLong(last) {
				long-- // the last line of a paragraph says nothing
			}
			if long*2 >= size-1 {
				longBlocks++
			}
		}
		size, long, last = 0, 0, ""
	}
	for line := range strings.SplitSeq(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			endBlock()
			gap++
			continue
		}
		if lines > 0 {
			empty += gap
		}
		gap = 0
		lines++
		if isSceneBreak(trimmed) {
			endBlock()
			continue
		}
		if indented(line) {
			starts++
		} else if size > 0 {
			widths[columns(last, most)]++
		}
		last = strings.TrimRight(line, " \t")
		size++
		if isLong(line) {
			long++
		}
	}
	endBlock()

	// Lines that were cut all end near the same column.
	followed := 0
	for _, n := range widths {
		followed += n
	}
	edge, wider := most, 0
	for ; edge > 0 && (wider+widths[edge])*20 <= followed; edge-- {
		wider += widths[edge]
	}
	near := 0
	for c := max(0, edge-15); c <= min(most, edge+5); c++ {
		near += widths[c]
	}
	even := followed > 0 && edge < most && near*10 >= followed*6

	l := layout{spaced: empty*20 > lines+empty, marked: starts*30 >= lines, edge: edge}
	if l.spaced {
		l.wrapped = even && blocks > 0 && longBlocks*2 >= blocks
	} else {
		l.wrapped = even && edge >= longLine && edge <= 100 && followed*3 >= lines
	}
	return l
}

// numbers is what is known about the lines with nothing but a number, either
// the Arabic or the Roman ones.
type numbers struct {
	count  int
	last   int
	steps  int  // those that are higher than the one before, or begin again at 1
	inside int  // those that stand inside a sentence
	long   int  // those that a chapter follows
	open   bool // the text goes on that follows the last one
	from   int  // where it began
}

// minChapter is how many characters most chapters have (plan section 4.7).
const minChapter = 1500

func (s *numbers) add(n, at int) {
	s.end(at)
	if s.count == 0 || n == 1 || n > s.last {
		s.steps++
	}
	s.count++
	s.last, s.open, s.from = n, true, at
}

func (s *numbers) end(at int) {
	if s.open && at-s.from >= minChapter {
		s.long++
	}
	s.open = false
}

// are tells what these numbers are: the beginnings of chapters, headings of
// something shorter, such as stanzas, or text, such as the numbers of pages.
func (s *numbers) are() kind {
	switch {
	case s.steps*4 < s.count*3, s.inside > 1 && s.inside*4 > s.count:
		return paragraph
	case s.long*2 < s.count:
		return subheading
	}
	return heading
}

// titles are the last lines that stood above or below a number, two for each of
// four numbers.
type titles [8][]rune

// add reports whether a line is a running title: it is like one that the last
// numbers had, or even the same.
func (t *titles) add(line string) (known, same bool) {
	title := []rune(line)
	for _, other := range t {
		known = known || alike(other, title)
		same = same || slices.Equal(other, title)
	}
	copy(t[1:], t[:])
	t[0] = title
	return known, same
}

// alike reports whether two lines have two of three letters in common, because
// scans misread some. A missing one moves those after it, so they are counted from
// the end, too.
func alike(a, b []rune) bool {
	n := 0
	for i, r := range b {
		if j := i + len(a) - len(b); i < len(a) && a[i] == r || j >= 0 && a[j] == r {
			n++
		}
	}
	return n*3 >= max(len(a), len(b))*2
}

// findNumbers finds out what the numbers on lines of their own are, and
// counts the chapters and the breaks between scenes.
func (l *layout) findNumbers(text string) (chapters, breaks int) {
	l.arabic, l.roman = number, number
	var arabic, roman numbers
	var running titles
	var asked *numbers // the text is not known yet that follows its last one
	at := 0            // how far the text was read
	end := ""          // the last line of the text so far, without those in alone
	var alone []string // the short lines after it, two at most, that can be running titles if a number follows
	var above []string // the lines above the last number that can be the end of the text
	var ends [8]string // end, as it was above the last number and those before it
	l.walk(text, func(p part) bool {
		switch p.kind {
		case sceneBreak:
			breaks++
		case heading:
			chapters++
			arabic.end(at)
			roman.end(at)
			asked = nil
		case number:
			n, isRoman := numberOf(firstWord(p.lines[0]))
			asked = &arabic
			if isRoman {
				asked = &roman
			}
			asked.add(n, at)
			above = append(above[:0], end)
			copy(ends[1:], ends[:])
			ends[0] = end
			for _, line := range alone {
				known, same := running.add(line)
				if !known {
					above = above[:0]
				}
				// The last lines of two pages can be alike, too. But the same line is a title,
				// or what every chapter ends with.
				if !same {
					above = append(above, line)
				}
			}
			alone = alone[:0]
		default:
			first, last := p.lines[0], p.lines[len(p.lines)-1]
			for _, line := range p.lines {
				at += utf8.RuneCountInString(line)
			}
			below, one, short := asked != nil, len(p.lines) == 1, columns(last, 80) < 80
			switch {
			case !below:
			case insideSentence(above, ends[1:], first):
				asked.inside++
			case strings.HasSuffix(first, ","): // "Dear Margaret,"
			case one && short:
				if known, _ := running.add(first); known {
					return true // the text comes below it
				}
			case !one && !l.spaced && columns(first, 80) < 80: // or on the next line, if it is long
				if known, _ := running.add(first); known && insideSentence(above, ends[1:], p.lines[1]) {
					asked.inside++
				}
			}
			asked = nil
			switch {
			case !short, one && below, !one && l.spaced:
				end, alone = last, alone[:0]
			case !one: // without empty lines, a title stands right below the text
				end, alone = p.lines[len(p.lines)-2], append(alone[:0], last)
			default:
				if len(alone) == 2 {
					end = alone[0]
					alone = append(alone[:0], alone[1])
				}
				alone = append(alone, last)
			}
		}
		return true
	})
	arabic.end(at)
	roman.end(at)
	l.arabic, l.roman = arabic.are(), roman.are()
	for _, s := range []numbers{arabic, roman} {
		if s.are() == heading {
			chapters += s.count
		}
	}
	return chapters, breaks
}

// insideSentence reports whether a sentence goes on from one of the last lines
// above a number to a line below it: the first has no end, and the second begins
// with a small letter. A date, a quote or a dash can begin a chapter. The lines in
// before stood above other numbers.
func insideSentence(above, before []string, below string) bool {
	next, _ := utf8.DecodeRuneInString(below)
	if !unicode.IsLetter(next) || unicode.IsUpper(next) {
		return false
	}
	// A name below a letter and "To be continued" have no end, either, but they are
	// short. A script without small letters tells less: there a date with a place, a
	// verse and what every chapter ends with have to be told apart, too, and the text
	// ends where a sentence does.
	small, least := unicode.IsLower(next), 40
	if small {
		least = 20
	}
	for _, line := range slices.Backward(above) {
		open := unfinished(line)
		switch {
		case !small && slices.Contains(before, line):
			return false
		case open && columns(line, least) >= least:
			return true
		case !open && !small:
			return false
		}
	}
	return false
}

// unfinished reports whether a line ends inside a sentence. In Thai, Lao and
// Khmer nothing marks the end of one.
func unfinished(line string) bool {
	last, _ := utf8.DecodeLastRuneInString(line)
	return unicode.IsLetter(last) && !unicode.In(last, unicode.Thai, unicode.Lao, unicode.Khmer) || strings.ContainsRune(",;-，、；", last)
}

// numberOf returns the number that a line consists of, or 0.
func numberOf(s string) (n int, roman bool) {
	s = strings.TrimSuffix(s, ".")
	switch {
	case len(s) >= 1 && len(s) <= 3 && strings.Trim(s, "0123456789") == "":
		n, _ = strconv.Atoi(s)
		return n, false
	case len(s) >= 1 && len(s) <= 7 && strings.Trim(s, "IVXLC") == "":
		for i := range s {
			v := romanDigits[s[i]]
			if i+1 < len(s) && v < romanDigits[s[i+1]] {
				v = -v
			}
			n += v
		}
		return max(n, 1), true
	}
	return 0, false
}

var romanDigits = map[byte]int{'I': 1, 'V': 5, 'X': 10, 'L': 50, 'C': 100}

func firstWord(s string) string {
	word, _, _ := strings.Cut(s, " ")
	return word
}

// goesOn reports, for a file without empty lines, whether a line goes on in
// the next one.
func (l layout) goesOn(line, next string) bool {
	switch {
	case !l.wrapped || indented(next):
		return false
	case l.marked: // but a short line is a title
		return columns(strings.TrimSpace(line), longLine) >= longLine
	}
	// It does if the next word had no room.
	next = strings.TrimSpace(next)
	word, slack := next, 0
	if r, size := utf8.DecodeRuneInString(next); r >= 0x2E80 {
		word, slack = next[:size], 4 // some signs may not begin a line
	} else if i := strings.IndexFunc(next, unicode.IsSpace); i > 0 {
		word = next[:i]
	}
	return columns(line, 200)+1+columns(word, 200)+slack > l.edge
}

// columns is the width of a line, at most limit. Chinese, Japanese and
// Korean characters are two columns wide.
func columns(s string, limit int) int {
	n := 0
	for _, r := range s {
		n++
		if r >= 0x2E80 {
			n++
		}
		if n >= limit {
			return limit
		}
	}
	return n
}

// indented reports a line that begins with a tab, a wide space, or two or
// more others.
func indented(line string) bool {
	n := 0
	for _, r := range line {
		switch {
		case r == '\t', r == '\u2001', r == '\u2003', r == '\u3000':
			return true
		case !unicode.IsSpace(r):
			return n >= 2
		}
		n++
	}
	return false
}

type kind int

const (
	paragraph  kind = iota
	verse           // a paragraph whose lines end where they end
	heading         // the start of a chapter
	subheading      // a heading inside a chapter
	number          // a number on its own line, before it is known what it is
	sceneBreak      // a line of marks
)

// part is a piece of the text. Its lines are only valid during the call that
// hands it over.
type part struct {
	kind  kind
	lines []string
}

// walk hands over the parts of the text in order, until emit returns false.
func (l layout) walk(text string, emit func(part) bool) {
	on := true
	put := func(k kind, lines ...string) { on = on && emit(part{k, lines}) }
	kindOf := func(line string) kind {
		n, isRoman := numberOf(firstWord(line))
		switch {
		case n > 0 && isRoman:
			return l.roman
		case n > 0:
			return l.arabic
		}
		return heading
	}
	isHeading := func(line string) bool { return isHeading(line) && kindOf(line) != paragraph }

	// Headings wait until it is clear that text follows. Many in a row are a
	// list of contents: only the last of them can start a chapter.
	const inARow = 3
	var waiting []string
	row := 0
	settle := func(textFollows bool) {
		for _, h := range waiting {
			if row > inARow && !textFollows {
				put(paragraph, h)
			} else {
				put(kindOf(h), h)
			}
		}
		waiting, row = waiting[:0], 0
	}
	addHeading := func(h string) {
		waiting = append(waiting, h)
		if row++; row > inARow {
			for _, h := range waiting[:len(waiting)-1] {
				put(paragraph, h)
			}
			waiting = append(waiting[:0], h)
		}
	}

	var block []string
	addText := func(lines []string) {
		if len(lines) == 0 {
			return
		}
		settle(true)
		if !l.spaced {
			put(paragraph, lines...)
			return
		}
		long, wide := 0, false
		for i, line := range lines {
			c := columns(line, 101)
			wide = wide || c > 100
			if i < len(lines)-1 && c >= longLine {
				long++
			}
		}
		switch {
		case l.wrapped && long*2 >= len(lines)-1:
			put(paragraph, lines...)
		case wide: // no verse: every line is a paragraph
			for _, line := range lines {
				put(paragraph, line)
			}
		default:
			put(verse, lines...)
		}
	}
	endBlock := func() {
		n := len(block)
		switch {
		case n == 0:
			return
		case n == 1 && isHeading(block[0]):
			addHeading(block[0])
		case l.spaced && n == 2 && isHeading(block[0]):
			if utf8.RuneCountInString(block[1]) <= maxHeading {
				addHeading(block[0] + " " + block[1])
			} else {
				addHeading(block[0])
				addText(block[1:])
			}
		// The line before it is long. But "said" and "I." below it are no chapter.
		case !l.spaced && isHeading(block[n-1]) && !(strings.HasSuffix(block[n-1], ".") && unfinished(block[n-2])):
			addText(block[:n-1])
			addHeading(block[n-1])
		default:
			addText(block)
		}
		block = block[:0]
	}
	last := "" // the line before
	for line := range strings.SplitSeq(text, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "":
			endBlock()
		case isSceneBreak(trimmed):
			endBlock()
			if len(waiting) == 0 { // below a heading it is an ornament
				put(sceneBreak)
			}
		default:
			if len(block) == maxLines || len(block) > 0 && !l.spaced && !l.goesOn(last, line) {
				endBlock()
			}
			block = append(block, trimmed)
			last = strings.TrimRight(line, " \t")
		}
		if !on {
			return
		}
	}
	endBlock()
	settle(false)
}

// writer makes the page files of the book.
type writer struct {
	strategy string
	chapters []epub.GenChapter
	size     int // bytes in all finished page files
	title    string
	page     strings.Builder
	text     int  // bytes of text on this page
	letters  int  // characters of text on this page
	scene    bool // the next thing on this page begins a new scene
	parts    int
}

func (w *writer) full() bool { return int64(w.size) > epub.MaxMarkup() }

func (w *writer) endPage() {
	if w.page.Len() == 0 {
		return
	}
	if w.title == "" && w.strategy != "headings" {
		w.parts++
		w.title = fmt.Sprintf("Part %d", w.parts)
	}
	w.chapters = append(w.chapters, epub.GenChapter{Title: w.title, Body: w.page.String()})
	w.size += w.page.Len()
	w.page.Reset()
	w.title, w.text, w.letters, w.scene = "", 0, 0, false
}

func (w *writer) add(p part) bool {
	switch {
	case p.kind == sceneBreak && w.strategy == "separators" && w.letters >= partSize:
		w.endPage()
	case p.kind == sceneBreak:
		w.scene = w.page.Len() > 0 // shown when something follows on this page
	case p.kind == heading && w.strategy == "headings":
		w.endPage()
		w.title = p.lines[0]
		w.page.WriteString("<h1>" + epub.EscapeText(p.lines[0]) + "</h1>\n")
	case p.kind == heading, p.kind == subheading:
		w.endScene()
		w.page.WriteString("<h2>" + epub.EscapeText(p.lines[0]) + "</h2>\n")
	default:
		w.addText(p)
	}
	if w.text > maxPage || w.page.Len() > maxPageFile {
		w.endPage()
	}
	return !w.full()
}

func (w *writer) endScene() {
	if w.scene {
		w.page.WriteString("<hr class=\"scene\"/>\n")
		w.scene = false
	}
}

func (w *writer) addText(p part) {
	var b strings.Builder
	end := func() {
		w.endScene()
		w.page.WriteString("<p>")
		w.page.WriteString(b.String())
		w.page.WriteString("</p>\n")
		w.text += b.Len()
		w.letters += utf8.RuneCountInString(b.String())
		b.Reset()
		if w.text > maxPage || w.page.Len() > maxPageFile || w.letters >= partSize && w.strategy == "fixed_size" {
			w.endPage()
		}
	}
	for i, line := range p.lines {
		if b.Len() > 0 {
			switch {
			case b.Len()+len(line) > maxParagraph:
				end()
			case p.kind == verse:
				b.WriteString("<br/>")
			case needsSpace(p.lines[i-1], line):
				b.WriteByte(' ')
			}
		}
		for len(line) > maxParagraph && !w.full() {
			n := cut(line)
			b.WriteString(epub.EscapeText(line[:n]))
			end()
			line = line[n:]
		}
		b.WriteString(epub.EscapeText(line))
	}
	if b.Len() > 0 {
		end()
	}
}

// cut finds a place to split a paragraph that is too long: after a sentence
// if there is one in its second half, or else between two words, or else
// between two letters.
func cut(s string) int {
	n := maxParagraph
	for !utf8.RuneStart(s[n]) {
		n--
	}
	words := n
	for i := n; i > n/2; {
		r, size := utf8.DecodeLastRuneInString(s[:i])
		if strings.ContainsRune("。！？．", r) {
			return i
		}
		if unicode.IsSpace(r) {
			if before, _ := utf8.DecodeLastRuneInString(s[:i-size]); strings.ContainsRune(".!?…”’\"'", before) {
				return i
			}
			if words == n {
				words = i
			}
		}
		i -= size
	}
	return words
}

// needsSpace reports whether two joined lines need a space between them.
// Chinese and Japanese lines do not, and neither does a line that was cut
// after a hyphen or dash inside a word.
func needsSpace(a, b string) bool {
	last, _ := utf8.DecodeLastRuneInString(a)
	first, _ := utf8.DecodeRuneInString(b)
	unspaced := func(r rune) bool { return r >= 0x2E80 && !unicode.Is(unicode.Hangul, r) }
	if unspaced(last) && unspaced(first) {
		return false
	}
	if word := strings.TrimRight(a, "-–—"); word != a {
		before, _ := utf8.DecodeLastRuneInString(word)
		return word == "" || unicode.IsSpace(before)
	}
	return true
}

const maxHeading = 90 // letters

var headingRE = regexp.MustCompile(`(?i)^((chapter|part|book|section)\s+([0-9]+|[ivxlcdm]+|(?-i:[A-Z])|(the\s+)?` + numberWords + `)\b.{0,80}|(prologue|epilogue|introduction|preface|foreword|afterword|interlude)\b.{0,60}|第\s*[0-9一二三四五六七八九十百千零〇两]+\s*[章回节卷部].{0,40})$`)

const numberWords = `(one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve|(thir|four|fif|six|seven|eigh|nine)teen|` +
	`(twenty|thirty|forty|fifty|sixty|seventy|eighty|ninety)([- ](one|two|three|four|five|six|seven|eight|nine|first|second|third|fourth|fifth|sixth|seventh|eighth|ninth))?|(one )?hundred|` +
	`first|second|third|fourth|fifth|sixth|seventh|eighth|ninth|tenth|eleventh|twelfth|(thir|four|fif|six|seven|eigh|nine)teenth|(twent|thirt|fort|fift|sixt|sevent|eight|ninet)ieth|last)`

func isHeading(s string) bool {
	if len(s) > maxHeading*utf8.UTFMax || utf8.RuneCountInString(s) > maxHeading {
		return false
	}
	n, _ := numberOf(s)
	return n > 0 || len(s) >= len("part 1") && headingRE.MatchString(s)
}

// isSceneBreak reports a line of marks, such as * * * or -----.
func isSceneBreak(s string) bool {
	marks := 0
	for _, r := range s {
		switch {
		case strings.ContainsRune("*#~=_-", r):
			marks++
		case !unicode.IsSpace(r):
			return false
		}
	}
	return marks >= 3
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
func textMeta(text, filename string) (title, author string) {
	var opening []string
	for l := range strings.SplitSeq(text, "\n") {
		if t := strings.TrimSpace(l); t != "" {
			opening = append(opening, clip(t))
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
	n := 0
	for i := range s {
		if n++; n > 300 {
			return s[:i]
		}
	}
	return s
}
