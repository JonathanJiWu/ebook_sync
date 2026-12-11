package pairing

import (
	"bytes"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Section is the conf section that holds the sync endpoint (plan P6).
const Section = "OneStoreServices"

// Keys the hub changes, directly or through initialization (P10). Unpairing
// restores all of them.
var RestoreKeys = []string{"api_endpoint", "image_host", "image_url_template", "image_url_quality_template"}

// The Kobo reads and writes its settings file with QSettings from Qt 5.2.1,
// the version its firmware 4.x is built with, so this file reads it the way
// that version's INI reader does (readIniLine, readIniFile, readIniSection
// and iniUnescapedKey in qsettings.cpp; qt521_test.go is a port of them that
// the tests compare this file with):
//
//   - A line's text starts after the spaces, tabs and carriage returns that
//     begin it. On a line that follows a comment, directly or after empty
//     lines, it starts at the first character. A byte order mark is part of
//     the first line's text.
//   - A line whose text starts with ';' is a comment, and so is the rest of a
//     line from a ';' outside double quotes. A backslash escapes the
//     character after it.
//   - A line whose text starts with '[' starts a section, named by what is
//     between it and the first ']' (or the end of the text), without the
//     white space around it. [General], in any case, is the section of the
//     keys before the first section. A section that occurs twice is one
//     section.
//   - Any other line with an '=' outside double quotes sets the key before
//     it, without the spaces and tabs before the '='. When a section sets a
//     key more than once, the last line wins.
//   - In key and section names, a backslash stands for '/', and %XX or
//     %UXXXX for the character with that hexadecimal code. The key "A/b" of
//     [General] is the key b of section A.
//
// QSettings goes on reading a line past its end when a double quote is left
// open or the line ends in a backslash, and it ends a line at a lone carriage
// return. CheckConf refuses a file where either happens, so that a line here
// is a line to QSettings too. QSettings itself never writes such a file.

// qtLeadingSpace is what QSettings skips at the start of a line, besides the
// line feeds that end the lines before it.
const qtLeadingSpace = " \t\r"

// qtTrimSpace is the white space QByteArray::trimmed takes off a section's
// name: C's isspace.
const qtTrimSpace = " \t\n\v\f\r"

// iniLine is one line of a settings file, read as QSettings reads it.
type iniLine struct {
	raw     []byte // the line as in the file, with its line end
	body    []byte // raw without its line end
	header  bool   // the line starts the section named section
	section string // the section's name as QSettings reads it
	general bool   // the header is [General], the section of the keys before the first header
	hasKey  bool   // the line sets key to value
	key     string // the key's name as QSettings reads it
	value   []byte // the value as written, up to a comment
	comment bool   // the line has a comment
	odd     bool   // the name has a '%' that QSettings may read otherwise than here
	more    bool   // QSettings would read on into the next line
}

// sameReading reports whether QSettings reads two lines the same way.
func sameReading(a, b iniLine) bool {
	return a.header == b.header && a.section == b.section && a.general == b.general && a.hasKey == b.hasKey && a.key == b.key &&
		bytes.Equal(a.value, b.value) && a.comment == b.comment && a.odd == b.odd && a.more == b.more
}

// splitLines splits b after each "\n". A file that ends in "\n" has no
// empty line after it.
func splitLines(b []byte) [][]byte {
	lines := bytes.SplitAfter(b, []byte("\n"))
	if len(lines[len(lines)-1]) == 0 {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func lineBody(l []byte) []byte { return bytes.TrimRight(l, "\r\n") }

// parseLines splits conf into lines and reads each one as QSettings does.
func parseLines(conf []byte) []iniLine {
	var out []iniLine
	fromStart := false // the line follows a comment
	for _, l := range splitLines(conf) {
		ln := iniLine{raw: l, body: lineBody(l)}
		at := 0
		if !fromStart {
			for at < len(ln.body) && strings.IndexByte(qtLeadingSpace, ln.body[at]) >= 0 {
				at++
			}
		}
		text, eq, more, comment := qtText(ln.body[at:])
		ln.more, ln.comment = more, comment
		switch {
		case len(text) > 0 && text[0] == '[':
			name := text[1:]
			if j := bytes.IndexByte(name, ']'); j >= 0 {
				name = name[:j]
			}
			ln.header = true
			ln.section, ln.general, ln.odd = qtSectionName(bytes.Trim(name, qtTrimSpace))
		case eq >= 0:
			ln.hasKey = true
			ln.key, ln.odd = qtName(bytes.TrimRight(text[:eq], " \t"))
			ln.value = text[eq+1:]
		}
		// After a comment, QSettings goes on reading the next line in the
		// same call, without skipping its leading white space; empty lines
		// in between are skipped one line end at a time.
		fromStart = ln.comment || fromStart && len(ln.body) == 0
		out = append(out, ln)
	}
	return out
}

// qtText reads a line's text, from where QSettings starts reading it to its
// line end. It returns the part QSettings reads, which stops at a ';'
// outside double quotes; the index in it of the first '=' outside double
// quotes, or -1; whether QSettings would read on into the next line; and
// whether the line has a comment.
func qtText(t []byte) (text []byte, eq int, more, comment bool) {
	eq, quoted := -1, false
	for i := 0; i < len(t); i++ {
		switch t[i] {
		case '\\':
			if i == len(t)-1 {
				return t, eq, true, false
			}
			i++
		case '"':
			quoted = !quoted
		case '=':
			if !quoted && eq < 0 {
				eq = i
			}
		case ';':
			if !quoted {
				return t[:i], eq, false, true
			}
		}
	}
	return t, eq, quoted, false
}

// qtName reads a key's or a section's name as QSettings does
// (iniUnescapedKey): a backslash stands for '/', %XX and %UXXXX for the
// character with that hexadecimal code, and the other bytes for themselves,
// as Latin-1. odd reports a '%' followed by characters that are not all
// hexadecimal digits: QSettings reads most of those as a '%', but some (with
// a sign, white space or "0x") as a code, so a name with one is not read
// here.
func qtName(b []byte) (name string, odd bool) {
	var s strings.Builder
	for i := 0; i < len(b); i++ {
		c := b[i]
		if c == '\\' {
			s.WriteByte('/')
			continue
		}
		if c != '%' || i == len(b)-1 {
			s.WriteRune(rune(c))
			continue
		}
		at, n := i+1, 2
		if b[at] == 'U' {
			at, n = at+1, 4
		}
		if at+n > len(b) {
			s.WriteByte('%') // too short to be a code
			continue
		}
		v, err := strconv.ParseUint(string(b[at:at+n]), 16, 32)
		if err != nil {
			odd = true
			s.WriteByte('%')
			continue
		}
		s.WriteRune(rune(v))
		i = at + n - 1
	}
	return s.String(), odd
}

// qtSectionName reads a section header's name, without the white space
// around it, as QSettings does: [General] in any case is the section of the
// keys before the first header, and [%General] is a section named
// "General". Qt compares these two as C strings, which end at a NUL, so
// [General<NUL>anything] is [General] too (CheckConf refuses NULs anyway).
func qtSectionName(name []byte) (section string, general, odd bool) {
	c := name
	if i := bytes.IndexByte(c, 0); i >= 0 {
		c = c[:i]
	}
	switch {
	case asciiEqualFold(c, "general"):
		return "", true, false
	case asciiEqualFold(c, "%general"):
		return string(c[1:]), false, false
	}
	section, odd = qtName(name)
	return section, false, odd
}

func asciiEqualFold(b []byte, s string) bool {
	if len(b) != len(s) {
		return false
	}
	for i := range b {
		x, y := b[i], s[i]
		if 'A' <= x && x <= 'Z' {
			x += 'a' - 'A'
		}
		if 'A' <= y && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

// GetKey returns a key's value in a section, as the text after its '=' up
// to a comment, and how many lines set it. Of several, it returns the last
// one's value, the one QSettings uses.
func GetKey(conf []byte, section, key string) (string, int) {
	cur, val, n := "", "", 0
	for _, ln := range parseLines(conf) {
		if ln.header {
			cur = ln.section
		} else if cur == section && ln.hasKey && ln.key == key {
			val = string(ln.value)
			n++
		}
	}
	return val, n
}

// SetKeys sets (non-nil) or deletes (nil) keys in one section and leaves
// every other byte of the file untouched. A key that occurs more than once
// in the section is collapsed to one line. Missing keys are added right
// after the section header; a missing section is appended.
func SetKeys(conf []byte, section string, set map[string]*string) []byte {
	eol := "\n"
	if bytes.Contains(conf, []byte("\r\n")) {
		eol = "\r\n"
	}
	var out bytes.Buffer
	cur := ""
	written := map[string]bool{}
	found := false
	headerAt := -1 // output offset right after the section header
	for _, ln := range parseLines(conf) {
		if ln.header {
			cur = ln.section
			out.Write(ln.raw)
			if cur == section && !found {
				found = true
				if !bytes.HasSuffix(ln.raw, []byte("\n")) {
					out.WriteString(eol)
				}
				headerAt = out.Len()
			}
			continue
		}
		if cur == section && ln.hasKey {
			if v, managed := set[ln.key]; managed {
				if v != nil && !written[ln.key] {
					term := ln.raw[len(ln.body):]
					if len(term) == 0 {
						term = []byte(eol)
					}
					out.WriteString(ln.key + "=" + *v)
					out.Write(term)
				}
				written[ln.key] = true
				continue
			}
		}
		out.Write(ln.raw)
	}
	var missing []string
	for k, v := range set {
		if v != nil && !written[k] {
			missing = append(missing, k)
		}
	}
	if len(missing) == 0 {
		return out.Bytes()
	}
	slices.Sort(missing)
	var add strings.Builder
	for _, k := range missing {
		add.WriteString(k + "=" + *set[k] + eol)
	}
	b := out.Bytes()
	if headerAt >= 0 {
		return append(b[:headerAt:headerAt], append([]byte(add.String()), b[headerAt:]...)...)
	}
	if len(b) > 0 && !bytes.HasSuffix(b, []byte("\n")) {
		b = append(b, eol...)
	}
	return append(b, []byte("["+section+"]"+eol+add.String())...)
}

// HasSection reports whether conf has a [section] header.
func HasSection(conf []byte, section string) bool {
	for _, ln := range parseLines(conf) {
		if ln.header && ln.section == section {
			return true
		}
	}
	return false
}

// unmanagedLines lists the lines of conf that do not set one of keys in
// section: the lines an edit of those keys must leave as they are.
func unmanagedLines(conf []byte, section string, keys []string) []iniLine {
	var out []iniLine
	cur := ""
	for _, ln := range parseLines(conf) {
		if ln.header {
			cur = ln.section
		} else if cur == section && ln.hasKey && slices.Contains(keys, ln.key) {
			continue
		}
		out = append(out, ln)
	}
	return out
}

// CheckOnlyKeysChanged is the last check before ebook_sync writes a Kobo's
// settings file: it fails unless after differs from before only in lines
// that set one of keys in section, and QSettings reads every other line of
// after as it reads it in before. The only other differences it allows are
// the ones SetKeys makes to add such lines: a line end added to a last line
// that had none, and the section's header appended when it was missing.
func CheckOnlyKeysChanged(before, after []byte, section string, keys []string) error {
	b := unmanagedLines(before, section, keys)
	a := unmanagedLines(after, section, keys)
	if !HasSection(before, section) && len(a) == len(b)+1 {
		if last := a[len(a)-1]; last.header && last.section == section {
			a = a[:len(a)-1]
		}
	}
	if len(a) != len(b) {
		return fmt.Errorf("the edit would change %d other line(s) of the settings file", max(len(a), len(b))-min(len(a), len(b)))
	}
	for i := range b {
		if !bytes.Equal(a[i].body, b[i].body) {
			return fmt.Errorf("the edit would change the line %q of the settings file", b[i].body)
		}
		bEnd, aEnd := b[i].raw[len(b[i].body):], a[i].raw[len(a[i].body):]
		if !bytes.Equal(aEnd, bEnd) && !(len(bEnd) == 0 && (string(aEnd) == "\n" || string(aEnd) == "\r\n")) {
			return fmt.Errorf("the edit would change the line end after %q in the settings file", b[i].body)
		}
		if !sameReading(a[i], b[i]) {
			return fmt.Errorf("the edit would change how the Kobo reads the line %q of the settings file", b[i].body)
		}
	}
	return nil
}
