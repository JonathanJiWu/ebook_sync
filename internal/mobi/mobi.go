// Package mobi reads the formats of Kindle books and converts them to EPUB 3:
// MOBI 6 (Mobipocket) and KF8, which is also known as AZW3.
package mobi

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"html"
	"math"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/encoding/charmap"

	"github.com/JonathanJiWu/ebook_sync/internal/epub"
	"github.com/JonathanJiWu/ebook_sync/internal/imaging"
	"github.com/JonathanJiWu/ebook_sync/internal/model"
)

// Variants.
const (
	VariantMOBI6  = "mobi6"
	VariantHybrid = "hybrid"
	VariantKF8    = "kf8"
)

// Limits of one book. A few bytes of a damaged or crafted file can ask for
// enormous amounts of memory and time.
const (
	MaxText    = 64 << 20 // the decompressed text, in bytes
	maxParts   = 9900     // chapters and pictures; an EPUB may have 10,000 files
	maxPhrases = 1 << 20  // phrases in the compression tables
	maxNames   = 100      // authors, and subjects
)

// Book is a book in a MOBI file.
type Book struct {
	Title       string
	Authors     []string
	Publisher   string
	Description string
	Date        string
	Language    string
	ISBN        string
	ASIN        string
	Subjects    []string
	Text        []byte // decompressed markup in the book's encoding
	UTF8        bool
	CoverIndex  int // of the pictures and fonts, from 1
	Variant     string
	RightToLeft bool // the pages are turned from left to right
	FixedLayout bool // each page is laid out like a sheet of paper

	head  []byte     // the record that tells where the parts of the book are
	newer int        // the first record of the same book in KF8, or 0
	kf8   *kf8Book   // for a KF8 book
	toc   []tocEntry // the list of contents
	noTOC bool       // the file has a list of contents that cannot be read
}

type pdb struct {
	data    []byte
	offsets []int
}

func (p *pdb) record(i int) []byte {
	if i < 0 || i >= len(p.offsets) {
		return nil
	}
	end := len(p.data)
	if i+1 < len(p.offsets) {
		end = p.offsets[i+1]
	}
	return p.data[p.offsets[i]:end]
}

func be16(b []byte, off int) int {
	if off < 0 || off+2 > len(b) {
		return 0
	}
	return int(binary.BigEndian.Uint16(b[off:]))
}

func be32(b []byte, off int) uint32 {
	if off < 0 || off+4 > len(b) {
		return 0xFFFFFFFF
	}
	return binary.BigEndian.Uint32(b[off:])
}

// number reads a position, a length or a count. Anything beyond the largest
// possible file becomes half a billion, so that sums of two stay positive on
// 32-bit computers.
func number(b []byte, off int) int {
	return int(min(be32(b, off), 1<<29))
}

func damaged(format string, args ...any) error {
	return model.Rejectf("MOBI-001", model.RejectDamaged, "This MOBI file is damaged: "+format+".", args...)
}

func tooLong() error {
	return model.Rejectf("MOBI-005", model.RejectTooLarge, "This MOBI book's text is larger than %d MB.", MaxText>>20)
}

func tooMany() error {
	return model.Rejectf("MOBI-011", model.RejectTooLarge, "This MOBI book has too many chapters and pictures (more than %d).", maxParts)
}

func protected() error {
	return model.Rejectf("DRM-010", model.RejectDRM, "This book is copy-protected (Kindle DRM), so ebook_sync cannot send it.")
}

func palmDOC() error {
	return model.Rejectf("MOBI-004", model.RejectUnsupported, "This is a plain PalmDOC file, which is not supported; convert it to TXT or EPUB.")
}

// typeOf is the type in the header of a MOBI or PalmDOC file.
func typeOf(data []byte) string { return string(data[min(60, len(data)):min(68, len(data))]) }

func isProtectedKFX(data []byte) bool { return bytes.HasPrefix(data, []byte("\xeaDRMION\xee")) }

// isKFX: what follows the mark is a small number, which no text has there.
func isKFX(data []byte) bool {
	return len(data) >= 6 && string(data[:4]) == "CONT" && data[4] < 16 && data[5] == 0
}

func isTopaz(data []byte) bool { return bytes.HasPrefix(data, []byte("TPZ")) }

