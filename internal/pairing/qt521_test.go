package pairing

import (
	"bytes"
	"maps"
	"slices"
	"strings"
	"testing"
)

// This file ports the INI reader of QSettings in Qt 5.2.1, the version the
// Kobo's firmware 4.x is built with, from src/corelib/io/qsettings.cpp
// (readIniLine, readIniFile, readIniSection, iniUnescapedKey, the charTraits
// table) and QByteArray::toInt with base 16 (qstrtoll). It follows that code
// statement by statement, not Go style, so that the tests can check
// parseLines against what the Kobo does.

const (
	qtTraitSpace   = 1
	qtTraitSpecial = 2
)

// qtCharTraits is charTraits: Space is '\t', '\n', '\r' and ' '; Special
// is '\n', '\r', '"', ';', '=' and '\\'.
func qtCharTraits(c byte) int {
	switch c {
	case '\t', ' ':
		return qtTraitSpace
	case '\n', '\r':
		return qtTraitSpace | qtTraitSpecial
	case '"', ';', '=', '\\':
		return qtTraitSpecial
	}
	return 0
}

// qtReadIniLine is QConfFileSettingsPrivate::readIniLine.
func qtReadIniLine(data []byte, dataPos *int) (lineStart, lineLen, equalsPos int, ok bool) {
	dataLen := len(data)
	inQuotes := false
	equalsPos = -1
	lineStart = *dataPos
	for lineStart < dataLen && qtCharTraits(data[lineStart])&qtTraitSpace != 0 {
		lineStart++
	}
	i := lineStart
outer:
	for i < dataLen {
		for qtCharTraits(data[i])&qtTraitSpecial == 0 {
			i++
			if i == dataLen {
				break outer
			}
		}
		ch := data[i]
		i++
		switch {
		case ch == '=':
			if !inQuotes && equalsPos == -1 {
				equalsPos = i - 1
			}
		case ch == '\n' || ch == '\r':
			if i == lineStart+1 {
				lineStart++
			} else if !inQuotes {
				i--
				break outer
			}
		case ch == '\\':
			if i < dataLen {
				ch := data[i]
				i++
				if i < dataLen {
					ch2 := data[i]
					// \n, \r, \r\n, and \n\r are legitimate line terminators in INI files
					if (ch == '\n' && ch2 == '\r') || (ch == '\r' && ch2 == '\n') {
						i++
					}
				}
			}
		case ch == '"':
			inQuotes = !inQuotes
		default: // ';'
			if i == lineStart+1 {
				// while (i < dataLen && ((ch = data.at(i) != '\n') && ch != '\r'))
				// assigns ch the result of the comparison, so only '\n' ends
				// the comment.
				for i < dataLen && data[i] != '\n' {
					i++
				}
				lineStart = i
			} else if !inQuotes {
				i--
				break outer
			}
		}
	}
	*dataPos = i
	lineLen = i - lineStart
	return lineStart, lineLen, equalsPos, lineLen > 0
}

func qtIsSpace(c byte) bool { return c == ' ' || '\t' <= c && c <= '\r' }

// qtToInt16 is QByteArray::toInt(&ok, 16): qstrtoll on the bytes up to the
// first NUL, which must use all of them.
func qtToInt16(chunk []byte) (int, bool) {
	num := append(bytes.Clone(chunk), 0)
	num = num[:bytes.IndexByte(num, 0)+1]
	if num[0] == 0 {
		return 0, false
	}
	pos := 0 // where c is
	c := num[pos]
	for qtIsSpace(c) {
		pos++
		c = num[pos]
	}
	neg := false
	if c == '-' {
		neg = true
		pos++
		c = num[pos]
	} else if c == '+' {
		pos++
		c = num[pos]
	}
	if c == '0' && (num[pos+1] == 'x' || num[pos+1] == 'X') {
		pos += 2
		c = num[pos]
	}
	acc, any := 0, false
	for {
		var d int
		switch {
		case '0' <= c && c <= '9':
			d = int(c - '0')
		case 'a' <= c && c <= 'z':
			d = int(c-'a') + 10
		case 'A' <= c && c <= 'Z':
			d = int(c-'A') + 10
		default:
			d = 16
		}
		if d >= 16 {
			break
		}
		any = true
		acc = acc*16 + d
		pos++
		c = num[pos]
	}
	if !any || num[pos] != 0 { // *endptr != '\0'
		return 0, false
	}
	if neg {
		acc = -acc
	}
	return acc, true
}

