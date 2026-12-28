// Package mobi reads MOBI (Mobipocket 6) books natively and converts them to
// EPUB 3. KF8-only files (AZW3) are converted with libmobi's mobitool when it
// is installed.
package mobi

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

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

// Book is a parsed MOBI file.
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
	Images      map[int][]byte // recindex (1-based) -> image bytes
	CoverIndex  int
	Variant     string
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

// Parse reads a MOBI file.
func Parse(data []byte) (*Book, error) {
	if bytes.HasPrefix(data, []byte("TPZ")) {
		return nil, model.Rejectf("MOBI-002", model.RejectUnsupported, "This is a Topaz (.azw1/.tpz) book, which cannot be converted.")
	}
	if len(data) < 78 {
		return nil, damaged("too short")
	}
	typ := string(data[60:68])
	if typ != "BOOKMOBI" {
		return nil, model.Rejectf("MOBI-003", model.RejectUnsupported, "This file is not a MOBI book (type %q).", strings.Trim(typ, "\x00"))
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
	rec0 := p.record(0)
	if len(rec0) < 16 {
		return nil, damaged("missing header")
	}
	compression := be16(rec0, 0)
	textLen := number(rec0, 4)
	textRecs := be16(rec0, 8)
	if enc := be16(rec0, 12); enc != 0 {
		return nil, model.Rejectf("DRM-010", model.RejectDRM, "This book is DRM-protected (Mobipocket/Kindle). ebook_sync only syncs books you can open freely; remove the protection with software you are entitled to use, or buy a DRM-free copy.")
	}
	if string(rec0[16:min(20, len(rec0))]) != "MOBI" {
		return nil, model.Rejectf("MOBI-004", model.RejectUnsupported, "This is a plain PalmDOC file, which is not supported; convert it to TXT or EPUB.")
	}
	b := &Book{Images: map[int][]byte{}, Variant: VariantMOBI6}
	hlen := number(rec0, 20)
	b.UTF8 = be32(rec0, 28) == 65001
	version := be32(rec0, 36)
	firstImage := number(rec0, 108)
	huffRec, huffCount := number(rec0, 112), number(rec0, 116)
	exthFlags := be32(rec0, 128)
	extraFlags := 0
	if hlen >= 0xE4 && version >= 5 && version != 0xFFFFFFFF {
		extraFlags = be16(rec0, 242)
	}
	if off, l := number(rec0, 84), number(rec0, 88); off > 0 && off+l <= len(rec0) && l < 4096 {
		b.Title = html.UnescapeString(decodeString(rec0[off:off+l], b.UTF8))
	}
	b.Language = localeLanguage(be32(rec0, 92))
	boundary := -1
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
				s = html.UnescapeString(s) // many programs write "Tom &amp; Jerry"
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
			case 121:
				if len(v) >= 4 {
					if binary.BigEndian.Uint32(v) != 0xFFFFFFFF {
						boundary = number(v, 0)
					}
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
	if version == 8 && boundary < 0 {
		b.Variant = VariantKF8
		return b, nil
	}
	if boundary > 0 {
		b.Variant = VariantHybrid
	}
	if textLen > MaxText {
		return nil, tooLong()
	}
	var huff *huffReader
	if compression == 17480 {
		if huffRec+huffCount > len(p.offsets) {
			return nil, damaged("its compression tables are missing")
		}
		recs := make([][]byte, huffCount)
		for i := range recs {
			recs[i] = p.record(huffRec + i)
		}
		h, err := newHuffReader(recs)
		if err != nil {
			return nil, damaged("%v", err)
		}
		huff = h
	} else if compression != 1 && compression != 2 {
		return nil, model.Rejectf("MOBI-006", model.RejectUnsupported, "This MOBI book uses an unknown compression (%d).", compression)
	}
	var text bytes.Buffer
	for i := 1; i <= textRecs; i++ {
		r := p.record(i)
		if r == nil {
			return nil, damaged("text record %d is missing", i)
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
			return nil, tooLong()
		}
		if err != nil {
			return nil, damaged("text record %d: %v", i, err)
		}
		text.Write(out)
	}
	b.Text = text.Bytes()
	if textLen > 0 && textLen < len(b.Text) {
		b.Text = b.Text[:textLen]
	}
	if firstImage > 0 && firstImage < len(p.offsets) {
		end := len(p.offsets)
		if boundary > 0 && boundary < end {
			end = boundary
		}
		for r := firstImage; r < end; r++ {
			data := p.record(r)
			if imaging.Sniff(data) != "" && imaging.Sniff(data) != imaging.SVG {
				b.Images[r-firstImage+1] = data
			}
		}
	}
	return b, nil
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
	bodyOpenRE  = regexp.MustCompile(`(?is)^.*?<body[^>]*>`)
	bodyCloseRE = regexp.MustCompile(`(?is)</body>.*$`)
	headingRE   = regexp.MustCompile(`(?is)<h[1-3][^>]*>(.*?)</h[1-3]>`)
	tagRE       = regexp.MustCompile(`<[^>]*>`)
	breakRE     = regexp.MustCompile(`(?i)</?(?:br|p|div|h[1-6]|hr|img|td|li)\b[^>]*>`)
	hrefAnchor  = regexp.MustCompile(`href="#(filepos[0-9]+)"`)
	anchorID    = regexp.MustCompile(`id="(filepos[0-9]+)"`)
)

// anchors marks every place that a link of the book points to with
// <a id="fileposN">. N is a position in the text; one inside a tag or inside
// a letter means where that starts.
func anchors(raw []byte, utf8 bool) []byte {
	var places []int
	for _, m := range fileposRE.FindAllSubmatch(raw, -1) {
		if v, err := strconv.Atoi(string(m[1])); err == nil && v <= len(raw) {
			places = append(places, v)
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
		} else if utf8 {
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
func Convert(data []byte, mobitool string) (*epub.Files, string, []model.Finding, error) {
	b, err := Parse(data)
	if err != nil {
		return nil, "", nil, err
	}
	if b.Variant == VariantKF8 {
		files, err := convertKF8(data, mobitool)
		return files, VariantKF8, nil, err
	}
	var findings []model.Finding
	if b.Variant == VariantHybrid {
		findings = append(findings, model.NewFinding("MOBI-010", model.SevInfo, "", "This file contains both the old MOBI and the newer KF8 formats; the MOBI part was converted."))
	}
	text := decodeString(anchors(b.Text, b.UTF8), b.UTF8)
	text = fileposRE.ReplaceAllString(text, `href="#filepos$1"`)
	names := map[int]string{}
	images := map[string][]byte{}
	for idx, img := range b.Images {
		ext := map[string]string{imaging.JPEG: ".jpg", imaging.PNG: ".png", imaging.GIF: ".gif", imaging.BMP: ".bmp"}[imaging.Sniff(img)]
		if ext == "" {
			continue
		}
		name := fmt.Sprintf("%05d%s", idx, ext)
		names[idx] = name
		images[name] = img
	}
	text = recindexRE.ReplaceAllStringFunc(text, func(m string) string {
		sm := recindexRE.FindStringSubmatch(m)
		idx, _ := strconv.Atoi(sm[1])
		if n, ok := names[idx]; ok {
			return `src="../images/` + n + `"`
		}
		return ""
	})
	if loc := bodyOpenRE.FindStringIndex(text); loc != nil {
		text = text[loc[1]:]
	}
	text = bodyCloseRE.ReplaceAllString(text, "")
	tooMany := model.Rejectf("MOBI-011", model.RejectTooLarge, "This MOBI book has too many chapters and pictures (more than %d).", maxParts)
	var chapters []epub.GenChapter
	anchorFile := map[string]string{}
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
		if len(chapters)+len(images) >= maxParts {
			return nil, "", nil, tooMany
		}
		title := ""
		if m := headingRE.FindStringSubmatch(piece); m != nil {
			title = tagRE.ReplaceAllString(breakRE.ReplaceAllString(m[1], " "), "")
			title = strings.Join(strings.Fields(html.UnescapeString(title)), " ")
		}
		chapters = append(chapters, epub.GenChapter{Title: title, Body: carry.String() + piece})
		carry.Reset()
	}
	if len(chapters) == 0 {
		return nil, "", nil, model.Rejectf("MOBI-007", model.RejectDamaged, "This MOBI book contains no text.")
	}
	chapters[len(chapters)-1].Body += carry.String()
	titled := 0
	for i := range chapters {
		chapters[i].ID = fmt.Sprintf("ch%03d", i+1)
		for _, m := range anchorID.FindAllStringSubmatch(chapters[i].Body, -1) {
			anchorFile[m[1]] = chapters[i].ID + ".xhtml"
		}
		if chapters[i].Title != "" {
			titled++
		}
	}
	if titled == 0 {
		for i := range chapters {
			chapters[i].Title = fmt.Sprintf("Section %d", i+1)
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
	cover := ""
	if b.CoverIndex > 0 {
		cover = names[b.CoverIndex]
	}
	ids := map[string]string{}
	if b.ISBN != "" {
		ids["ISBN"] = b.ISBN
	}
	if b.ASIN != "" {
		ids["MOBI-ASIN"] = b.ASIN
	}
	title := b.Title
	if title == "" {
		title = "Untitled"
	}
	files := epub.Generate(epub.GenBook{
		Title: title, Authors: b.Authors, Language: b.Language, Publisher: b.Publisher,
		Date: b.Date, Description: b.Description, Subjects: b.Subjects, Identifiers: ids,
		Chapters: chapters, Images: images, CoverImage: cover,
		CSS: "img { max-width: 100%; }\n",
	})
	return files, b.Variant, findings, nil
}

// convertKF8 converts a KF8-only book with libmobi's mobitool, if installed.
func convertKF8(data []byte, mobitool string) (*epub.Files, error) {
	if mobitool == "" {
		if p, err := exec.LookPath("mobitool"); err == nil {
			mobitool = p
		}
	}
	if mobitool == "" {
		return nil, model.Rejectf("MOBI-008", model.RejectUnsupported, "This is a KF8 (AZW3) book. Install libmobi's mobitool so ebook_sync can convert it, or convert it to EPUB with Calibre first.")
	}
	dir, err := os.MkdirTemp("", "ebsync-kf8-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	in := filepath.Join(dir, "book.azw3")
	if err := os.WriteFile(in, data, 0o600); err != nil {
		return nil, err
	}
	cmd := exec.Command(mobitool, "-e", "-o", dir, in)
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		return nil, model.Rejectf("MOBI-009", model.RejectUnsupported, "mobitool could not be started (%v).", err)
	}
	go func() { done <- cmd.Wait() }()
	select {
	case err = <-done:
	case <-time.After(2 * time.Minute):
		_ = cmd.Process.Kill()
		err = errors.New("timed out")
	}
	if err != nil {
		return nil, model.Rejectf("MOBI-009", model.RejectUnsupported, "mobitool could not convert this KF8 book (%v).", err)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "*.epub"))
	if len(matches) == 0 {
		return nil, model.Rejectf("MOBI-009", model.RejectUnsupported, "mobitool produced no EPUB for this KF8 book.")
	}
	out, err := os.ReadFile(matches[0])
	if err != nil {
		return nil, err
	}
	return epub.ReadZip(out, epub.DefaultLimits)
}
