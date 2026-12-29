package epub

import (
	"bytes"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/pgaskin/kepubify/_/html/golang.org/x/net/html"
	"golang.org/x/net/html/charset"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"
)

var xmlEncodingRE = regexp.MustCompile(`(?i)<\?xml[^>]*encoding\s*=\s*["']([A-Za-z0-9._:-]+)["']`)

// ToUTF8 converts a markup document to UTF-8. It goes by the mark at its
// start, then by its letters, because many documents say what they are not,
// and then by what its first line or a <meta> tag says. It reports the
// encoding, and how many letters were not in it.
func ToUTF8(b []byte) (text []byte, encoding string, odd int, err error) {
	if order, ok := utf16Order(b); ok {
		text, _, err = transform.Bytes(unicode.UTF16(order, unicode.UseBOM).NewDecoder(), b)
		return text, "utf-16", 0, err
	}
	b = bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF})
	if utf8.Valid(b) {
		return b, "utf-8", 0, nil
	}
	name := ""
	if m := xmlEncodingRE.FindSubmatch(b[:min(len(b), 1024)]); m != nil {
		_, name = charset.Lookup(string(m[1]))
	}
	if saysNothing(name) {
		_, name, _ = charset.DetermineEncoding(b, "") // a <meta> tag, or windows-1252
	}
	plain := saysNothing(name) || name == "windows-1252" // what a document says that does not know
	text, good, odd := mostlyUTF8(b)
	if good >= odd && plain || good >= 10*odd {
		return text, "utf-8", odd, nil
	}
	if plain {
		name = "windows-1252"
	}
	enc, _ := charset.Lookup(name)
	text, _, err = transform.Bytes(enc.NewDecoder(), b)
	return text, name, 0, err
}

// saysNothing reports the name of an encoding that a document cannot be in if
// it is not in UTF-8 and its first line can be read byte by byte. HTML calls
// some old ones that it does not want "replacement", and shows nothing of them.
func saysNothing(name string) bool {
	return name == "" || name == "utf-8" || name == "replacement" || strings.HasPrefix(name, "utf-16")
}

// utf16Order reports whether a document is in UTF-16, by the mark at its start
// or by the zero beside its first "<", and which byte of a letter comes first.
func utf16Order(b []byte) (order unicode.Endianness, ok bool) {
	switch {
	case bytes.HasPrefix(b, []byte{0xFE, 0xFF}), bytes.HasPrefix(b, []byte("\x00<")):
		return unicode.BigEndian, true
	case bytes.HasPrefix(b, []byte{0xFF, 0xFE}), bytes.HasPrefix(b, []byte("<\x00")):
		return unicode.LittleEndian, true
	}
	return order, false
}

// mostlyUTF8 decodes a text that is in UTF-8, but not everywhere. Its odd
// letters are nearly always those of windows-1252. If there are more of them
// than good ones, then all are odd, and those that look like UTF-8 do so by
// chance: of a Japanese text, that can be one in four.
func mostlyUTF8(b []byte) (text []byte, good, odd int) {
	text = make([]byte, 0, len(b)+len(b)/8)
	for len(b) > 0 {
		r, n := utf8.DecodeRune(b)
		if r == utf8.RuneError && n == 1 {
			r = charmap.Windows1252.DecodeByte(b[0])
			odd++
		} else if n > 1 {
			good++
		}
		text = utf8.AppendRune(text, r)
		b = b[n:]
	}
	return text, good, odd
}

var charNameRE = regexp.MustCompile(`&(?:#[0-9]+|#[xX][0-9a-fA-F]+|[A-Za-z][A-Za-z0-9]*);`)

// Unescape puts characters in place of their names and numbers, such as
// "&eacute;", which some programs write where plain text belongs. HTML would
// also find one in "Rock&reggae".
func Unescape(s string) string {
	return charNameRE.ReplaceAllStringFunc(s, func(ref string) string {
		if c := html.UnescapeString(ref); !strings.HasSuffix(c, ";") {
			return c
		}
		return ref // HTML knows no such name, at most the beginning of it
	})
}

// A page can declare entities of its own, in brackets in its document type.
var (
	subsetRE    = regexp.MustCompile(`(?is)^(?:\s|<\?.*?\?>|<!--.*?-->)*<!doctype\s(?:"[^"<]*"|'[^'<]*'|[^\[<>])*?(\[(?:<!--.*?-->|"[^"<]*"|'[^'<]*'|[^\]])*?\]\s*)>`)
	entityRE    = regexp.MustCompile(`<!ENTITY\s+([\pL_][\pL\pN_.:-]*)\s+(?:"((?:[^"&<]|&#x?[0-9A-Fa-f]+;)*)"|'((?:[^'&<]|&#x?[0-9A-Fa-f]+;)*)')\s*>`)
	entityRefRE = regexp.MustCompile(`&[\pL_][\pL\pN_.:-]*;`)
)

// maxOwnText is how much text a page's own entities can add to it, in bytes.
const maxOwnText = 1 << 20

// ownEntities puts the characters or words in place that a page has short
// names for. HTML does not know such names, and takes the end of their list
// for text. An entity that stands for markup, for other entities or for a file
// stays as it is.
func ownEntities(page []byte) []byte {
	m := subsetRE.FindSubmatchIndex(page)
	if m == nil {
		return page
	}
	list := page[m[2]:m[3]]
	page = append(page[:m[2]:m[2]], page[m[3]:]...)
	values := map[string][]byte{}
	for _, e := range entityRE.FindAllSubmatch(list, -1) {
		ref := "&" + string(e[1]) + ";"
		if _, ok := values[ref]; !ok && Unescape(ref) == ref { // the first one counts
			// A quote must not end the attribute that it lands in.
			value := bytes.ReplaceAll(append(e[2], e[3]...), []byte(`"`), []byte("&#34;"))
			values[ref] = bytes.ReplaceAll(value, []byte("'"), []byte("&#39;"))
		}
	}
	if len(values) == 0 {
		return page
	}
	room := maxOwnText
	return entityRefRE.ReplaceAllFunc(page, func(ref []byte) []byte {
		value, ok := values[string(ref)]
		if !ok || len(value) > room {
			return ref
		}
		room -= len(value)
		return value
	})
}