// qtUnescapedKey is QSettingsPrivate::iniUnescapedKey.
func qtUnescapedKey(key []byte, from, to int) string {
	var result strings.Builder
	i := from
	for i < to {
		ch := int(key[i])
		if ch == '\\' {
			result.WriteByte('/')
			i++
			continue
		}
		if ch != '%' || i == to-1 {
			result.WriteRune(rune(ch)) // QLatin1Char
			i++
			continue
		}
		numDigits := 2
		firstDigitPos := i + 1
		ch = int(key[i+1])
		if ch == 'U' {
			firstDigitPos++
			numDigits = 4
		}
		if firstDigitPos+numDigits > to {
			result.WriteByte('%')
			i++
			continue
		}
		v, ok := qtToInt16(key[firstDigitPos : firstDigitPos+numDigits])
		if !ok {
			result.WriteByte('%')
			i++
			continue
		}
		result.WriteRune(rune(uint16(v))) // QChar(int) keeps the low 16 bits
		i = firstDigitPos + numDigits
	}
	return result.String()
}

// qstricmp compares C strings, so a NUL ends them, ignoring the case of
// Latin-1 letters.
func qstricmp(b []byte, s string) bool {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	lower := func(c byte) byte {
		if 'A' <= c && c <= 'Z' || 0xc0 <= c && c <= 0xde && c != 0xd7 {
			return c + 0x20
		}
		return c
	}
	if len(b) != len(s) {
		return false
	}
	for i := range b {
		if lower(b[i]) != lower(s[i]) {
			return false
		}
	}
	return true
}

// qtReadIniFile is QConfFileSettingsPrivate::readIniFile: the file's data
// by section, named as QSettings keys them ("" for [General], otherwise the
// name and a '/'), the data of a section that occurs more than once joined
// with "\n".
func qtReadIniFile(data []byte) map[string][]byte {
	sections := map[string][]byte{}
	currentSection := ""
	currentSectionStart := 0
	dataPos := 0
	flush := func(lineStart int) { // FLUSH_CURRENT_SECTION
		sectionData := sections[currentSection]
		if len(sectionData) > 0 {
			sectionData = append(sectionData, '\n')
		}
		sections[currentSection] = append(sectionData, data[currentSectionStart:lineStart]...)
	}
	for {
		lineStart, lineLen, _, ok := qtReadIniLine(data, &dataPos)
		if !ok {
			break
		}
		if data[lineStart] != '[' {
			continue
		}
		flush(lineStart)
		var iniSection []byte
		if idx := bytes.IndexByte(data[lineStart:], ']'); idx == -1 || lineStart+idx >= lineStart+lineLen {
			iniSection = data[lineStart+1 : lineStart+lineLen]
		} else {
			iniSection = data[lineStart+1 : lineStart+idx]
		}
		iniSection = bytes.Trim(iniSection, " \t\n\v\f\r") // QByteArray::trimmed
		switch {
		case qstricmp(iniSection, "general"):
			currentSection = ""
		case qstricmp(iniSection, "%general"):
			currentSection = latin1(iniSection[1:]) + "/"
		default:
			currentSection = qtUnescapedKey(iniSection, 0, len(iniSection)) + "/"
		}
		currentSectionStart = dataPos
	}
	flush(len(data))
	return sections
}

func latin1(b []byte) string {
	var s strings.Builder
	for _, c := range b {
		if c == 0 {
			break // QLatin1String(const char *) stops at a NUL
		}
		s.WriteRune(rune(c))
	}
	return s.String()
}

// qtReadIniSection is QConfFileSettingsPrivate::readIniSection, keeping
// each value as written: the bytes from after the '=' to the end of the
// line as readIniLine ends it.
func qtReadIniSection(section string, data []byte, settings map[string]string) {
	dataPos := 0
	for {
		lineStart, lineLen, equalsPos, ok := qtReadIniLine(data, &dataPos)
		if !ok {
			return
		}
		if equalsPos == -1 {
			continue
		}
		keyEnd := equalsPos
		for keyEnd > lineStart && (data[keyEnd-1] == ' ' || data[keyEnd-1] == '\t') {
			keyEnd--
		}
		settings[section+qtUnescapedKey(data, lineStart, keyEnd)] = string(data[equalsPos+1 : lineStart+lineLen])
	}
}