// Recognized reports whether data is a file for Kindles or Palms. Convert reads
// MOBI 6 and KF8 files, and says of the others what they are.
func Recognized(data []byte) bool {
	t := typeOf(data)
	return t == "BOOKMOBI" || t == "TEXtREAd" || isTopaz(data) || isKFX(data) || isProtectedKFX(data)
}

// open finds the records of a MOBI file.
func open(data []byte) (*pdb, error) {
	switch {
	case isProtectedKFX(data):
		return nil, protected()
	case isKFX(data):
		return nil, model.Rejectf("MOBI-013", model.RejectUnsupported, "This is a Kindle book in the newer KFX format, which cannot be converted. Look for it as an EPUB or AZW3 file.")
	case isTopaz(data):
		return nil, model.Rejectf("MOBI-002", model.RejectUnsupported, "This is a Topaz (.azw1/.tpz) book, which cannot be converted.")
	case typeOf(data) == "TEXtREAd":
		return nil, palmDOC()
	case len(data) < 78:
		return nil, damaged("too short")
	case typeOf(data) != "BOOKMOBI":
		return nil, model.Rejectf("MOBI-003", model.RejectUnsupported, "This file is not a MOBI book (type %q).", strings.Trim(typeOf(data), "\x00"))
	}
	n := be16(data, 76)
	p := &pdb{data: data}
	for i := 0; i < n; i++ {
		off := number(data, 78+8*i)
		if off >= len(data) || (i > 0 && off < p.offsets[i-1]) {
			return nil, damaged("record %d is out of place", i)
		}
		p.offsets = append(p.offsets, off)
	}
	if n < 2 {
		return nil, damaged("no text records")
	}
	return p, nil
}

// header reads the first record: the details of the book, and where its
// parts are.
func (p *pdb) header() (*Book, error) {
	rec0 := p.record(0)
	if len(rec0) < 16 {
		return nil, damaged("missing header")
	}
	if enc := be16(rec0, 12); enc != 0 {
		return nil, protected()
	}
	if string(rec0[16:min(20, len(rec0))]) != "MOBI" {
		return nil, palmDOC()
	}
	b := &Book{Variant: VariantMOBI6, head: rec0}
	hlen := number(rec0, 20)
	b.UTF8 = be32(rec0, 28) == 65001
	exthFlags := be32(rec0, 128)
	if off, l := number(rec0, 84), number(rec0, 88); off > 0 && off+l <= len(rec0) && l < 4096 {
		b.Title = epub.Unescape(decodeString(rec0[off:off+l], b.UTF8))
	}
	b.Language = localeLanguage(be32(rec0, 92))
	if exthFlags&0x40 != 0 && 16+hlen+12 <= len(rec0) && string(rec0[16+hlen:16+hlen+4]) == "EXTH" {
		pos := 16 + hlen + 12
		count := number(rec0, 16+hlen+8)
		for i := 0; i < count && pos+8 <= len(rec0); i++ {
			t := be32(rec0, pos)
			l := number(rec0, pos+4)
			if l < 8 || pos+l > len(rec0) {
				break
			}
			v := rec0[pos+8 : pos+l]
			limit := 4096
			if t == 103 { // the description
				limit = 64 << 10
			}
			s := strings.TrimSpace(decodeString(v[:min(len(v), limit)], b.UTF8))
			if t != 103 {
				s = epub.Unescape(s) // many programs write "Tom &amp; Jerry"
			}
			switch t {
			case 100:
				if s != "" && len(b.Authors) < maxNames {
					b.Authors = append(b.Authors, s)
				}
			case 101:
				b.Publisher = s
			case 103:
				b.Description = s
			case 104:
				b.ISBN = s
			case 105:
				if s != "" && len(b.Subjects) < maxNames {
					b.Subjects = append(b.Subjects, s)
				}
			case 106:
				b.Date = s
			case 113, 504:
				if b.ASIN == "" {
					b.ASIN = s
				}
			case 122:
				b.FixedLayout = s == "true"
			case 129: // the cover of a KF8 file
				if m := kindleRE.FindStringSubmatch(s); m != nil && m[1] == "embed" && b.CoverIndex == 0 {
					b.CoverIndex = base32(m[2])
				}
			case 525, 527: // the direction of writing, and that of turning pages
				if strings.HasSuffix(s, "rl") || s == "rtl" {
					b.RightToLeft = true
				}
			case 121:
				if n := number(v, 0); n > 0 && n < len(p.offsets) {
					b.newer = n
				}
			case 201:
				if len(v) >= 4 {
					if binary.BigEndian.Uint32(v) != 0xFFFFFFFF {
						b.CoverIndex = number(v, 0) + 1
					}
				}
			case 503:
				if s != "" {
					b.Title = s
				}
			case 524:
				if s != "" {
					b.Language = s
				}
			}
			pos += l
		}
	}
	if be32(rec0, 36) == 8 {
		b.Variant, b.newer = VariantKF8, 0
	} else if b.newer > 0 {
		b.Variant = VariantHybrid
	}
	return b, nil
}

