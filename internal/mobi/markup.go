package mobi

import (
	"bytes"
	"fmt"
	"html"
	"iter"
	"regexp"
	"strings"
)

// markup reads the pages of a KF8 file, which look like those of an EPUB,
// piece by piece. It does not need them to be well-formed, and never reads a
// part of a page more than a few times.
type markup struct {
	page  []byte
	at    int    // where the next piece begins
	piece []byte // the last one; next needs it as it is
	kind  pieceKind
	name  string          // of a tag, in lower case
	never map[string]bool // ends that do not come any more
}

type pieceKind int

const (
	pieceText pieceKind = iota
	pieceStart
	pieceEnd
	pieceInside // what is in a <style> or another element that holds no markup
	pieceOther  // a comment, a declaration
)

// Elements that hold text only: a "<" in them begins nothing.
var textOnly = map[string]bool{"script": true, "style": true, "textarea": true, "title": true}

// next goes on to the next piece. It reports whether there is one.
func (m *markup) next() bool {
	from := m.at
	if from >= len(m.page) {
		return false
	}
	if m.kind == pieceStart && textOnly[m.name] && !bytes.HasSuffix(m.piece, []byte("/>")) {
		if end := m.find(from, "</"+string(m.piece[1:1+len(m.name)])); end > from {
			m.take(pieceInside, end)
			return true
		}
	}
	rest := m.page[from:]
	if end, ok := m.tagEnd(from); ok {
		m.take(pieceOther, end)
		if n := nameLength(m.piece); n > 0 {
			m.kind = pieceStart
			m.name = strings.ToLower(string(m.piece[1 : 1+n]))
		} else if len(m.piece) > 2 && m.piece[1] == '/' {
			m.kind = pieceEnd
			m.name = strings.ToLower(string(m.piece[2 : 2+nameLength(m.piece[1:])]))
		}
		return true
	}
	// Text, up to the next tag.
	end := len(rest)
	for i := 1; i < len(rest); i++ {
		n := bytes.IndexByte(rest[i:], '<')
		if n < 0 {
			break
		}
		i += n
		if i+1 < len(rest) && startsTag(rest[i+1]) {
			end = i
			break
		}
	}
	m.take(pieceText, from+end)
	return true
}

func (m *markup) take(kind pieceKind, end int) {
	m.piece, m.kind, m.name = m.page[m.at:end], kind, ""
	m.at = end
}

func startsTag(c byte) bool {
	return c == '/' || c == '!' || c == '?' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// tagEnd returns where the tag, comment or declaration that begins at from
// ends, if there is one.
func (m *markup) tagEnd(from int) (int, bool) {
	rest := m.page[from:]
	if len(rest) < 2 || rest[0] != '<' || !startsTag(rest[1]) {
		return 0, false
	}
	for _, c := range [][2]string{{"<!--", "-->"}, {"<![CDATA[", "]]>"}, {"<?", "?>"}} {
		if bytes.HasPrefix(rest, []byte(c[0])) {
			if end := m.find(from+len(c[0]), c[1]); end >= 0 {
				return end + len(c[1]), true
			}
		}
	}
	first := m.find(from, ">")
	if first < 0 {
		return 0, false
	}
	// A ">" in the value of an attribute does not end the tag, unless the
	// quotation marks around the value are damaged.
	quote, before := byte(0), byte(0) // before is the last byte that is no space
	for i := 1; i < len(rest) && !m.never[quotes]; i++ {
		c := rest[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '>':
			return from + i + 1, true
		case (c == '"' || c == '\'') && before == '=':
			quote = c
		}
		if !isSpace(c) {
			before = c
		}
	}
	m.missing(quotes)
	return first + 1, true
}

const quotes = "quotation marks in pairs"

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\f'
}

// find returns where s comes next, from from on, or -1. What does not come
// any more is looked for only once.
func (m *markup) find(from int, s string) int {
	if m.never[s] || from > len(m.page) {
		return -1
	}
	if i := bytes.Index(m.page[from:], []byte(s)); i >= 0 {
		return from + i
	}
	m.missing(s)
	return -1
}

func (m *markup) missing(s string) {
	if m.never == nil {
		m.never = map[string]bool{}
	}
	m.never[s] = true
}

// nameLength is the length of the name that follows the first byte of a tag.
func nameLength(tag []byte) int {
	if len(tag) < 2 || !startsTag(tag[1]) || tag[1] == '/' || tag[1] == '!' || tag[1] == '?' {
		return 0
	}
	n := bytes.IndexAny(tag[1:], " \t\r\n\f/>")
	if n < 0 {
		return len(tag) - 1
	}
	return n
}

// attribute is one of a start tag: tag[from:to], with the space before it.
type attribute struct {
	from, to   int
	name       string // in lower case
	valueStart int    // the value is tag[valueStart:valueEnd]
	valueEnd   int
}

