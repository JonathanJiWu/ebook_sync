package pipeline

import (
	"bytes"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/JonathanJiWu/ebook_sync/internal/epub"
	"github.com/JonathanJiWu/ebook_sync/internal/model"
)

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
	if langRE.MatchString(tag) {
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

var suffixRE = regexp.MustCompile(`(?i)^(jr\.?|sr\.?|ii|iii|iv|phd|md)$`)

// normalizePerson turns "Last, First" into "First Last" (keeping file-as).
func normalizePerson(c epub.RawCreator) model.Person {
	name := strings.Join(strings.Fields(c.Name), " ")
	fileAs := strings.TrimSpace(c.FileAs)
	if parts := strings.Split(name, ","); len(parts) == 2 && (fileAs == "" || fileAs == name) {
		last, first := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
		if last != "" && first != "" && !suffixRE.MatchString(first) {
			fileAs = name
			name = first + " " + last
		}
	}
	role, ok := roleMap[strings.ToLower(strings.TrimSpace(c.Role))]
	if !ok {
		role = "contributor"
	}
	return model.Person{Name: truncate(name, 256), FileAs: truncate(fileAs, 256), Role: role}
}

func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:n-1])) + "…"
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

// NormalizeISBN returns a valid ISBN-13 or "".
func NormalizeISBN(s string) string {
	var d []byte
	for _, c := range strings.ToUpper(s) {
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
	m.Title = truncate(strings.Join(strings.Fields(raw.Title), " "), 512)
	if m.Title == "" {
		m.Title = truncate(fileTitle, 512)
		if m.Title == "" {
			m.Title = "Untitled"
		}
		f = append(f, model.NewFinding("META-001", model.SevWarn, "", "The book has no title; using %q from the file name.", m.Title))
	}
	m.SortTitle = sortTitle(m.Title)
	seen := map[string]bool{}
	var all []model.Person
	for _, c := range raw.Creators {
		p := normalizePerson(c)
		if p.Name == "" || seen[strings.ToLower(p.Name)] {
			continue
		}
		seen[strings.ToLower(p.Name)] = true
		all = append(all, p)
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
		name := fileAuthor
		if name == "" {
			name = "Unknown"
		}
		m.Authors = []model.Person{{Name: name, Role: "author"}}
		f = append(f, model.NewFinding("META-002", model.SevInfo, "", "The book names no author; using %q.", name))
	}
	if len(m.Authors) > 20 {
		m.Authors = m.Authors[:20]
	}
	m.Language = NormalizeLanguage(raw.Language)
	if m.Language == "" {
		m.Language = "en"
		f = append(f, model.NewFinding("META-003", model.SevInfo, "", "The book does not state its language; assuming English."))
	}
	if p := truncate(strings.TrimSpace(raw.Publisher), 256); p != "" {
		m.Publisher = &p
	}
	m.Published = NormalizeDate(raw.Date)
	if d := SanitizeDescription(raw.Description); d != "" {
		m.DescriptionHTML = &d
	}
	tagSeen := map[string]bool{}
	for _, t := range raw.Subjects {
		t = truncate(strings.TrimSpace(t), 64)
		if t == "" || tagSeen[strings.ToLower(t)] || len(m.Tags) >= 30 {
			continue
		}
		tagSeen[strings.ToLower(t)] = true
		m.Tags = append(m.Tags, t)
	}
	if raw.SeriesName != "" {
		s := &model.Series{Name: truncate(strings.TrimSpace(raw.SeriesName), 256)}
		if v, err := strconv.ParseFloat(strings.TrimSpace(raw.SeriesIndex), 64); err == nil && v >= 0 && v <= 99999 {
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
	if raw.UniqueID != "" {
		m.Identifiers.EPUBUniqueID = truncate(raw.UniqueID, 512)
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
			return truncate(strings.TrimSpace(t[len(a):])+", "+strings.TrimSpace(t[:len(a)]), 512)
		}
	}
	return t
}

var descAllowed = map[string]bool{"p": true, "br": true, "b": true, "strong": true, "i": true, "em": true, "ul": true, "ol": true, "li": true, "blockquote": true}

// SanitizeDescription keeps a description's basic formatting only.
func SanitizeDescription(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "<") {
		var b strings.Builder
		for _, para := range regexp.MustCompile(`\n\s*\n`).Split(s, -1) {
			if p := strings.Join(strings.Fields(para), " "); p != "" {
				b.WriteString("<p>" + html.EscapeString(p) + "</p>")
			}
		}
		return limitDescription(b.String(), s)
	}
	nodes, err := html.ParseFragment(strings.NewReader(s), &html.Node{Type: html.ElementNode, Data: "body", DataAtom: atom.Body})
	if err != nil {
		return limitDescription("<p>"+html.EscapeString(s)+"</p>", s)
	}
	var b strings.Builder
	var plain strings.Builder
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		switch n.Type {
		case html.TextNode:
			b.WriteString(html.EscapeString(n.Data))
			plain.WriteString(n.Data)
		case html.ElementNode:
			tag := strings.ToLower(n.Data)
			if tag == "script" || tag == "style" {
				return
			}
			ok := descAllowed[tag]
			if ok {
				if tag == "br" {
					b.WriteString("<br/>")
					plain.WriteString(" ")
					return
				}
				b.WriteString("<" + tag + ">")
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
			if ok {
				b.WriteString("</" + tag + ">")
			}
			if tag == "p" || tag == "li" || tag == "div" {
				plain.WriteString("\n\n")
			}
		}
	}
	for _, n := range nodes {
		walk(n)
	}
	return limitDescription(strings.TrimSpace(b.String()), plain.String())
}

func limitDescription(htmlText, plain string) string {
	if utf8.RuneCountInString(htmlText) <= 8000 {
		return htmlText
	}
	p := truncate(strings.Join(strings.Fields(plain), " "), 7900)
	return "<p>" + html.EscapeString(p) + "</p>"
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
		id.Value = truncate(strings.TrimSpace(id.Value), 512)
		k := id.Scheme + "\x00" + id.Value
		if id.Value == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, id)
	}
	return out
}