// readText unpacks the text of a book, and reads its list of contents and the
// tables of a KF8 book.
func (p *pdb) readText(b *Book) error {
	compression, textLen, textRecs := be16(b.head, 0), number(b.head, 4), be16(b.head, 8)
	if bytes.HasPrefix(p.record(1), []byte("%MOP")) {
		return model.Rejectf("MOBI-013", model.RejectUnsupported, "This Kindle book (Print Replica) is a PDF inside, which cannot be converted. Look for it as an EPUB or AZW3 file.")
	}
	version, extraFlags := be32(b.head, 36), 0
	if number(b.head, 20) >= 0xE4 && version >= 5 && version != 0xFFFFFFFF {
		extraFlags = be16(b.head, 242)
	}
	if textLen > MaxText {
		return tooLong()
	}
	var huff *huffReader
	if compression == 17480 {
		huffRec, huffCount := number(b.head, 112), number(b.head, 116)
		if huffRec+huffCount > len(p.offsets) {
			return damaged("its compression tables are missing")
		}
		recs := make([][]byte, huffCount)
		for i := range recs {
			recs[i] = p.record(huffRec + i)
		}
		h, err := newHuffReader(recs)
		if err != nil {
			return damaged("%v", err)
		}
		huff = h
	} else if compression != 1 && compression != 2 {
		return model.Rejectf("MOBI-006", model.RejectUnsupported, "This MOBI book uses an unknown compression (%d).", compression)
	}
	var text bytes.Buffer
	for i := 1; i <= textRecs; i++ {
		r := p.record(i)
		if r == nil {
			return damaged("text record %d is missing", i)
		}
		r = r[:len(r)-min(len(r), trailingSize(r, extraFlags))]
		var out []byte
		var err error
		switch compression {
		case 1:
			out = r
		case 2:
			out, err = palmdoc(r)
		default:
			out, err = huff.unpack(r, 0)
		}
		if errors.Is(err, errTooLong) || text.Len()+len(out) > MaxText {
			return tooLong()
		}
		if err != nil {
			return damaged("text record %d: %v", i, err)
		}
		text.Write(out)
	}
	b.Text = text.Bytes()
	if textLen > 0 && textLen < len(b.Text) {
		b.Text = b.Text[:textLen]
	}
	var pieces []int
	if b.Variant == VariantKF8 {
		var err error
		if b.kf8, err = p.kf8(b.head, b.Text); err != nil {
			return err
		}
		pieces = b.kf8.pieces
	}
	if list := be32(b.head, 244); number(b.head, 20) >= 0xE8 && list != none && list != 0 {
		var err error
		b.toc, err = p.contents(number(b.head, 244), pieces, b.UTF8)
		b.noTOC = err != nil
	}
	return nil
}

// resources returns the records with pictures and fonts, and those after
// them.
func (p *pdb) resources(b *Book) [][]byte {
	first, end := number(b.head, 108), len(p.offsets)
	if b.newer > 0 {
		end = b.newer
	}
	var list [][]byte
	for r := first; first > 0 && r < end; r++ {
		list = append(list, p.record(r))
	}
	return list
}

func decodeString(b []byte, utf8 bool) string {
	if utf8 {
		return strings.ToValidUTF8(string(b), "")
	}
	out, _ := charmap.Windows1252.NewDecoder().Bytes(b)
	return string(out)
}

