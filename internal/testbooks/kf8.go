package testbooks

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"
)

// KF8Spec describes a test KF8 file: the format of today's Kindle files
// (AZW3, and MOBI files that hold nothing else).
type KF8Spec struct {
	Title       string
	Author      string
	Pages       []KF8Page
	Flows       []string // stylesheets and drawings; kindle:flow:0001 is the first
	Resources   [][]byte // pictures and fonts; kindle:embed:0001 is the first
	CoverIdx    int      // 1-based number of the cover in Resources, 0 for none
	TOC         []KindleEntry
	ASIN        string
	RightToLeft bool
	FixedLayout bool
	Encrypt     bool
	Change      func(records [][]byte) [][]byte // damages the file
}

// KF8Page is a page of the book. The file keeps its frame apart from what is
// in it, which is cut into fragments of a few thousand bytes.
type KF8Page struct {
	Frame     string // with a "|" where the fragments belong
	Fragments []string
}

// KindleEntry is an entry of the list of contents. It points to a place in one
// of the fragments, which are counted through the whole book. A MOBI 6 file has
// no fragments: there it points to a place in the markup.
type KindleEntry struct {
	Label            string
	Fragment, Offset int
	Parent           int // 1-based number of the entry it belongs to, 0 for none
}

// KF8Frame is the frame of an ordinary page. head goes into its <head>.
func KF8Frame(title, head string) string {
	return `<?xml version="1.0" encoding="UTF-8"?><!DOCTYPE html><html xmlns="http://www.w3.org/1999/xhtml"><head><title>` + title + `</title>` + head +
		`</head><body aid="0">|</body></html>`
}

// base32 writes a number the way links in a KF8 file have it.
func base32(n, digits int) string {
	s := strings.ToUpper(strconv.FormatInt(int64(n), 32))
	return strings.Repeat("0", max(0, digits-len(s))) + s
}

// KindlePos is a link to a place in a fragment. Fragments count from 0.
func KindlePos(fragment, offset int) string {
	return "kindle:pos:fid:" + base32(fragment, 4) + ":off:" + base32(offset, 10)
}

// KindleFlow is a link to a stylesheet or drawing, counted from 1.
func KindleFlow(n int, mime string) string { return "kindle:flow:" + base32(n, 4) + "?mime=" + mime }

// KindleEmbed is a link to a picture or font, counted from 1.
func KindleEmbed(n int) string { return "kindle:embed:" + base32(n, 4) }

// KindleFont packs a font the way a KF8 file does: compressed, and with its
// start disguised.
func KindleFont(font []byte) []byte {
	var z bytes.Buffer
	w := zlib.NewWriter(&z)
	w.Write(font)
	w.Close()
	key := []byte("sixteen byte key")
	data := z.Bytes()
	for i := range min(len(data), 1040) {
		data[i] ^= key[i%len(key)]
	}
	h := []byte("FONT")
	for _, v := range []int{len(font), 3, 24 + len(key), len(key), 24} { // size, compressed and disguised, start of the data, key
		h = binary.BigEndian.AppendUint32(h, uint32(v))
	}
	return append(append(h, key...), data...)
}

// indexTag is a kind of value in an index: how many numbers it has, and the
// bits that tell how often it is there.
type indexTag struct{ number, values, mask int }

// indexEntry is an entry of an index: its name, its bits, and its numbers in
// the order of the tags.
type indexEntry struct {
	name    string
	control byte
	numbers []int
}

// varint appends a number in groups of seven bits, the last one marked.
func varint(b []byte, n int) []byte {
	var groups []byte
	for {
		groups = append([]byte{byte(n & 0x7F)}, groups...)
		if n >>= 7; n == 0 {
			break
		}
	}
	groups[len(groups)-1] |= 0x80
	return append(b, groups...)
}

// index builds the records of an index: one about it, those with its entries,
// and one with its texts, if any.
func index(tags []indexTag, entries []indexEntry, texts []byte) [][]byte {
	const headerLen = 192
	header := func(entries, texts int) []byte {
		h := make([]byte, headerLen)
		copy(h, "INDX")
		binary.BigEndian.PutUint32(h[4:], headerLen)
		binary.BigEndian.PutUint32(h[24:], uint32(entries))
		binary.BigEndian.PutUint32(h[28:], 65001)
		binary.BigEndian.PutUint32(h[52:], uint32(texts))
		return h
	}
	var parts [][]byte
	const perRecord = 100 // so that tests have more than one
	for len(parts) == 0 || len(entries) > 0 {
		n := min(perRecord, len(entries))
		r := header(n, 0)
		table := []byte("IDXT")
		for _, e := range entries[:n] {
			table = binary.BigEndian.AppendUint16(table, uint16(len(r)))
			r = append(append(append(r, byte(len(e.name))), e.name...), e.control)
			for _, v := range e.numbers {
				r = varint(r, v)
			}
		}
		binary.BigEndian.PutUint32(r[20:], uint32(len(r)))
		parts = append(parts, append(r, table...))
		entries = entries[n:]
	}
	about := header(len(parts), min(1, len(texts)))
	about = append(about, "TAGX"...)
	about = binary.BigEndian.AppendUint32(about, uint32(12+4*(len(tags)+1)))
	about = binary.BigEndian.AppendUint32(about, 1)
	for _, t := range tags {
		about = append(about, byte(t.number), byte(t.values), byte(t.mask), 0)
	}
	about = append(about, 0, 0, 0, 1)
	out := append([][]byte{about}, parts...)
	if len(texts) > 0 {
		out = append(out, append(texts, 0))
	}
	return out
}

