// Package mobi reads MOBI (Mobipocket 6) books natively and converts them to
// EPUB 3. KF8-only files (AZW3) are converted with libmobi's mobitool when it
// is installed.
package mobi

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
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

// MaxText bounds the decompressed text of one book.
const MaxText = 64 << 20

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

func damaged(format string, args ...any) error {
	return model.Rejectf("MOBI-001", model.RejectDamaged, "This MOBI file is damaged: "+format+".", args...)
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
		off := int(be32(data, 78+8*i))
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
	textLen := int(be32(rec0, 4))
	textRecs := be16(rec0, 8)
	if enc := be16(rec0, 12); enc != 0 {
		return nil, model.Rejectf("DRM-010", model.RejectDRM, "This book is DRM-protected (Mobipocket/Kindle). ebook_sync only syncs books you can open freely; remove the protection with software you are entitled to use, or buy a DRM-free copy.")
	}
	if string(rec0[16:min(20, len(rec0))]) != "MOBI" {
		return nil, model.Rejectf("MOBI-004", model.RejectUnsupported, "This is a plain PalmDOC file, which is not supported; convert it to TXT or EPUB.")
	}
	b := &Book{Images: map[int][]byte{}, Variant: VariantMOBI6}
	hlen := int(be32(rec0, 20))
	b.UTF8 = be32(rec0, 28) == 65001
	version := be32(rec0, 36)
	firstImage := int(be32(rec0, 108))
	huffRec, huffCount := int(be32(rec0, 112)), int(be32(rec0, 116))
	exthFlags := be32(rec0, 128)
	extraFlags := 0
	if hlen >= 0xE4 && version >= 5 && version != 0xFFFFFFFF {
		extraFlags = be16(rec0, 242)
	}
	if off, l := int(be32(rec0, 84)), int(be32(rec0, 88)); off > 0 && off+l <= len(rec0) && l < 4096 {
		b.Title = decodeString(rec0[off:off+l], b.UTF8)
	}
	b.Language = localeLanguage(be32(rec0, 92))
	boundary := -1
	if exthFlags&0x40 != 0 && 16+hlen+12 <= len(rec0) && string(rec0[16+hlen:16+hlen+4]) == "EXTH" {
		pos := 16 + hlen + 12
		count := int(be32(rec0, 16+hlen+8))
		for i := 0; i < count && pos+8 <= len(rec0); i++ {
			t := be32(rec0, pos)
			l := int(be32(rec0, pos+4))
			if l < 8 || pos+l > len(rec0) {
				break
			}
			v := rec0[pos+8 : pos+l]
			s := strings.TrimSpace(decodeString(v, b.UTF8))
			switch t {
			case 100:
				if s != "" {
					b.Authors = append(b.Authors, s)
				}
			case 101:
				b.Publisher = s
			case 103:
				b.Description = s
			case 104:
				b.ISBN = s
			case 105:
				if s != "" {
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
					if x := binary.BigEndian.Uint32(v); x != 0xFFFFFFFF {
						boundary = int(x)
					}
				}
			case 201:
				if len(v) >= 4 {
					if x := binary.BigEndian.Uint32(v); x != 0xFFFFFFFF {
						b.CoverIndex = int(x) + 1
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
		return nil, model.Rejectf("MOBI-005", model.RejectTooLarge, "This MOBI book's text is larger than %d MB.", MaxText>>20)
	}
	var huff *huffReader
	if compression == 17480 {
		var recs [][]byte
		for i := 0; i < huffCount; i++ {
			recs = append(recs, p.record(huffRec+i))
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
		if err != nil {
			return nil, damaged("text record %d: %v", i, err)
		}
		text.Write(out)
		if text.Len() > MaxText {
			return nil, model.Rejectf("MOBI-005", model.RejectTooLarge, "This MOBI book's text is larger than %d MB.", MaxText>>20)
		}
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

// palmdoc decompresses PalmDOC LZ77.
func palmdoc(in []byte) ([]byte, error) {
	out := make([]byte, 0, len(in)*2)
	for i := 0; i < len(in); {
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
	dict    []*huffEntry
}

func newHuffReader(recs [][]byte) (*huffReader, error) {
	if len(recs) == 0 || len(recs[0]) < 24 || !bytes.HasPrefix(recs[0], []byte("HUFF\x00\x00\x00\x18")) {
		return nil, errors.New("invalid HUFF record")
	}
	h := &huffReader{}
	huff := recs[0]
	off1, off2 := int(be32(huff, 8)), int(be32(huff, 12))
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
		phrases, bits := int(be32(cdic, 8)), int(be32(cdic, 12))
		if bits > 16 {
			return nil, errors.New("bad CDIC record")
		}
		n := min(1<<bits, phrases-len(h.dict))
		for i := 0; i < n; i++ {
			off := be16(cdic, 16+2*i)
			blen := be16(cdic, 16+off)
			start := 18 + off
			end := start + (blen & 0x7FFF)
			if end > len(cdic) {
				return nil, errors.New("short CDIC phrase")
			}
			h.dict = append(h.dict, &huffEntry{data: cdic[start:end], done: blen&0x8000 != 0})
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
		ent := h.dict[r]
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
			ent.data, ent.done = d, true
		}
		out = append(out, ent.data...)
		if len(out) > MaxText {
			return nil, errors.New("text too large")
		}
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
	hrefAnchor  = regexp.MustCompile(`href="#(filepos[0-9]+)"`)
)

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
	raw := b.Text
	// Anchor every filepos target at its byte offset (outside of tags).
	targets := map[int]bool{}
	for _, m := range fileposRE.FindAllSubmatch(raw, -1) {
		if v, err := strconv.Atoi(string(m[1])); err == nil && v <= len(raw) {
			targets[v] = true
		}
	}
	offs := make([]int, 0, len(targets))
	for o := range targets {
		offs = append(offs, o)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(offs)))
	for _, o := range offs {
		pos := o
		lt := bytes.LastIndexByte(raw[:pos], '<')
		gt := bytes.LastIndexByte(raw[:pos], '>')
		if lt > gt {
			pos = lt
		}
		anchor := []byte(fmt.Sprintf(`<a id="filepos%d"></a>`, o))
		raw = append(raw[:pos], append(anchor, raw[pos:]...)...)
	}
	text := decodeString(raw, b.UTF8)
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
	pieces := pagebreakRE.Split(text, -1)
	var chapters []epub.GenChapter
	anchorFile := map[string]string{}
	for _, piece := range pieces {
		piece = mbpTagRE.ReplaceAllString(piece, "")
		plain := strings.TrimSpace(tagRE.ReplaceAllString(piece, ""))
		if plain == "" && !strings.Contains(strings.ToLower(piece), "<img") {
			// Keep anchors of empty pieces by attaching them to the next chapter.
			if len(chapters) > 0 || strings.Contains(piece, "filepos") {
				chapters = append(chapters, epub.GenChapter{Body: piece})
			}
			continue
		}
		title := ""
		if m := headingRE.FindStringSubmatch(piece); m != nil {
			title = strings.Join(strings.Fields(tagRE.ReplaceAllString(m[1], "")), " ")
		}
		chapters = append(chapters, epub.GenChapter{Title: title, Body: piece})
	}
	// Merge anchor-only pieces into their successor.
	var merged []epub.GenChapter
	carry := ""
	for _, ch := range chapters {
		plain := strings.TrimSpace(tagRE.ReplaceAllString(ch.Body, ""))
		if plain == "" && !strings.Contains(strings.ToLower(ch.Body), "<img") {
			carry += ch.Body
			continue
		}
		ch.Body = carry + ch.Body
		carry = ""
		merged = append(merged, ch)
	}
	if carry != "" && len(merged) > 0 {
		merged[len(merged)-1].Body += carry
	}
	if len(merged) == 0 {
		return nil, "", nil, model.Rejectf("MOBI-007", model.RejectDamaged, "This MOBI book contains no text.")
	}
	titled := 0
	for i := range merged {
		merged[i].ID = fmt.Sprintf("ch%03d", i+1)
		for _, m := range regexp.MustCompile(`id="(filepos[0-9]+)"`).FindAllStringSubmatch(merged[i].Body, -1) {
			anchorFile[m[1]] = merged[i].ID + ".xhtml"
		}
		if merged[i].Title != "" {
			titled++
		}
	}
	if titled == 0 {
		for i := range merged {
			merged[i].Title = fmt.Sprintf("Section %d", i+1)
		}
	}
	for i := range merged {
		self := merged[i].ID + ".xhtml"
		merged[i].Body = hrefAnchor.ReplaceAllStringFunc(merged[i].Body, func(m string) string {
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
		Chapters: merged, Images: images, CoverImage: cover,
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
	files, _, err := epub.ReadZip(out, epub.DefaultLimits)
	return files, err
}