var localeMap = map[uint32]string{9: "en", 12: "fr", 7: "de", 10: "es", 16: "it", 17: "ja", 4: "zh", 25: "ru", 22: "pt", 19: "nl", 18: "ko", 29: "sv", 21: "pl"}

func localeLanguage(l uint32) string {
	if l == 0xFFFFFFFF {
		return ""
	}
	return localeMap[l&0xFF]
}

// trailingSize returns the number of trailing bytes to strip from a text record.
func trailingSize(data []byte, flags int) int {
	size := len(data)
	num := 0
	f := flags >> 1
	for f != 0 {
		if f&1 != 0 {
			num += backwardVarint(data, size-num)
		}
		f >>= 1
	}
	if flags&1 != 0 {
		if off := size - num - 1; off >= 0 {
			num += int(data[off]&0x3) + 1
		}
	}
	return num
}

func backwardVarint(data []byte, end int) int {
	result, shift := 0, 0
	for end > 0 {
		v := data[end-1]
		result |= int(v&0x7F) << shift
		shift += 7
		end--
		if v&0x80 != 0 || shift >= 28 {
			break
		}
	}
	return result
}

var errTooLong = errors.New("text too long")

// palmdoc decompresses PalmDOC LZ77.
func palmdoc(in []byte) ([]byte, error) {
	out := make([]byte, 0, min(len(in)*2, MaxText))
	for i := 0; i < len(in); {
		if len(out) > MaxText {
			return nil, errTooLong
		}
		c := in[i]
		i++
		switch {
		case c >= 1 && c <= 8:
			if i+int(c) > len(in) {
				return out, errors.New("truncated literal")
			}
			out = append(out, in[i:i+int(c)]...)
			i += int(c)
		case c <= 0x7F:
			out = append(out, c)
		case c >= 0xC0:
			out = append(out, ' ', c^0x80)
		default:
			if i >= len(in) {
				return out, errors.New("truncated pair")
			}
			pair := int(c)<<8 | int(in[i])
			i++
			dist := (pair >> 3) & 0x07FF
			length := (pair & 7) + 3
			if dist == 0 || dist > len(out) {
				return out, errors.New("bad back-reference")
			}
			for j := 0; j < length; j++ {
				out = append(out, out[len(out)-dist])
			}
		}
	}
	return out, nil
}

type huffEntry struct {
	data []byte
	done bool
	busy bool
}

type huffReader struct {
	dict1   [256]struct{ codelen, term, maxcode uint64 }
	mincode [33]uint64
	maxcode [33]uint64
	dict    []huffEntry
	size    int // of the phrases put together so far
}

func newHuffReader(recs [][]byte) (*huffReader, error) {
	if len(recs) == 0 || len(recs[0]) < 24 || !bytes.HasPrefix(recs[0], []byte("HUFF\x00\x00\x00\x18")) {
		return nil, errors.New("invalid HUFF record")
	}
	h := &huffReader{}
	huff := recs[0]
	off1, off2 := number(huff, 8), number(huff, 12)
	if off1+256*4 > len(huff) || off2+64*4 > len(huff) {
		return nil, errors.New("short HUFF record")
	}
	for i := 0; i < 256; i++ {
		v := uint64(be32(huff, off1+4*i))
		codelen, term, maxcode := v&0x1F, v&0x80, v>>8
		if codelen == 0 {
			return nil, errors.New("bad HUFF table")
		}
		h.dict1[i].codelen, h.dict1[i].term = codelen, term
		h.dict1[i].maxcode = ((maxcode + 1) << (32 - codelen)) - 1
	}
	h.mincode[0], h.maxcode[0] = 0, (1<<32)-1
	for codelen := 1; codelen <= 32; codelen++ {
		mn := uint64(be32(huff, off2+8*(codelen-1)))
		mx := uint64(be32(huff, off2+8*(codelen-1)+4))
		h.mincode[codelen] = mn << (32 - codelen)
		h.maxcode[codelen] = ((mx + 1) << (32 - codelen)) - 1
	}
	for _, cdic := range recs[1:] {
		if len(cdic) < 16 || !bytes.HasPrefix(cdic, []byte("CDIC\x00\x00\x00\x10")) {
			return nil, errors.New("invalid CDIC record")
		}
		phrases, bits := number(cdic, 8), number(cdic, 12)
		if bits > 16 {
			return nil, errors.New("bad CDIC record")
		}
		n := max(0, min(1<<bits, phrases-len(h.dict)))
		if 16+2*n > len(cdic) || len(h.dict)+n > maxPhrases {
			return nil, errors.New("too many CDIC phrases")
		}
		for i := 0; i < n; i++ {
			off := be16(cdic, 16+2*i)
			blen := be16(cdic, 16+off)
			start := 18 + off
			end := start + (blen & 0x7FFF)
			if end > len(cdic) {
				return nil, errors.New("short CDIC phrase")
			}
			h.dict = append(h.dict, huffEntry{data: cdic[start:end], done: blen&0x8000 != 0})
		}
	}
	return h, nil
}

