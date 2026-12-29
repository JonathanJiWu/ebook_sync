package pipeline

import (
	"bytes"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/text/unicode/norm"

	"github.com/JonathanJiWu/ebook_sync/internal/epub"
	"github.com/JonathanJiWu/ebook_sync/internal/model"
)

// Limits of the details of a book, in characters (docs/schemas).
const (
	MaxTitle       = 512
	MaxName        = 256 // of a person, a series or a publisher
	MaxTag         = 64
	MaxAuthors     = 32
	MaxTags        = 64
	MaxSeriesIndex = 99999
	maxLanguage    = 35
	maxDescription = 8000
	maxIdentifiers = 16
)

// Line makes one line of readable text of s: every space is a plain one, and
// control characters go. Text with nothing to see in it becomes "".
func Line(s string) string {
	s = strings.Join(strings.Fields(readable(s)), " ")
	if !strings.ContainsFunc(s, func(r rune) bool { return unicode.IsGraphic(r) && r != ' ' }) {
		return ""
	}
	return norm.NFC.String(s)
}

// said is Line for what a file says about itself.
func said(s string) string { return Line(epub.Unescape(s)) }

// readable leaves out what is no text: control characters other than spaces,
// and the two characters that XML does not allow.
func readable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && !unicode.IsSpace(r) || r == 0xFEFF || r == 0xFFFE || r == 0xFFFF {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, "\uFFFD"))
}