// attributes goes through the attributes of a tag. There can be millions.
func attributes(tag []byte) iter.Seq[attribute] {
	return func(yield func(attribute) bool) {
		end := len(tag) - 1 // the ">"
		skip := func(i int) int {
			for i < end && isSpace(tag[i]) {
				i++
			}
			return i
		}
		for i := 1 + nameLength(tag); i < end; {
			a := attribute{from: i}
			for i < end && (isSpace(tag[i]) || tag[i] == '/') {
				i++
			}
			if i >= end {
				return
			}
			start := i
			for i++; i < end && !isSpace(tag[i]) && tag[i] != '=' && tag[i] != '/'; i++ {
			}
			a.name, a.to = strings.ToLower(string(tag[start:i])), i
			a.valueStart, a.valueEnd = i, i
			if j := skip(i); j < end && tag[j] == '=' {
				i = skip(j + 1)
				if i < end && (tag[i] == '"' || tag[i] == '\'') {
					n := bytes.IndexByte(tag[i+1:end], tag[i])
					if n < 0 {
						n = end - i - 1
					}
					a.valueStart, a.valueEnd = i+1, i+1+n
					i = min(end, i+n+2)
				} else {
					a.valueStart = i
					for i < end && !isSpace(tag[i]) {
						i++
					}
					a.valueEnd = i
				}
				a.to = i
			}
			if !yield(a) {
				return
			}
		}
	}
}

var (
	bodyRE   = regexp.MustCompile(`(?i)<body[\s/>]`)
	simpleID = regexp.MustCompile(`^[\pL\pN_][\pL\pN_.:-]*$`)
)

// mark gives a name (an ID) to every place in a page that something links to.
// Places are in order. It returns the page, and the name of each place: the
// ID of the element that begins there, which gets one if it has none, or that
// of an empty element in the text. A place before the body has no name.
func mark(page []byte, places []int) ([]byte, []string) {
	names := make([]string, len(places))
	if len(places) == 0 {
		return page, names
	}
	prefix := "ebsync-"
	for i := 2; bytes.Contains(page, []byte(prefix)); i++ {
		prefix = fmt.Sprintf("ebsync%d-", i)
	}
	fresh := func(place int) string { return fmt.Sprintf("%s%x", prefix, place) }
	out := make([]byte, 0, len(page)+32*len(places))
	done := 0 // how far places are named
	name := func(end int, id string) {
		for ; done < len(places) && places[done] < end; done++ {
			names[done] = id
		}
	}
	waiting := func(end int) bool { return done < len(places) && places[done] < end }
	seen := map[string]bool{} // IDs on this page
	inBody := !bodyRE.Match(page)
	m := &markup{page: page}
	for m.next() {
		end := m.at
		start := end - len(m.piece)
		left := m.piece // what is still to be written of it
		switch {
		case !inBody:
			name(end, "")
			inBody = m.kind == pieceStart && m.name == "body"
		case m.kind == pieceStart:
			var id *attribute
			for a := range attributes(m.piece) {
				if a.name == "id" {
					id = &a
					break
				}
			}
			value := ""
			if id != nil {
				value = string(m.piece[id.valueStart:id.valueEnd])
			}
			if waiting(end) {
				if value == "" || seen[value] || !simpleID.MatchString(value) {
					value = fresh(places[done])
					tag := m.piece
					if id != nil {
						tag = append(bytes.Clone(tag[:id.from]), tag[id.to:]...)
					}
					n := 1 + nameLength(tag)
					out = fmt.Appendf(append(out, tag[:n]...), ` id="%s"`, value)
					left = tag[n:]
				}
				name(end, value)
			}
			if value != "" {
				seen[value] = true
			}
		case m.kind == pieceText && waiting(end):
			// Spaces between two elements are not worth a link: it means what
			// comes next.
			last, blank := start, start+len(bytes.TrimRight(m.piece, " \t\r\n\f"))
			for waiting(end) {
				at := letterStart(m.piece, max(places[done], start)-start) + start
				if at < last || at >= blank {
					break
				}
				id := fresh(places[done])
				out = fmt.Appendf(append(out, page[last:at]...), `<a id="%s"></a>`, id)
				last = at
				name(places[done]+1, id)
			}
			left = page[last:end]
		case m.kind == pieceEnd && (m.name == "body" || m.name == "html") && done < len(places):
			// The end of the page: nothing comes next.
			id := fresh(places[done])
			out = fmt.Appendf(out, `<a id="%s"></a>`, id)
			name(len(page)+1, id)
		}
		out = append(out, left...)
	}
	if done < len(places) {
		id := fresh(places[done])
		out = fmt.Appendf(out, `<a id="%s"></a>`, id)
		name(places[len(places)-1]+1, id)
	}
	return out, names
}

// shown returns where the last thing to see on a page ends: a letter or a
// picture. Lines and empty space do not count.
func shown(page []byte) int {
	end := 0
	m := &markup{page: page}
	for m.next() {
		switch {
		case m.kind == pieceStart && pictureTags[m.name]:
			end = m.at
		case m.kind == pieceText:
			text := bytes.TrimSpace(m.piece)
			if len(text) > 0 && (text[0] != '&' || strings.TrimSpace(html.UnescapeString(string(text))) != "") {
				end = m.at
			}
		}
	}
	return end
}

var pictureTags = map[string]bool{"img": true, "image": true, "svg": true, "object": true, "video": true, "audio": true}

// letterStart returns where the letter, or the entity (&amp;), begins that
// the place at is in.
func letterStart(text []byte, at int) int {
	for i := 0; i < 3 && at > 0 && at < len(text) && text[at]&0xC0 == 0x80; i++ {
		at--
	}
	for i := at - 1; i >= max(0, at-10); i-- {
		if text[i] == '&' {
			return i
		}
		if text[i] == ';' || text[i] == ' ' {
			break
		}
	}
	return at
}