func (h *huffReader) unpack(data []byte, depth int) ([]byte, error) {
	if depth > 32 {
		return nil, errors.New("HUFF recursion too deep")
	}
	bitsleft := len(data) * 8
	buf := make([]byte, len(data)+8)
	copy(buf, data)
	pos := 0
	x := binary.BigEndian.Uint64(buf[pos:])
	n := 32
	var out []byte
	for {
		if n <= 0 {
			pos += 4
			if pos+8 > len(buf) {
				break
			}
			x = binary.BigEndian.Uint64(buf[pos:])
			n += 32
		}
		code := (x >> uint(n)) & 0xFFFFFFFF
		e := h.dict1[code>>24]
		codelen, maxcode := e.codelen, e.maxcode
		if e.term == 0 {
			for codelen < 32 && code < h.mincode[codelen] {
				codelen++
			}
			maxcode = h.maxcode[codelen]
		}
		n -= int(codelen)
		bitsleft -= int(codelen)
		if bitsleft < 0 {
			break
		}
		r := (maxcode - code) >> (32 - codelen)
		if r >= uint64(len(h.dict)) {
			return nil, errors.New("bad HUFF code")
		}
		ent := &h.dict[r]
		if !ent.done {
			if ent.busy {
				return nil, errors.New("recursive HUFF phrase")
			}
			ent.busy = true
			d, err := h.unpack(ent.data, depth+1)
			ent.busy = false
			if err != nil {
				return nil, err
			}
			// A phrase made of phrases made of phrases can grow far beyond
			// the text it is used in.
			if h.size += len(d); h.size > MaxText {
				return nil, errTooLong
			}
			ent.data, ent.done = d, true
		}
		if len(out)+len(ent.data) > MaxText {
			return nil, errTooLong
		}
		out = append(out, ent.data...)
	}
	return out, nil
}

var (
	fileposRE   = regexp.MustCompile(`(?i)filepos\s*=\s*['"]?0*([0-9]+)['"]?`)
	recindexRE  = regexp.MustCompile(`(?i)recindex\s*=\s*['"]?0*([0-9]+)['"]?`)
	pagebreakRE = regexp.MustCompile(`(?i)<mbp:pagebreak\s*/?>`)
	mbpTagRE    = regexp.MustCompile(`(?i)</?mbp:[^>]*>`)
	headRE      = regexp.MustCompile(`(?is)<head\b.*?(?:</head\s*>|<body\b[^>]*>)`)
	pageTagRE   = regexp.MustCompile(`(?i)<\?xml[^>]*>|<!doctype[^>]*>|</?(?:html|body)\b[^>]*>`)
	headingRE   = regexp.MustCompile(`(?is)<h[1-3][^>]*>(.*?)</h[1-3]>`)
	tagRE       = regexp.MustCompile(`<[^>]*>`)
	breakRE     = regexp.MustCompile(`(?i)</?(?:br|p|div|h[1-6]|hr|img|td|li)\b[^>]*>`)
	hrefAnchor  = regexp.MustCompile(`href="#(filepos[0-9]+)"`)
	anchorRE    = regexp.MustCompile(`<a id="(filepos[0-9]+)"></a>`)
)