// qtRead returns every key QSettings in Qt 5.2.1 reads from conf, by its
// full name ("section/key", or "key" in [General]), with its value as
// written. Sections are read in the order of the QMap that holds them, by
// name; a key set twice has the value read last.
func qtRead(conf []byte) map[string]string {
	sections := qtReadIniFile(conf)
	settings := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(sections)) {
		qtReadIniSection(name, sections[name], settings)
	}
	return settings
}

// modelRead reads conf with parseLines into the map qtRead makes.
func modelRead(conf []byte) map[string]string {
	type kv struct{ key, value string }
	bySection := map[string][]kv{}
	prefix := ""
	for _, ln := range parseLines(conf) {
		switch {
		case ln.header && ln.general:
			prefix = ""
		case ln.header:
			prefix = ln.section + "/"
		case ln.hasKey:
			bySection[prefix] = append(bySection[prefix], kv{ln.key, string(ln.value)})
		}
	}
	settings := map[string]string{}
	for _, p := range slices.Sorted(maps.Keys(bySection)) {
		for _, e := range bySection[p] {
			settings[p+e.key] = e.value
		}
	}
	return settings
}

// modelReads reports whether conf is a file parseLines claims to read as
// QSettings does: no line runs on into the next, no carriage return is
// alone, and no name has a '%' that QSettings may read otherwise.
func modelReads(conf []byte) bool {
	for _, ln := range parseLines(conf) {
		if cr := bytes.Count(ln.raw, []byte("\r")); ln.more || ln.odd || cr > 1 || cr == 1 && !bytes.HasSuffix(ln.raw, []byte("\r\n")) {
			return false
		}
	}
	return true
}

// qtReadingCases are settings files that QSettings reads in ways that are
// easy to get wrong.
var qtReadingCases = []string{
	stockConf,
	"[OneStoreServices]\napi_endpoint=x\n",
	"[OneStoreServices] ; note\napi_endpoint=x\n",
	"  [ OneStoreServices ]  \napi_endpoint=x\n",
	"[OneStoreServices]trailing\napi_endpoint=x\n",
	"[OneStoreServices;x]\napi_endpoint=x\n",
	"[OneStoreServices\napi_endpoint=x\n",
	"[onestoreservices]\napi_endpoint=x\n",
	"[Other] x\napi_endpoint=x\n",
	"[OneStoreServices]\napi_endpoint=a\napi_endpoint=b\n",
	"[OneStoreServices]\napi_endpoint=a\n[Other]\n[OneStoreServices]\napi_endpoint=b\n",
	"[OneStoreServices]\n;api_endpoint=x\n",
	"[OneStoreServices]\n\"api_endpoint\"=x\n",
	"[OneStoreServices]\napi_endpoint;=x\n",
	"[OneStoreServices]\n\t api_endpoint \t= x ; note\n",
	"[OneStoreServices]\n\vapi_endpoint=x\n",
	"[OneStoreServices]\n\fapi_endpoint=x\n",
	"[OneStoreServices]\napi_endpoint\v=x\n",
	"\xef\xbb\xbf[OneStoreServices]\napi_endpoint=x\n",
	"\xef\xbb\xbf[A]\nk=v\n[OneStoreServices]\napi_endpoint=x\n",
	"[A]\n\xef\xbb\xbf[OneStoreServices]\napi_endpoint=x\n",
	"\xc2\xa0[OneStoreServices]\napi_endpoint=x\n",
	"[OneStoreServices]\nk=\"a;b\"\napi_endpoint=x\n",
	"[OneStoreServices]\nk=\"a\\\"b\"\napi_endpoint=x\n",
	"[OneStoreServices]\nk=a\\;b\napi_endpoint=x\n",
	"[OneStoreServices]\nk=a\\=b=c\napi_endpoint=x\n",
	// After a comment, the next line's leading white space is not skipped.
	"[OneStoreServices]\n;note\n  api_endpoint=x\n",
	"[OneStoreServices]\n;note\n\n\r\n  api_endpoint=x\n",
	"[OneStoreServices]\n;note\n  \n  api_endpoint=x\n",
	"[OneStoreServices]\nk=v ;note\n\tapi_endpoint=x\n",
	"[A]\n;note\n  [OneStoreServices]\napi_endpoint=x\n",
	"[OneStoreServices] ;note\n api_endpoint=x\n",
	";one\n;two\n [OneStoreServices]\napi_endpoint=x\n",
	// Escapes in names.
	"[OneStoreServices]\n%61pi_endpoint=x\n",
	"[OneStoreServices]\n%U0061pi_endpoint=x\n",
	"[One%53toreServices]\napi_endpoint=x\n",
	"[OneStoreServices]\napi_endpoint=a\n[One%53toreServices]\napi_endpoint=b\n",
	"[OneStoreServices]\napi%5fendpoint=x\n",
	"[OneStoreServices]\napi_endpoint%=x\n",
	"[OneStoreServices]\napi_endpoint%4=x\n",
	"[OneStoreServices]\nsub\\api_endpoint=x\n",
	"OneStoreServices\\api_endpoint=x\n[A]\n",
	"[General]\nOneStoreServices%2Fapi_endpoint=x\n",
	"[GENERAL]\nk=v\n[%General]\nk=w\n",
	// Qt compares [General] and [%General] as C strings: a NUL ends them.
	"[GENERAL\x00x]\nk=v\n[%general\x00y]\nk=w\n[OneStoreServices]\napi_endpoint=x\n",
	"[]\nk=v\n[ ]\nj=w\n",
	"k=v\n[General]\nj=w\n",
	"[OneStoreServices]\napi_endpoint = \"https://x\" \n",
	"[OneStoreServices]\r\napi_endpoint=x\r\n",
	"[A]\nk=v\\\\\n[OneStoreServices]\napi_endpoint=x\n",
}