// contentsIndex builds the index that is the list of contents.
func contentsIndex(list []KindleEntry, fragments bool) [][]byte {
	tags := []indexTag{{1, 1, 1}, {2, 1, 2}, {3, 1, 4}, {4, 1, 8}, {21, 1, 16}, {22, 1, 32}, {23, 1, 64}}
	if fragments {
		tags = append(tags, indexTag{6, 2, 128})
	}
	var entries []indexEntry
	var labels []byte
	for i, e := range list {
		control, depth := byte(1|2|4|8), 0
		for p := e.Parent; p > 0; p = list[p-1].Parent {
			depth++
		}
		numbers := []int{e.Offset, 0, len(labels), depth}
		if e.Parent > 0 {
			control |= 16
			numbers = append(numbers, e.Parent-1)
		}
		if fragments {
			control |= 128
			numbers[0] = 0
			numbers = append(numbers, e.Fragment, e.Offset)
		}
		labels = append(varint(labels, len(e.Label)), e.Label...)
		entries = append(entries, indexEntry{fmt.Sprintf("%03X", i), control, numbers})
	}
	return index(tags, entries, labels)
}

// KF8 builds a KF8 file with PalmDOC compression.
func KF8(s KF8Spec) []byte { return palmDatabase(s.Title, kf8Records(s)) }

func kf8Records(s KF8Spec) [][]byte {
	var text []byte
	var frames, fragments []indexEntry
	var places []byte
	for i, p := range s.Pages {
		frame := strings.Replace(p.Frame, "|", "", 1)
		start := len(text)
		at := start + max(0, strings.Index(p.Frame, "|"))
		frames = append(frames, indexEntry{fmt.Sprintf("SKEL%010d", i), 2 | 2<<2, []int{len(p.Fragments), len(p.Fragments), start, len(frame), start, len(frame)}})
		text = append(text, frame...)
		inPage := 0
		for _, f := range p.Fragments {
			place := len(places)
			places = append(varint(places, 15), "P-//*[@aid='0']"...)
			fragments = append(fragments, indexEntry{fmt.Sprintf("%010d", at), 15, []int{place, i, len(fragments), inPage, len(f)}})
			text = append(text, f...)
			at, inPage = at+len(f), inPage+len(f)
		}
	}
	flows := [][2]int{{0, len(text)}}
	for _, f := range s.Flows {
		flows = append(flows, [2]int{len(text), len(text) + len(f)})
		text = append(text, f...)
	}

	records := [][]byte{nil} // the header comes last
	for off := 0; off < len(text); off += 4096 {
		records = append(records, PalmDOCCompress(text[off:min(off+4096, len(text))]))
	}
	textRecs := len(records) - 1
	none := uint32(0xFFFFFFFF)
	add := func(recs ...[]byte) uint32 {
		n := len(records)
		records = append(records, recs...)
		return uint32(n)
	}
	fragIndex := add(index([]indexTag{{2, 1, 1}, {3, 1, 2}, {4, 1, 4}, {6, 2, 8}}, fragments, places)...)
	frameIndex := add(index([]indexTag{{1, 1, 3}, {6, 2, 12}}, frames, nil)...)
	tocIndex := none
	if len(s.TOC) > 0 {
		tocIndex = add(contentsIndex(s.TOC, true)...)
	}
	firstResource := none
	if len(s.Resources) > 0 {
		firstResource = add(s.Resources...)
	}
	fdst := []byte("FDST")
	fdst = binary.BigEndian.AppendUint32(fdst, 12)
	fdst = binary.BigEndian.AppendUint32(fdst, uint32(len(flows)))
	for _, f := range flows {
		fdst = binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(fdst, uint32(f[0])), uint32(f[1]))
	}
	flowTable := add(fdst)
	add([]byte("FLIS\x00\x00\x00\x08"), []byte{0xE9, 0x8E, 0x0D, 0x0A})

	details := detailBlock(func(add func(number uint32, value []byte)) {
		if s.Author != "" {
			add(100, []byte(s.Author))
		}
		if s.ASIN != "" {
			add(113, []byte(s.ASIN))
		}
		if s.FixedLayout {
			add(122, []byte("true"))
		}
		if s.CoverIdx > 0 {
			add(201, binary.BigEndian.AppendUint32(nil, uint32(s.CoverIdx-1)))
		}
		if s.Title != "" {
			add(503, []byte(s.Title))
		}
		add(524, []byte("en"))
		if s.RightToLeft {
			add(527, []byte("rtl"))
		}
	})
	const headerLen = 264
	h := make([]byte, 16+headerLen)
	put := func(off int, v uint32) { binary.BigEndian.PutUint32(h[off:], v) }
	binary.BigEndian.PutUint16(h[0:], 2) // PalmDOC
	put(4, uint32(len(text)))
	binary.BigEndian.PutUint16(h[8:], uint16(textRecs))
	binary.BigEndian.PutUint16(h[10:], 4096)
	if s.Encrypt {
		binary.BigEndian.PutUint16(h[12:], 2)
	}
	copy(h[16:], "MOBI")
	put(20, headerLen)
	put(24, 2)     // a book
	put(28, 65001) // UTF-8
	put(36, 8)     // KF8
	put(80, uint32(textRecs+1))
	put(84, uint32(len(h)+len(details)))
	put(88, uint32(len(s.Title)))
	put(92, 9)
	put(108, firstResource)
	put(128, 0x50)
	put(192, flowTable)
	put(196, uint32(len(flows)))
	put(244, tocIndex)
	put(248, fragIndex)
	put(252, frameIndex)
	put(256, none)
	put(260, none)
	h = append(append(h, details...), s.Title...)
	records[0] = append(h, 0, 0)
	if s.Change != nil {
		records = s.Change(records)
	}
	return records
}