// anchors marks every place that a link of the book or its list of contents
// points to with <a id="fileposN">. N is a position in the text; one inside a
// tag or inside a letter means where that starts.
func (b *Book) anchors() []byte {
	raw := b.Text
	var places []int
	for _, m := range fileposRE.FindAllSubmatch(raw, -1) {
		if v, err := strconv.Atoi(string(m[1])); err == nil && v <= len(raw) {
			places = append(places, v)
		}
	}
	for _, e := range b.toc {
		if e.place >= 0 && e.place <= len(raw) {
			places = append(places, e.place)
		}
	}
	slices.Sort(places)
	places = slices.Compact(places)
	out := make([]byte, 0, len(raw)+32*len(places))
	at, lt, gt := 0, -1, -1 // how far the text was read, and the last < and > in it
	done := 0               // how far it was copied
	for _, place := range places {
		for ; at < place; at++ {
			switch raw[at] {
			case '<':
				lt = at
			case '>':
				gt = at
			}
		}
		pos := place
		if lt > gt {
			pos = lt
		} else if b.UTF8 {
			for i := 0; i < 3 && pos > done && pos < len(raw) && raw[pos]&0xC0 == 0x80; i++ {
				pos--
			}
		}
		out = append(out, raw[done:pos]...)
		out = fmt.Appendf(out, `<a id="filepos%d"></a>`, place)
		done = pos
	}
	return append(out, raw[done:]...)
}

// noText reports whether a piece of the book shows nothing.
func noText(piece string) bool {
	return strings.TrimSpace(tagRE.ReplaceAllString(piece, "")) == "" && !strings.Contains(strings.ToLower(piece), "<img")
}

// Convert turns a MOBI file into an EPUB archive.
func Convert(data []byte) (*epub.Files, string, []model.Finding, error) {
	p, err := open(data)
	if err != nil {
		return nil, "", nil, err
	}
	b, err := p.header()
	if err != nil {
		return nil, "", nil, err
	}
	var damage []model.Finding
	if b.newer > 0 {
		// The file holds the book twice, for older and newer Kindles. The KF8
		// one looks better. It counts records from its own first one, but its
		// pictures and fonts are those of the other.
		half := &pdb{p.data, p.offsets[b.newer:]}
		if n, err := half.header(); err == nil && n.Variant == VariantKF8 {
			if files, findings, err := half.convert(n, p.resources(b)); err == nil {
				return files, VariantHybrid, findings, nil
			}
		}
		damage = append(damage, model.NewFinding("MOBI-010", model.SevInfo, "", "The newer (KF8) half of this file could not be read; the older (MOBI) half was converted."))
	}
	files, findings, err := p.convert(b, p.resources(b))
	if err != nil {
		return nil, "", nil, err
	}
	return files, b.Variant, append(damage, findings...), nil
}

// convert makes an EPUB archive of one book in the file.
func (p *pdb) convert(b *Book, resources [][]byte) (*epub.Files, []model.Finding, error) {
	if err := p.readText(b); err != nil {
		return nil, nil, err
	}
	names := map[int]string{} // of the pictures, counted from 1 with the fonts
	images := map[string][]byte{}
	for i, r := range resources {
		ext := map[string]string{imaging.JPEG: ".jpg", imaging.PNG: ".png", imaging.GIF: ".gif", imaging.BMP: ".bmp"}[imaging.Sniff(r)]
		if ext == "" {
			continue
		}
		name := fmt.Sprintf("%05d%s", i+1, ext)
		names[i+1] = name
		images[name] = r
	}
	g := epub.GenBook{
		Title: b.Title, Authors: b.Authors, Language: b.Language, Publisher: b.Publisher,
		Date: b.Date, Description: b.Description, Subjects: b.Subjects, Identifiers: map[string]string{},
		Images: images, CoverImage: names[b.CoverIndex],
	}
	if g.Title == "" {
		g.Title = "Untitled"
	}
	if b.ISBN != "" {
		g.Identifiers["ISBN"] = b.ISBN
	}
	if b.ASIN != "" {
		g.Identifiers["MOBI-ASIN"] = b.ASIN
	}
	var findings []model.Finding
	var err error
	if b.kf8 != nil {
		b.kf8.readFonts(resources)
		err = b.addPages(&g, names)
	} else {
		err = b.addChapters(&g, names)
	}
	if err != nil {
		return nil, nil, err
	}
	b.addContents(&g)
	if b.noTOC {
		findings = append(findings, model.NewFinding("MOBI-012", model.SevInfo, "", "The list of contents of this file is damaged; ebook_sync made one from its headings."))
	}
	return epub.Generate(g), findings, nil
}

