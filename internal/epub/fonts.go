package epub

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"io"
	"path"
	"strings"
)

const (
	MaxFontBytes = 10 << 20 // plan section 4.3
	MaxFonts     = 30

	maxFontTables    = 100
	maxFontsInOne    = 64
	maxUnpackedBytes = 3 * MaxFontBytes
)

func hasFontExt(p string) bool {
	switch strings.ToLower(path.Ext(p)) {
	case ".ttf", ".otf", ".woff", ".woff2", ".ttc":
		return true
	}
	return false
}

// processFonts enforces font limits, and leaves out what is no font; obfuscated
// fonts are left untouched.
func (b *Book) processFonts() {
	count := 0
	for _, it := range b.Pkg.Items() {
		if !isFontType(it.MediaType) && !hasFontExt(it.Path) {
			continue
		}
		data := b.Files.Get(it.Path)
		reason := ""
		switch {
		case len(data) > MaxFontBytes:
			reason = "it is larger than 10 MB"
		case count >= MaxFonts:
			reason = "the book has more than 30 fonts"
		case !b.DRM.ObfuscatedFonts[it.Path]:
			if err := checkFont(data); err != nil {
				reason = err.Error()
			}
		}
		if reason != "" {
			b.leaveOut(it, "FNT-001", "Removed the font %s because %s; the reader will use its own font instead.", it.Path, reason)
			continue
		}
		b.checked[it.Path] = true
		count++
	}
}

var (
	errNoFont      = errors.New("it is not a valid font file")
	errDamagedFont = errors.New("it is damaged")
)

// checkFont looks at the tables of a font that every reader needs, to see that
// they are there and do not lead outside. The drawings of the letters are not
// looked at.
func checkFont(b []byte) error {
	if len(b) < 12 {
		return errNoFont
	}
	switch string(b[:4]) {
	case "ttcf":
		return checkFontCollection(b)
	case "wOFF":
		return checkWOFF(b)
	case "wOF2":
		return checkWOFF2(b)
	}
	return checkFontAt(b, 0)
}

// checkFontCollection checks a file with several fonts in it.
func checkFontCollection(b []byte) error {
	n := binary.BigEndian.Uint32(b[8:])
	if n == 0 || n > maxFontsInOne || len(b) < 12+4*int(n) {
		return errDamagedFont
	}
	for i := range int(n) {
		at := binary.BigEndian.Uint32(b[12+4*i:])
		if uint64(at) > uint64(len(b)) {
			return errDamagedFont
		}
		if err := checkFontAt(b, int(at)); err != nil {
			return err
		}
	}
	return nil
}

// checkFontAt checks the TrueType or OpenType font that begins at a place in b.
func checkFontAt(b []byte, at int) error {
	d := b[at:]
	if len(d) < 12 {
		return errDamagedFont
	}
	switch string(d[:4]) {
	case "\x00\x01\x00\x00", "true", "OTTO":
	default:
		return errNoFont
	}
	n := int(binary.BigEndian.Uint16(d[4:]))
	if n > maxFontTables || len(d) < 12+16*n {
		return errDamagedFont
	}
	tables := map[string][]byte{}
	for i := range n {
		e := d[12+16*i:]
		name, from, size := string(e[:4]), uint64(binary.BigEndian.Uint32(e[8:])), uint64(binary.BigEndian.Uint32(e[12:]))
		if tables[name] != nil || from+size > uint64(len(b)) {
			return errDamagedFont
		}
		tables[name] = b[from : from+size : from+size]
	}
	return checkTables(tables)
}

// checkWOFF checks a font that is packed for the web, table by table.
func checkWOFF(b []byte) error {
	if len(b) < 44 {
		return errDamagedFont
	}
	n := int(binary.BigEndian.Uint16(b[12:]))
	if n > maxFontTables || len(b) < 44+20*n || uint64(binary.BigEndian.Uint32(b[8:])) != uint64(len(b)) {
		return errDamagedFont
	}
	tables, total := map[string][]byte{}, uint64(0)
	for i := range n {
		e := b[44+20*i:]
		name := string(e[:4])
		from, packed, size := uint64(binary.BigEndian.Uint32(e[4:])), uint64(binary.BigEndian.Uint32(e[8:])), uint64(binary.BigEndian.Uint32(e[12:]))
		if total += size; tables[name] != nil || from+packed > uint64(len(b)) || packed > size || total > maxUnpackedBytes {
			return errDamagedFont
		}
		table := b[from : from+packed : from+packed]
		if packed < size {
			r, err := zlib.NewReader(bytes.NewReader(table))
			if err != nil {
				return errDamagedFont
			}
			table = make([]byte, size)
			if _, err := io.ReadFull(r, table); err != nil {
				return errDamagedFont
			}
			if more, err := io.Copy(io.Discard, io.LimitReader(r, 1)); more != 0 || err != nil {
				return errDamagedFont
			}
		}
		tables[name] = table
	}
	return checkTables(tables)
}