// FileName makes the name of a file fit to be recorded and shown. It can hold
// anything: it may come from a browser, a phone or a damaged disk.
func FileName(name string) string {
	const limit = 255
	name = Line(name[strings.LastIndexAny(name, `/\`)+1:])
	if name == "" {
		return "Untitled"
	}
	if utf8.RuneCountInString(name) > limit {
		ext := filepath.Ext(name)
		if len(ext) > 12 {
			ext = ""
		}
		name = epub.Shorten(strings.TrimSuffix(name, ext), limit-len(ext)) + ext
	}
	return name
}

var langNames = map[string]string{
	"english": "en", "eng": "en", "french": "fr", "fre": "fr", "fra": "fr", "francais": "fr", "français": "fr",
	"german": "de", "ger": "de", "deu": "de", "deutsch": "de", "spanish": "es", "spa": "es", "español": "es",
	"italian": "it", "ita": "it", "portuguese": "pt", "por": "pt", "dutch": "nl", "dut": "nl", "nld": "nl",
	"japanese": "ja", "jpn": "ja", "chinese": "zh", "chi": "zh", "zho": "zh", "russian": "ru", "rus": "ru",
	"korean": "ko", "kor": "ko", "swedish": "sv", "swe": "sv", "polish": "pl", "pol": "pl",
}

var langRE = regexp.MustCompile(`^[a-z]{2,3}(-[A-Za-z0-9]{2,8})*$`)

// NormalizeLanguage returns a BCP 47 tag accepted by the schema, or "".
func NormalizeLanguage(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "_", "-"))
	if s == "" {
		return ""
	}
	parts := strings.Split(s, "-")
	parts[0] = strings.ToLower(parts[0])
	if v, ok := langNames[parts[0]]; ok {
		parts[0] = v
	}
	if parts[0] == "und" || parts[0] == "mul" || parts[0] == "zxx" {
		return ""
	}
	tag := strings.Join(parts, "-")
	if len(tag) <= maxLanguage && langRE.MatchString(tag) {
		return tag
	}
	if langRE.MatchString(parts[0]) {
		return parts[0]
	}
	return ""
}

var roleMap = map[string]string{
	"": "author", "aut": "author", "author": "author", "edt": "editor", "editor": "editor",
	"trl": "translator", "translator": "translator", "ill": "illustrator", "illustrator": "illustrator",
}

var (
	suffixRE   = regexp.MustCompile(`(?i)^(?:jr|sr|ii|iii|iv|ph\.? ?d|m\.?d|esq|inc|ltd|llc|corp|gmbh)\.?$`)
	togetherRE = regexp.MustCompile(`(?i),? (?:&|and) `)
	bodyRE     = regexp.MustCompile(`(?i)\b(?:of|for|the)\b`)
)

// People reads an entry for an author. It can name several, with ";", "&" or
// "and" between them. A comma alone separates nobody: it is in "Last, First".
func People(c epub.RawCreator) []model.Person {
	role, ok := roleMap[strings.ToLower(strings.TrimSpace(c.Role))]
	if !ok {
		role = "contributor"
	}
	fileAs := said(c.FileAs)
	names, sorted := splitNames(said(c.Name)), []string{fileAs}
	if len(names) > 1 {
		if sorted = splitNames(fileAs); len(sorted) != len(names) {
			sorted = make([]string, len(names))
		}
	}
	out := make([]model.Person, len(names))
	for i, name := range names {
		out[i] = normalizePerson(name, sorted[i], role)
	}
	return out
}

// splitNames splits a line at what stands between names. A pair such as
// "Penn & Teller" or "Arkady and Boris Strugatsky" stays together, and so
// does the "Department of Health and Human Services".
func splitNames(line string) []string {
	first := func(names []string) []string { return names[:min(len(names), MaxAuthors)] }
	var out []string
	for _, group := range first(strings.SplitN(line, ";", MaxAuthors+1)) {
		names := first(togetherRE.Split(group, MaxAuthors+1))
		if len(names) > 1 && slices.ContainsFunc(names, func(n string) bool { return !strings.Contains(n, ",") }) {
			names = first(strings.SplitN(strings.Join(names, ","), ",", MaxAuthors+1)) // "A, B and C"
		}
		if bodyRE.MatchString(group) || slices.ContainsFunc(names, func(n string) bool { return len(strings.Fields(n)) < 2 }) {
			names = []string{group}
		}
		out = append(out, names...)
	}
	return first(out)
}

// normalizePerson turns "Last, First" into "First Last" (keeping file-as).
func normalizePerson(name, fileAs, role string) model.Person {
	name, fileAs = strings.TrimSpace(name), strings.TrimSpace(fileAs)
	last, first, ok := strings.Cut(name, ",")
	last, first = strings.TrimSpace(last), strings.TrimSpace(first)
	if ok && last != "" && first != "" && (fileAs == "" || fileAs == name) &&
		!strings.Contains(first, ",") && !suffixRE.MatchString(first) && !togetherRE.MatchString(name) {
		name, fileAs = first+" "+last, name
	}
	return model.Person{Name: epub.Shorten(name, MaxName), FileAs: epub.Shorten(fileAs, MaxName), Role: role}
}

var dateRE = regexp.MustCompile(`^\s*(\d{4})(?:-(\d{2})(?:-(\d{2}))?)?`)

// NormalizeDate reduces a date to YYYY, YYYY-MM or YYYY-MM-DD.
func NormalizeDate(s string) *string {
	m := dateRE.FindStringSubmatch(s)
	if m == nil {
		return nil
	}
	y, _ := strconv.Atoi(m[1])
	if y < 1000 || y > 2999 {
		return nil
	}
	out := m[1]
	if m[2] != "" && m[2] != "00" {
		out += "-" + m[2]
		if m[3] != "" && m[3] != "00" {
			out += "-" + m[3]
		}
	}
	return &out
}

var isbnLabelRE = regexp.MustCompile(`(?i)isbn[\s\p{Pd}]*(?:1[03]\b)?`)

// NormalizeISBN returns a valid ISBN-13 or "".
func NormalizeISBN(s string) string {
	var d []byte
	for _, c := range strings.ToUpper(isbnLabelRE.ReplaceAllString(s, "")) {
		if (c >= '0' && c <= '9') || c == 'X' {
			d = append(d, byte(c))
		}
	}
	switch len(d) {
	case 13:
		if bytes.IndexByte(d, 'X') >= 0 {
			return ""
		}
		sum := 0
		for i, c := range d[:12] {
			w := 1
			if i%2 == 1 {
				w = 3
			}
			sum += int(c-'0') * w
		}
		if (10-sum%10)%10 == int(d[12]-'0') && (string(d[:3]) == "978" || string(d[:3]) == "979") {
			return string(d)
		}
	case 10:
		sum := 0
		for i, c := range d {
			v := int(c - '0')
			if c == 'X' {
				if i != 9 {
					return ""
				}
				v = 10
			}
			sum += v * (10 - i)
		}
		if sum%11 != 0 {
			return ""
		}
		b := append([]byte("978"), d[:9]...)
		s13 := 0
		for i, c := range b {
			w := 1
			if i%2 == 1 {
				w = 3
			}
			s13 += int(c-'0') * w
		}
		return string(b) + strconv.Itoa((10-s13%10)%10)
	}
	return ""
}

var uuidRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var asinRE = regexp.MustCompile(`^[A-Z0-9]{10}$`)

// TitleFromFilename derives a title (and maybe author) from "Author - Title.ext".
func TitleFromFilename(name string) (title, author string) {
	base := filepath.Base(name)
	for _, ext := range []string{".kepub.epub", ".epub", ".kepub", ".mobi", ".azw3", ".azw", ".prc", ".txt"} {
		if strings.HasSuffix(strings.ToLower(base), ext) {
			base = base[:len(base)-len(ext)]
			break
		}
	}
	base = strings.TrimSpace(strings.NewReplacer("_", " ", ".", " ").Replace(base))
	if i := strings.Index(base, " - "); i > 0 {
		return strings.TrimSpace(base[i+3:]), strings.TrimSpace(base[:i])
	}
	return base, ""
}

// NormalizeMetadata produces schema-valid metadata from what the file says.
func NormalizeMetadata(raw epub.RawMeta, filename string) (model.Metadata, []model.Finding) {
	var f []model.Finding
	m := model.Metadata{Tags: []string{}, Authors: []model.Person{}}
	fileTitle, fileAuthor := TitleFromFilename(filename)
	m.Title = epub.Shorten(said(raw.Title), MaxTitle)
	if m.Title == "" {
		m.Title = epub.Shorten(Line(fileTitle), MaxTitle)
		if m.Title == "" {
			m.Title = "Untitled"
		}
		f = append(f, model.NewFinding("META-001", model.SevWarn, "", "The book has no title; using %q from the file name.", m.Title))
	}
	m.SortTitle = sortTitle(m.Title)
	seen := map[string]bool{}
	var all []model.Person
	for _, c := range raw.Creators {
		for _, p := range People(c) {
			if key := strings.ToLower(p.Name); key != "" && !seen[key] {
				seen[key] = true
				all = append(all, p)
			}
		}
	}
	for _, p := range all {
		if p.Role == "author" {
			m.Authors = append(m.Authors, p)
		}
	}
	if len(m.Authors) == 0 {
		m.Authors = all
	}
	if len(m.Authors) == 0 {
		name := epub.Shorten(Line(fileAuthor), MaxName)
		if name == "" {
			name = "Unknown"
		}
		m.Authors = []model.Person{{Name: name, Role: "author"}}
		f = append(f, model.NewFinding("META-002", model.SevInfo, "", "The book names no author; using %q.", name))
	}
	if len(m.Authors) > MaxAuthors {
		m.Authors = m.Authors[:MaxAuthors]
	}
	m.Language = NormalizeLanguage(raw.Language)
	if m.Language == "" {
		m.Language = "en"
		f = append(f, model.NewFinding("META-003", model.SevInfo, "", "The book does not state its language; assuming English."))
	}
	if p := epub.Shorten(said(raw.Publisher), MaxName); p != "" {
		m.Publisher = &p
	}
	m.Published = NormalizeDate(raw.Date)
	if d := SanitizeDescription(raw.Description); d != "" {
		m.DescriptionHTML = &d
	}
	tagSeen := map[string]bool{}
	for _, t := range raw.Subjects {
		t = epub.Shorten(said(t), MaxTag)
		if t == "" || tagSeen[strings.ToLower(t)] || len(m.Tags) >= MaxTags {
			continue
		}
		tagSeen[strings.ToLower(t)] = true
		m.Tags = append(m.Tags, t)
	}
	if name := epub.Shorten(said(raw.SeriesName), MaxName); name != "" {
		s := &model.Series{Name: name}
		if v, err := strconv.ParseFloat(strings.TrimSpace(raw.SeriesIndex), 64); err == nil && v >= 0 && v <= MaxSeriesIndex {
			s.Index = &v
		}
		m.Series = s
	}
	for _, id := range raw.Identifiers {
		switch id.Scheme {
		case "isbn":
			if m.Identifiers.ISBN13 == "" {
				m.Identifiers.ISBN13 = NormalizeISBN(id.Value)
			}
		case "calibre_uuid":
			if v := strings.ToLower(strings.TrimPrefix(strings.ToLower(id.Value), "urn:uuid:")); uuidRE.MatchString(v) {
				m.Identifiers.CalibreUUID = v
			}
		case "mobi_asin":
			if v := strings.ToUpper(strings.TrimSpace(id.Value)); asinRE.MatchString(v) {
				m.Identifiers.MobiASIN = v
			}
		}
	}
	if id := epub.Shorten(Line(raw.UniqueID), MaxTitle); id != "" {
		m.Identifiers.EPUBUniqueID = id
		if m.Identifiers.ISBN13 == "" && strings.Contains(strings.ToLower(raw.UniqueID), "isbn") {
			m.Identifiers.ISBN13 = NormalizeISBN(raw.UniqueID)
		}
	}
	return m, f
}

// SortTitle moves a leading English article to the end ("The Road" -> "Road, The").
func SortTitle(t string) string { return sortTitle(t) }

func sortTitle(t string) string {
	lt := strings.ToLower(t)
	for _, a := range []string{"the ", "a ", "an "} {
		if strings.HasPrefix(lt, a) && len(t) > len(a) {
			return epub.Shorten(strings.TrimSpace(t[len(a):])+", "+strings.TrimSpace(t[:len(a)]), MaxTitle)
		}
	}
	return t
}

// descKept are the elements a description keeps: true for those that begin
// and end a line. descLines do that as well, but are left out.
var (
	descKept  = map[string]bool{"p": true, "br": true, "ul": true, "ol": true, "li": true, "blockquote": true, "b": false, "strong": false, "i": false, "em": false}
	descLines = map[string]bool{"div": true, "h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true, "hr": true, "pre": true, "center": true, "section": true, "article": true, "header": true, "footer": true, "table": true, "tr": true, "td": true, "th": true, "dl": true, "dt": true, "dd": true}
)

var (
	blankLineRE = regexp.MustCompile(`\n\s*\n`)
	tagRE       = regexp.MustCompile(`<[^>]*>`)
	// markupRE finds what is only in text for a web page. "a<b" is not.
	markupRE = regexp.MustCompile(`(?i)<!--|</[a-z]|<(?:p|br|hr|img|li|ul|ol|b|i|u|s|em|strong|small|big|sub|sup|a|span|font|div|center|blockquote|h[1-6]|table)(?:\s[^<>]*=[^<>]*)?\s*/?>`)
)

// SanitizeDescription keeps a description's basic formatting only.
func SanitizeDescription(s string) string {
	const enough = 32 * maxDescription // to have that much left without the markup
	s = strings.ToValidUTF8(s[:min(len(s), enough)], "")
	marked := markupRE.MatchString(s)
	if !marked {
		s = html.UnescapeString(s) // written for a web page, if without a tag
		marked = markupRE.MatchString(s)
	}
	var nodes []*html.Node
	if marked {
		var err error
		if nodes, err = html.ParseFragment(strings.NewReader(s), &html.Node{Type: html.ElementNode, Data: "body", DataAtom: atom.Body}); err != nil {
			s, marked = tagRE.ReplaceAllString(s, " "), false // nested hundreds of levels deep
		}
	}
	var b strings.Builder
	if !marked {
		for _, para := range blankLineRE.Split(readable(s), -1) {
			if p := strings.Join(strings.Fields(para), " "); p != "" {
				b.WriteString("<p>" + html.EscapeString(p) + "</p>")
			}
		}
		return limitDescription(b.String(), readable(s))
	}
	var plain strings.Builder
	words, over := false, false // the line has words; it ends before the next ones
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		switch n.Type {
		case html.TextNode:
			text := readable(n.Data)
			if strings.TrimSpace(text) != "" {
				if over {
					b.WriteString("<br/>")
				}
				words, over = true, false
			}
			b.WriteString(html.EscapeString(text))
			plain.WriteString(text)
		case html.ElementNode:
			tag := strings.ToLower(n.Data)
			if tag == "script" || tag == "style" {
				return
			}
			line, kept := descKept[tag]
			edge := func() {
				switch {
				case line:
					words, over = false, false
				case descLines[tag]:
					over = words
				default:
					return
				}
				plain.WriteString(" ")
			}
			edge()
			if tag == "br" {
				b.WriteString("<br/>")
				return
			}
			if kept {
				b.WriteString("<" + tag + ">")
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
			edge()
			if kept {
				b.WriteString("</" + tag + ">")
			}
		}
	}
	for _, n := range nodes {
		walk(n)
	}
	return limitDescription(strings.TrimSpace(b.String()), plain.String())
}

// limitDescription returns htmlText, or as much of the plain text as fits.
func limitDescription(htmlText, plain string) string {
	if Line(plain) == "" {
		return ""
	}
	if utf8.RuneCountInString(htmlText) <= maxDescription {
		return htmlText
	}
	var b strings.Builder
	left := maxDescription - len("<p>…</p>")
	for _, r := range strings.Join(strings.Fields(plain), " ") {
		c := html.EscapeString(string(r))
		if left -= utf8.RuneCountInString(c); left < 0 {
			break
		}
		b.WriteString(c)
	}
	return "<p>" + strings.TrimSpace(b.String()) + "…</p>"
}

// EmbeddedIDs filters raw identifiers to the schema's schemes and limits.
func EmbeddedIDs(ids []model.EmbeddedID) []model.EmbeddedID {
	out := []model.EmbeddedID{}
	seen := map[string]bool{}
	for _, id := range ids {
		switch id.Scheme {
		case "epub_unique_id", "isbn", "calibre_uuid", "mobi_asin", "ebsync_book_id":
		default:
			id.Scheme = "other"
		}
		id.Value = epub.Shorten(Line(id.Value), MaxTitle)
		k := id.Scheme + "\x00" + id.Value
		if id.Value == "" || seen[k] || len(out) == maxIdentifiers {
			continue
		}
		seen[k] = true
		out = append(out, id)
	}
	return out
}