// addContents gives the book the list of contents that the file has. If that
// leaves out most of the headings, as "Cover, Contents, Start" does, they are
// added to it.
func (b *Book) addContents(g *epub.GenBook) {
	entries, listed := 0, map[string][]epub.TOCEntry{} // listed: those that lead to a page
	for _, e := range b.toc {
		if e.label != "" && e.target != "" {
			page, _, _ := strings.Cut(path.Base(e.target), ".")
			listed[page] = append(listed[page], epub.TOCEntry{Label: e.label, Target: e.target})
			entries++
		}
	}
	headings, names := 0, map[string]bool{} // names: the headings that differ
	left, most := 0, 0                      // headings in a row that no entry leads to, and the most of them
	for i := range g.Chapters {
		c := &g.Chapters[i]
		if c.Page != nil {
			c.Title = heading(string(c.Page))
		}
		if c.Title != "" {
			names[c.Title] = true
			headings++
			left++
		}
		if len(listed[c.ID]) > 0 {
			left = 0
		}
		most = max(most, left)
	}
	complete := 2*headings <= entries || len(names) <= 2*entries && 2*most < headings
	switch {
	case entries > 1 && complete, entries == 1 && len(g.Chapters) == 1:
		g.TOC = nest(b.toc)
	case headings == 0:
		for i := range g.Chapters {
			g.Chapters[i].Title = fmt.Sprintf("Section %d", i+1)
		}
	case entries > 0:
		for _, c := range g.Chapters {
			g.TOC = append(g.TOC, withHeading(c, listed[c.ID])...)
		}
	}
}

// withHeading adds the heading of a page to the entries that lead to the page,
// unless one of them has it. If only one leads to the heading itself, that one
// gets both names.
func withHeading(c epub.GenChapter, entries []epub.TOCEntry) []epub.TOCEntry {
	if c.Title == "" {
		return entries
	}
	page := c.Page
	if page == nil {
		page = []byte(c.Body)
	}
	heading := headingRE.FindIndex(page)
	above := shown(page[:heading[0]]) // where the last thing to see before the heading ends
	id := func(e epub.TOCEntry) string {
		_, id, _ := strings.Cut(e.Target, "#")
		return id
	}
	place := map[string]int{} // where the tags with these IDs end; 0 is the top of the page
	for _, e := range entries {
		if id := id(e); id != "" {
			place[id] = 0
		}
	}
	for m := (&markup{page: page}); len(place) > 0 && m.next(); {
		if m.kind != pieceStart {
			continue
		}
		for a := range attributes(m.piece) {
			if a.name == "id" {
				value := string(m.piece[a.valueStart:a.valueEnd])
				if at, wanted := place[value]; wanted && at == 0 {
					place[value] = m.at
				}
			}
		}
	}
	title := words(c.Title) // once: it can be long, and so can the list
	below := len(entries)   // the first entry that leads further down than the heading
	var same []int          // those that lead to the heading
	for i, e := range entries {
		at, label := place[id(e)], words(e.Label)
		switch {
		case at > heading[1]:
			if label == title {
				return entries
			}
			below = min(below, i)
		case strings.Contains(label, title):
			return entries
		case at == 0 || at > above:
			same = append(same, i)
		}
	}
	if len(same) == 1 {
		e := &entries[same[0]]
		e.Label = bothNames(c.Title, e.Label)
		return entries
	}
	return slices.Insert(entries, below, epub.TOCEntry{Label: c.Title, Target: "OEBPS/text/" + c.ID + ".xhtml"})
}

// words returns the words of a name in small letters, with a space around each.
func words(name string) string {
	list := strings.FieldsFunc(strings.ToLower(name), func(r rune) bool { return !unicode.In(r, unicode.L, unicode.M, unicode.N) })
	if len(list) == 0 {
		return ""
	}
	return " " + strings.Join(list, " ") + " "
}

