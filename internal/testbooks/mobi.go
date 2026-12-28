package testbooks

import (
	"bytes"
	"encoding/binary"
)

// MOBISpec describes a test MOBI 6 file.
type MOBISpec struct {
	Title    string
	Author   string
	HTML     string // book markup (use <mbp:pagebreak/> and filepos/recindex as needed)
	TOC      []KindleEntry
	Images   [][]byte
	CoverIdx int // 1-based image index of the cover, 0 for none
	Encrypt  bool
	ASIN     string
}

// PalmDOCCompress compresses with PalmDOC LZ77 (greedy, test quality).
func PalmDOCCompress(in []byte) []byte {
	var out []byte
	i := 0
	for i < len(in) {
		// Back-reference.
		bestLen, bestDist := 0, 0
		for d := 1; d <= 2047 && d <= i; d++ {
			l := 0
			for l < 10 && i+l < len(in) && in[i+l-d] == in[i+l] {
				l++
			}
			if l > bestLen {
				bestLen, bestDist = l, d
			}
		}
		if bestLen >= 3 {
			pair := 0x8000 | (bestDist << 3) | (bestLen - 3)
			out = append(out, byte(pair>>8), byte(pair))
			i += bestLen
			continue
		}
		c := in[i]
		if c == ' ' && i+1 < len(in) && in[i+1] >= 0x40 && in[i+1] <= 0x7F {
			out = append(out, in[i+1]^0x80)
			i += 2
			continue
		}
		if c == 0 || (c >= 0x09 && c <= 0x7F) {
			out = append(out, c)
			i++
			continue
		}
		n := 1
		for n < 8 && i+n < len(in) && !(in[i+n] == 0 || (in[i+n] >= 0x09 && in[i+n] <= 0x7F)) {
			n++
		}
		out = append(out, byte(n))
		out = append(out, in[i:i+n]...)
		i += n
	}
	return out
}

// MOBI builds a minimal Mobipocket 6 file with PalmDOC compression.
func MOBI(s MOBISpec) []byte {
	return palmDatabase(s.Title, mobiRecords(s, false))
}

// Hybrid builds a file that holds a book twice, in the older format and in
// KF8, as Amazon's and calibre's programs make them for all Kindles. The
// KF8 book comes second, counts records from its own first one, and uses the
// pictures and fonts of the other.
func Hybrid(old MOBISpec, newer KF8Spec) []byte {
	old.Images, newer.Resources = newer.Resources, nil
	records := kf8Records(newer)
	// Its own pictures would be here, but this is another record.
	copy(records[0][108:112], records[0][192:196])
	return palmDatabase(old.Title, append(append(mobiRecords(old, true), []byte("BOUNDARY")), records...))
}

func mobiRecords(s MOBISpec, hybrid bool) [][]byte {
	text := []byte(s.HTML)
	var textRecs [][]byte
	for off := 0; off < len(text); off += 4096 {
		end := min(off+4096, len(text))
		textRecs = append(textRecs, PalmDOCCompress(text[off:end]))
	}
	var contents [][]byte
	contentsAt := uint32(0xFFFFFFFF)
	if len(s.TOC) > 0 {
		contents, contentsAt = contentsIndex(s.TOC, false), uint32(1+len(textRecs))
	}
	firstImage := 1 + len(textRecs) + len(contents)
	details := detailBlock(func(add func(number uint32, value []byte)) {
		if s.Author != "" {
			add(100, []byte(s.Author))
		}
		if s.ASIN != "" {
			add(113, []byte(s.ASIN))
		}
		if hybrid { // the first record of the KF8 book, after FLIS, the last one and BOUNDARY
			add(121, binary.BigEndian.AppendUint32(nil, uint32(firstImage+len(s.Images)+3)))
		}
		if s.CoverIdx > 0 {
			add(201, binary.BigEndian.AppendUint32(nil, uint32(s.CoverIdx-1)))
		}
		add(524, []byte("en"))
	})
	const hlen = 0xE8
	rec0 := make([]byte, 16+hlen)
	binary.BigEndian.PutUint16(rec0[0:], 2) // PalmDOC
	binary.BigEndian.PutUint32(rec0[4:], uint32(len(text)))
	binary.BigEndian.PutUint16(rec0[8:], uint16(len(textRecs)))
	binary.BigEndian.PutUint16(rec0[10:], 4096)
	if s.Encrypt {
		binary.BigEndian.PutUint16(rec0[12:], 2)
	}
	copy(rec0[16:], "MOBI")
	binary.BigEndian.PutUint32(rec0[20:], hlen)
	binary.BigEndian.PutUint32(rec0[24:], 2)     // mobi book
	binary.BigEndian.PutUint32(rec0[28:], 65001) // UTF-8
	binary.BigEndian.PutUint32(rec0[36:], 6)     // file version
	binary.BigEndian.PutUint32(rec0[80:], uint32(firstImage))
	nameOff := len(rec0) + len(details)
	binary.BigEndian.PutUint32(rec0[84:], uint32(nameOff))
	binary.BigEndian.PutUint32(rec0[88:], uint32(len(s.Title)))
	binary.BigEndian.PutUint32(rec0[92:], 9)
	binary.BigEndian.PutUint32(rec0[108:], uint32(firstImage))
	binary.BigEndian.PutUint32(rec0[128:], 0x40)
	binary.BigEndian.PutUint16(rec0[242:], 0) // no trailing entries
	binary.BigEndian.PutUint32(rec0[244:], contentsAt)
	rec0 = append(rec0, details...)
	rec0 = append(rec0, []byte(s.Title)...)
	rec0 = append(rec0, 0, 0)
	records := [][]byte{rec0}
	records = append(records, textRecs...)
	records = append(records, contents...)
	records = append(records, s.Images...)
	return append(records, []byte("FLIS\x00\x00\x00\x08"), []byte{0xE9, 0x8E, 0x0D, 0x0A})
}

// detailBlock builds the block of details (EXTH) that follows the header.
func detailBlock(fill func(add func(number uint32, value []byte))) []byte {
	var list []byte
	n := 0
	fill(func(number uint32, value []byte) {
		list = binary.BigEndian.AppendUint32(list, number)
		list = binary.BigEndian.AppendUint32(list, uint32(8+len(value)))
		list = append(list, value...)
		n++
	})
	list = append(list, make([]byte, (4-len(list)%4)%4)...)
	block := binary.BigEndian.AppendUint32([]byte("EXTH"), uint32(12+len(list)))
	return append(binary.BigEndian.AppendUint32(block, uint32(n)), list...)
}

// palmDatabase puts records into a Palm database, the container of all MOBI
// files.
func palmDatabase(name string, records [][]byte) []byte {
	var out bytes.Buffer
	hdr := make([]byte, 78)
	copy(hdr[:32], name)
	copy(hdr[60:], "BOOKMOBI")
	binary.BigEndian.PutUint16(hdr[76:], uint16(len(records)))
	out.Write(hdr)
	off := 78 + 8*len(records) + 2
	for i, r := range records {
		e := make([]byte, 8)
		binary.BigEndian.PutUint32(e, uint32(off))
		binary.BigEndian.PutUint32(e[4:], uint32(i*2))
		out.Write(e)
		off += len(r)
	}
	out.Write([]byte{0, 0})
	for _, r := range records {
		out.Write(r)
	}
	return out.Bytes()
}
