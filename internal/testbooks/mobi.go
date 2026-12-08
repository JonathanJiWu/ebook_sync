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
	text := []byte(s.HTML)
	var textRecs [][]byte
	for off := 0; off < len(text); off += 4096 {
		end := min(off+4096, len(text))
		textRecs = append(textRecs, PalmDOCCompress(text[off:end]))
	}
	firstImage := 1 + len(textRecs)
	// EXTH.
	var exth bytes.Buffer
	nrec := 0
	addExth := func(t uint32, v []byte) {
		binary.Write(&exth, binary.BigEndian, t)
		binary.Write(&exth, binary.BigEndian, uint32(8+len(v)))
		exth.Write(v)
		nrec++
	}
	if s.Author != "" {
		addExth(100, []byte(s.Author))
	}
	if s.ASIN != "" {
		addExth(113, []byte(s.ASIN))
	}
	if s.CoverIdx > 0 {
		v := make([]byte, 4)
		binary.BigEndian.PutUint32(v, uint32(s.CoverIdx-1))
		addExth(201, v)
	}
	addExth(524, []byte("en"))
	var exthBlock bytes.Buffer
	exthBlock.WriteString("EXTH")
	pad := (4 - exth.Len()%4) % 4
	binary.Write(&exthBlock, binary.BigEndian, uint32(12+exth.Len()+pad))
	binary.Write(&exthBlock, binary.BigEndian, uint32(nrec))
	exthBlock.Write(exth.Bytes())
	exthBlock.Write(make([]byte, pad))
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
	nameOff := len(rec0) + exthBlock.Len()
	binary.BigEndian.PutUint32(rec0[84:], uint32(nameOff))
	binary.BigEndian.PutUint32(rec0[88:], uint32(len(s.Title)))
	binary.BigEndian.PutUint32(rec0[92:], 9)
	binary.BigEndian.PutUint32(rec0[108:], uint32(firstImage))
	binary.BigEndian.PutUint32(rec0[128:], 0x40)
	binary.BigEndian.PutUint16(rec0[242:], 0) // no trailing entries
	rec0 = append(rec0, exthBlock.Bytes()...)
	rec0 = append(rec0, []byte(s.Title)...)
	rec0 = append(rec0, 0, 0)
	records := [][]byte{rec0}
	records = append(records, textRecs...)
	records = append(records, s.Images...)
	records = append(records, []byte("FLIS\x00\x00\x00\x08"), []byte{0xE9, 0x8E, 0x0D, 0x0A})
	var out bytes.Buffer
	hdr := make([]byte, 78)
	copy(hdr, s.Title)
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