// bothNames joins the heading of a page and its name in the list of contents. If
// one of them says all that the other does, that one is enough, such as
// "1. The Pier" for "The Pier".
func bothNames(heading, label string) string {
	a, b := words(heading), words(label)
	switch {
	case strings.Contains(b, a):
		return label
	case strings.Contains(a, b):
		return heading
	}
	return heading + " – " + label
}

// addChapters adds the text of a MOBI 6 file to the book.
func (b *Book) addChapters(g *epub.GenBook, names map[int]string) error {
	text := decodeString(b.anchors(), b.UTF8)
	text = fileposRE.ReplaceAllString(text, `href="#filepos$1"`)
	text = recindexRE.ReplaceAllStringFunc(text, func(m string) string {
		sm := recindexRE.FindStringSubmatch(m)
		idx, _ := strconv.Atoi(sm[1])
		if n, ok := names[idx]; ok {
			return `src="../images/` + n + `"`
		}
		return ""
	})
	// Some files hold several pages, each with a head and a body of its own.
	// Nothing in a head shows, but a link can lead there.
	text = headRE.ReplaceAllStringFunc(text, func(head string) string { return strings.Join(anchorRE.FindAllString(head, -1), "") })
	text = pageTagRE.ReplaceAllString(text, "")
	var chapters []epub.GenChapter
	// Pieces that show nothing can hold places that links point to. They go
	// with the next chapter, or with the last one.
	var carry strings.Builder
	for more := true; more; {
		piece, loc := text, pagebreakRE.FindStringIndex(text)
		if more = loc != nil; more {
			piece, text = text[:loc[0]], text[loc[1]:]
		}
		piece = mbpTagRE.ReplaceAllString(piece, "")
		if noText(piece) {
			if len(chapters) > 0 || carry.Len() > 0 || strings.Contains(piece, "filepos") {
				carry.WriteString(piece)
			}
			continue
		}
		if len(chapters)+len(g.Images) >= maxParts {
			return tooMany()
		}
		chapters = append(chapters, epub.GenChapter{Title: heading(piece), Body: carry.String() + piece})
		carry.Reset()
	}
	if len(chapters) == 0 {
		return model.Rejectf("MOBI-007", model.RejectDamaged, "This MOBI book contains no text.")
	}
	chapters[len(chapters)-1].Body += carry.String()
	anchorFile := map[string]string{}
	named := map[int]string{} // the places that the list of contents can name
	for i := range chapters {
		chapters[i].ID = fmt.Sprintf("ch%03d", i+1)
		file := chapters[i].ID + ".xhtml"
		end := math.MaxInt // of what there is to see
		if len(b.toc) > 0 && i+1 < len(chapters) {
			end = shown([]byte(chapters[i].Body))
		}
		for _, m := range anchorRE.FindAllStringSubmatchIndex(chapters[i].Body, -1) {
			id := chapters[i].Body[m[2]:m[3]]
			anchorFile[id] = file
			place, _ := strconv.Atoi(strings.TrimPrefix(id, "filepos"))
			if named[place] = file + "#" + id; m[0] >= end {
				named[place] = fmt.Sprintf("ch%03d.xhtml", i+2)
			}
		}
	}
	for i, e := range b.toc {
		if a := named[e.place]; a != "" {
			b.toc[i].target = "OEBPS/text/" + a
		}
	}
	for i := range chapters {
		self := chapters[i].ID + ".xhtml"
		chapters[i].Body = hrefAnchor.ReplaceAllStringFunc(chapters[i].Body, func(m string) string {
			id := hrefAnchor.FindStringSubmatch(m)[1]
			if f, ok := anchorFile[id]; ok && f != self {
				return `href="` + f + `#` + id + `"`
			}
			return m
		})
	}
	g.Chapters = chapters
	g.CSS = "img { max-width: 100%; }\n"
	return nil
}

// heading returns the first heading in a piece of the book, for the list of
// contents.
func heading(piece string) string {
	m := headingRE.FindStringSubmatch(piece)
	if m == nil {
		return ""
	}
	title := tagRE.ReplaceAllString(breakRE.ReplaceAllString(m[1], " "), "")
	return strings.Join(strings.Fields(html.UnescapeString(title)), " ")
}