// checkTables checks the tables that every font needs.
func checkTables(t map[string][]byte) error {
	u16 := func(b []byte, at int) int { return int(binary.BigEndian.Uint16(b[at:])) }
	head, maxp, hhea, hmtx, cmap := t["head"], t["maxp"], t["hhea"], t["hmtx"], t["cmap"]
	if len(head) < 54 || len(maxp) < 6 || len(hhea) < 36 || len(cmap) < 4 {
		return errDamagedFont
	}
	letters, widths, unit := u16(maxp, 4), u16(hhea, 34), u16(head, 18)
	if binary.BigEndian.Uint32(head[12:]) != 0x5F0F3CF5 || unit < 16 || unit > 16384 || u16(head, 50) > 1 ||
		letters == 0 || widths == 0 || widths > letters || len(hmtx) < 4*widths {
		return errDamagedFont
	}
	lists := u16(cmap, 2)
	if lists == 0 || len(cmap) < 4+8*lists {
		return errDamagedFont
	}
	for i := range lists {
		if uint64(binary.BigEndian.Uint32(cmap[4+8*i+4:]))+4 > uint64(len(cmap)) {
			return errDamagedFont
		}
	}
	switch {
	case t["CFF "] != nil:
		return checkCFF(t["CFF "])
	case t["CFF2"] != nil:
		if t["CFF2"][0] != 2 {
			return errDamagedFont
		}
		return nil
	case t["glyf"] == nil:
		return errDamagedFont
	}
	// Where the drawing of each letter begins.
	loca, long := t["loca"], u16(head, 50) == 1
	size := 2
	if long {
		size = 4
	}
	if len(loca) < size*(letters+1) {
		return errDamagedFont
	}
	last := uint64(0)
	for i := range letters + 1 {
		at := uint64(0)
		if long {
			at = uint64(binary.BigEndian.Uint32(loca[4*i:]))
		} else {
			at = 2 * uint64(u16(loca, 2*i))
		}
		if at < last || at > uint64(len(t["glyf"])) {
			return errDamagedFont
		}
		last = at
	}
	return nil
}

// checkCFF checks the beginning of the table that has the drawings of an
// OpenType font: a header, then four lists (names, settings, texts, and pieces
// that the drawings share).
func checkCFF(b []byte) error {
	if len(b) < 4 || b[0] != 1 || int(b[2]) < 4 || int(b[2]) > len(b) {
		return errDamagedFont
	}
	b = b[b[2]:]
	for list := range 4 {
		if len(b) < 2 {
			return errDamagedFont
		}
		n := int(binary.BigEndian.Uint16(b))
		b = b[2:]
		if n == 0 {
			if list < 2 {
				return errDamagedFont
			}
			continue
		}
		if len(b) < 1 || b[0] == 0 || b[0] > 4 || len(b) < 1+int(b[0])*(n+1) {
			return errDamagedFont
		}
		size := int(b[0])
		at := func(i int) uint64 {
			v := uint64(0)
			for _, c := range b[1+size*i : 1+size*(i+1)] {
				v = v<<8 | uint64(c)
			}
			return v
		}
		last := uint64(1)
		if at(0) != 1 {
			return errDamagedFont
		}
		for i := range n + 1 {
			if at(i) < last {
				return errDamagedFont
			}
			last = at(i)
		}
		data := b[1+size*(n+1):]
		if last-1 > uint64(len(data)) {
			return errDamagedFont
		}
		b = data[last-1:]
	}
	return nil
}

// checkWOFF2 checks the beginning of a font that is packed for the web in the
// newer way, which this program cannot unpack: its sizes, and the names of its
// tables.
func checkWOFF2(b []byte) error {
	if len(b) < 48 {
		return errDamagedFont
	}
	n := int(binary.BigEndian.Uint16(b[12:]))
	packed := uint64(binary.BigEndian.Uint32(b[20:]))
	if n > maxFontTables || uint64(binary.BigEndian.Uint32(b[8:])) != uint64(len(b)) || packed == 0 || binary.BigEndian.Uint32(b[16:]) > maxUnpackedBytes {
		return errDamagedFont
	}
	if string(b[4:8]) == "ttcf" {
		return nil // more than one font: the list of tables is another one
	}
	pos, total, names := 48, uint64(0), map[string]bool{}
	number := func() uint64 { // seven bits in each byte, the last without a mark
		v := uint64(0)
		for range 5 {
			if pos >= len(b) {
				break
			}
			c := b[pos]
			pos++
			if v = v<<7 | uint64(c&0x7F); c&0x80 == 0 {
				return v
			}
		}
		return maxUnpackedBytes + 1
	}
	for range n {
		if pos >= len(b) {
			return errDamagedFont
		}
		flags := b[pos]
		pos++
		name := ""
		switch k := int(flags & 0x3F); {
		case k < len(woff2Names)/4:
			name = woff2Names[4*k : 4*k+4]
		case k < 63:
			name = itoa(k)
		case pos+4 > len(b):
			return errDamagedFont
		default:
			name = string(b[pos : pos+4])
			pos += 4
		}
		if names[name] {
			return errDamagedFont
		}
		names[name] = true
		total += number()
		outlines := name == "glyf" || name == "loca"
		if way := flags >> 6; outlines && way == 0 || !outlines && way != 0 {
			total += number()
		}
		if total > 2*maxUnpackedBytes {
			return errDamagedFont
		}
	}
	if uint64(pos)+packed > uint64(len(b)) || !names["head"] || !names["maxp"] || !names["hhea"] || !names["hmtx"] || !names["cmap"] ||
		!(names["glyf"] && names["loca"] || names["CFF "] || names["CFF2"]) {
		return errDamagedFont
	}
	return nil
}

// woff2Names are the first tables that WOFF 2 names by a number, from 0 on.
const woff2Names = "cmapheadhheahmtxmaxpnameOS/2postcvt fpgmglyflocaprepCFF "