// TestQtReading checks parseLines against the port of Qt 5.2.1 on files
// that are easy to read wrong, and spells out a few of them.
func TestQtReading(t *testing.T) {
	for _, conf := range qtReadingCases {
		if !modelReads([]byte(conf)) {
			t.Errorf("%q: parseLines does not claim to read it", conf)
			continue
		}
		if got, want := modelRead([]byte(conf)), qtRead([]byte(conf)); !maps.Equal(got, want) {
			t.Errorf("%q:\nparseLines reads %q\nQt 5.2.1 reads   %q", conf, got, want)
		}
	}
	for _, c := range []struct {
		conf string
		val  string
		n    int
	}{
		{"[OneStoreServices]\n\t api_endpoint \t= x ; note\n", " x ", 1},
		{"[OneStoreServices]\n\vapi_endpoint=x\n", "", 0},
		{"\xef\xbb\xbf[OneStoreServices]\napi_endpoint=x\n", "", 0},
		{"[OneStoreServices]\n;note\n  api_endpoint=x\n", "", 0},
		{"[OneStoreServices]\n%61pi_endpoint=x\n", "x", 1},
		{"[OneStoreServices]\napi_endpoint=a\n[One%53toreServices]\napi_endpoint=b\n", "b", 2},
	} {
		if val, n := GetKey([]byte(c.conf), Section, "api_endpoint"); val != c.val || n != c.n {
			t.Errorf("%q: api_endpoint %q (%d lines), want %q (%d)", c.conf, val, n, c.val, c.n)
		}
	}
}

// TestQtOddNames checks that a name parseLines calls odd is one Qt 5.2.1
// can read as something else than a '%' and what follows.
func TestQtOddNames(t *testing.T) {
	for name, qt := range map[string]string{
		"a%+61":  "a\x06" + "1",
		"a% 61":  "a\x06" + "1",
		"%U0x61": "a",
		"%U+061": "a",
		"%zz":    "%zz",
		"%-1x":   "￿x",
	} {
		got, odd := qtName([]byte(name))
		if !odd {
			t.Errorf("%q is not odd (read as %q)", name, got)
		}
		if q := qtUnescapedKey([]byte(name), 0, len(name)); q != qt {
			t.Errorf("Qt reads %q as %q, the test says %q", name, q, qt)
		}
	}
}
