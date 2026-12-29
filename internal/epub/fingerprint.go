package epub

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/JonathanJiWu/ebook_sync/internal/model"
)

// NormalizeText is the ebsync-text-v1 normalization: NFC, invisible
// characters removed, whitespace collapsed.
func NormalizeText(s string) string { return tidyText(s, false) }

// tidyLabel is NormalizeText for the name of a chapter. It keeps the two
// invisible characters that Persian and Hindi words are written with.
func tidyLabel(s string) string { return tidyText(s, true) }

func tidyText(s string, joiners bool) string {
	s = norm.NFC.String(s)
	var b strings.Builder
	b.Grow(len(s))
	space := false
	for _, r := range s {
		switch r {
		case 0x00AD, 0x200B, 0x2060, 0xFEFF, 0xFFFD:
			continue
		case 0x200C, 0x200D:
			if !joiners {
				continue
			}
		}
		if unicode.IsSpace(r) {
			space = true
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteRune(r)
	}
	return b.String()
}

// ParagraphHash is the 64-bit hash of a normalized paragraph.
func ParagraphHash(p string) uint64 {
	s := sha256.Sum256([]byte(p))
	return binary.BigEndian.Uint64(s[:8])
}

// SpineText is the text of one spine item, as input to fingerprinting.
type SpineText struct {
	Href       string // path relative to the OPF, as written in the manifest
	Paragraphs []string
	Markup     []byte // sanitized document bytes
}

// ParagraphBlob is the stored list of paragraph hashes of one spine item.
type ParagraphBlob struct {
	MarkupSHA256 string
	Hashes       []uint64
}

// Encode serializes the blob.
func (p ParagraphBlob) Encode() []byte {
	var b bytes.Buffer
	b.WriteString("ebsync-ph1\nmarkup " + p.MarkupSHA256 + "\n")
	for _, h := range p.Hashes {
		fmt.Fprintf(&b, "%016x\n", h)
	}
	return b.Bytes()
}

// DecodeParagraphBlob parses a blob written by Encode.
func DecodeParagraphBlob(data []byte) (ParagraphBlob, error) {
	var p ParagraphBlob
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 1024), 1<<20)
	line := 0
	for sc.Scan() {
		t := sc.Text()
		line++
		switch {
		case line == 1:
			if t != "ebsync-ph1" {
				return p, fmt.Errorf("not a paragraph hash blob")
			}
		case line == 2:
			p.MarkupSHA256 = strings.TrimPrefix(t, "markup ")
		default:
			var h uint64
			if _, err := fmt.Sscanf(t, "%016x", &h); err != nil {
				return p, err
			}
			p.Hashes = append(p.Hashes, h)
		}
	}
	return p, sc.Err()
}

// TextFingerprint is the full fingerprint of a book's text.
type TextFingerprint struct {
	Fingerprint model.Fingerprint
	Blobs       map[string][]byte // paragraph hash blobs by sha256
	MinHash     []uint64
	Chars       int
}

// MinHashSize is the number of MinHash permutations.
const MinHashSize = 64

// Fingerprint computes the ebsync-text-v1 fingerprint of a spine.
func Fingerprint(spine []SpineText) TextFingerprint {
	fp := TextFingerprint{Blobs: map[string][]byte{}}
	fp.Fingerprint.Algorithm = model.FingerprintAlgorithm
	overall := sha256.New()
	first := true
	mh := newMinHasher()
	for _, st := range spine {
		h := sha256.New()
		pb := ParagraphBlob{}
		ms := sha256.Sum256(st.Markup)
		pb.MarkupSHA256 = hex.EncodeToString(ms[:])
		chars := 0
		for i, p := range st.Paragraphs {
			if i > 0 {
				h.Write([]byte("\n"))
			}
			h.Write([]byte(p))
			if !first {
				overall.Write([]byte("\n"))
			}
			first = false
			overall.Write([]byte(p))
			pb.Hashes = append(pb.Hashes, ParagraphHash(p))
			chars += utf8.RuneCountInString(p)
			mh.add(p)
		}
		blob := pb.Encode()
		bs := sha256.Sum256(blob)
		bsum := hex.EncodeToString(bs[:])
		fp.Blobs[bsum] = blob
		fp.Chars += chars
		fp.Fingerprint.Spine = append(fp.Fingerprint.Spine, model.SpineFingerprint{
			Href:                st.Href,
			TextSHA256:          hex.EncodeToString(h.Sum(nil)),
			Chars:               chars,
			Paragraphs:          len(st.Paragraphs),
			ParagraphHashesBlob: bsum,
		})
	}
	fp.Fingerprint.OverallSHA256 = hex.EncodeToString(overall.Sum(nil))
	fp.MinHash = mh.signature()
	return fp
}

// shingle is how many words in a row MinHash looks at together.
const shingle = 5

// minHasher computes a MinHash signature over every five words in a row. A
// word is made of letters and digits, in lower case; each ideographic, kana,
// hangul or Thai character is a word of its own. It reads the text piece by
// piece: a long book has millions of words.
type minHasher struct {
	sig  [MinHashSize]uint64
	last [shingle][]byte // the latest words, in turn
	n    int             // words so far
	word []byte          // the word being read
}

func newMinHasher() *minHasher {
	m := &minHasher{}
	for i := range m.sig {
		m.sig[i] = ^uint64(0)
	}
	return m
}

// add reads the next piece of text. A word ends where the piece ends.
func (m *minHasher) add(text string) {
	for _, r := range text {
		r = unicode.ToLower(r)
		// Thai, at U+0E01, is the first of the scripts without spaces.
		if r > 0x0E00 && unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul, unicode.Thai) {
			m.endWord()
			m.word = utf8.AppendRune(m.word, r)
			m.endWord()
		} else if unicode.IsLetter(r) || unicode.IsDigit(r) {
			m.word = utf8.AppendRune(m.word, r)
		} else {
			m.endWord()
		}
	}
	m.endWord()
}

func (m *minHasher) endWord() {
	if len(m.word) == 0 {
		return
	}
	m.last[m.n%shingle] = append(m.last[m.n%shingle][:0], m.word...)
	m.word = m.word[:0]
	if m.n++; m.n >= shingle {
		m.hash(shingle)
	}
}

// hash adds the latest n words to the signature.
func (m *minHasher) hash(n int) {
	h := uint64(14695981039346656037) // 64-bit FNV-1a
	for i := m.n - n; i < m.n; i++ {
		for _, c := range m.last[i%shingle] {
			h = (h ^ uint64(c)) * 1099511628211
		}
		h *= 1099511628211 // a zero byte after each word
	}
	for i := range m.sig {
		m.sig[i] = min(m.sig[i], splitmix(h^seeds[i]))
	}
}

// signature returns the result. A text of fewer than five words counts as one
// group.
func (m *minHasher) signature() []uint64 {
	if m.n > 0 && m.n < shingle {
		m.hash(m.n)
	}
	return m.sig[:]
}

var seeds = func() [MinHashSize]uint64 {
	var s [MinHashSize]uint64
	x := uint64(0x9E3779B97F4A7C15)
	for i := range s {
		x = splitmix(x + uint64(i))
		s[i] = x
	}
	return s
}()

func splitmix(x uint64) uint64 {
	x += 0x9E3779B97F4A7C15
	x = (x ^ (x >> 30)) * 0xBF58476D1CE4E5B9
	x = (x ^ (x >> 27)) * 0x94D049BB133111EB
	return x ^ (x >> 31)
}

// Similarity estimates the Jaccard similarity of two MinHash signatures.
func Similarity(a, b []uint64) float64 {
	if len(a) != MinHashSize || len(b) != MinHashSize {
		return 0
	}
	same := 0
	for i := range a {
		if a[i] == b[i] && a[i] != ^uint64(0) {
			same++
		}
	}
	return float64(same) / MinHashSize
}

// EncodeMinHash renders a signature as hex.
func EncodeMinHash(sig []uint64) string {
	b := make([]byte, 8*len(sig))
	for i, v := range sig {
		binary.BigEndian.PutUint64(b[8*i:], v)
	}
	return hex.EncodeToString(b)
}

// DecodeMinHash parses EncodeMinHash output.
func DecodeMinHash(s string) []uint64 {
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 8*MinHashSize {
		return nil
	}
	out := make([]uint64, MinHashSize)
	for i := range out {
		out[i] = binary.BigEndian.Uint64(b[8*i:])
	}
	return out
}

// BlobGetter fetches a stored paragraph blob (nil if unavailable).
type BlobGetter func(sum string) []byte

// Diff compares a new fingerprint with the parent's.
func Diff(parent, cur model.Fingerprint, parentContentRev int, rendererChanged bool, get BlobGetter) *model.Diff {
	d := &model.Diff{ComparedToContentRev: parentContentRev, RendererChanged: rendererChanged, SpineChanges: []model.SpineChange{}}
	old := map[string]model.SpineFingerprint{}
	for _, s := range parent.Spine {
		old[s.Href] = s
	}
	load := func(sum string) *ParagraphBlob {
		if get == nil {
			return nil
		}
		data := get(sum)
		if data == nil {
			return nil
		}
		pb, err := DecodeParagraphBlob(data)
		if err != nil {
			return nil
		}
		return &pb
	}
	oldCount := map[uint64]int{}
	newCount := map[uint64]int{}
	oldTotal, newTotal := 0, 0
	seen := map[string]bool{}
	anyRemoved, anyChanged := false, false
	for _, s := range cur.Spine {
		ch := model.SpineChange{Href: s.Href}
		nb := load(s.ParagraphHashesBlob)
		if nb != nil {
			for _, h := range nb.Hashes {
				newCount[h]++
			}
		}
		newTotal += s.Paragraphs
		o, ok := old[s.Href]
		if !ok {
			ch.Change = model.ChangeAdded
			anyChanged = true
			d.SpineChanges = append(d.SpineChanges, ch)
			continue
		}
		seen[s.Href] = true
		ob := load(o.ParagraphHashesBlob)
		if ob != nil {
			for _, h := range ob.Hashes {
				oldCount[h]++
			}
		}
		oldTotal += o.Paragraphs
		switch {
		case o.TextSHA256 != s.TextSHA256:
			ch.Change = model.ChangeTextChanged
			anyChanged = true
			if ob != nil && nb != nil {
				i := 0
				for i < len(ob.Hashes) && i < len(nb.Hashes) && ob.Hashes[i] == nb.Hashes[i] {
					i++
				}
				ch.FirstChangedParagraph = &i
			}
		case ob != nil && nb != nil && ob.MarkupSHA256 != nb.MarkupSHA256:
			ch.Change = model.ChangeMarkupOnly
			anyChanged = true
		default:
			ch.Change = model.ChangeUnchanged
		}
		d.SpineChanges = append(d.SpineChanges, ch)
	}
	for _, o := range parent.Spine {
		if seen[o.Href] {
			continue
		}
		anyRemoved = true
		oldTotal += o.Paragraphs
		if ob := load(o.ParagraphHashesBlob); ob != nil {
			for _, h := range ob.Hashes {
				oldCount[h]++
			}
		}
		d.SpineChanges = append(d.SpineChanges, model.SpineChange{Href: o.Href, Change: model.ChangeRemoved})
	}
	// Text change ratio: symmetric multiset difference of paragraph hashes.
	if oldTotal+newTotal > 0 && (len(oldCount) > 0 || len(newCount) > 0) {
		diff := 0
		for h, c := range oldCount {
			if nc := newCount[h]; nc < c {
				diff += c - nc
			}
		}
		for h, c := range newCount {
			if oc := oldCount[h]; oc < c {
				diff += c - oc
			}
		}
		d.TextChangeRatio = float64(diff) / float64(oldTotal+newTotal)
	} else if parent.OverallSHA256 != cur.OverallSHA256 {
		d.TextChangeRatio = 1
	}
	if d.TextChangeRatio > 1 {
		d.TextChangeRatio = 1
	}
	d.TextChangeRatio = float64(int(d.TextChangeRatio*10000+0.5)) / 10000
	switch {
	case rendererChanged || anyRemoved || d.TextChangeRatio > 0.25:
		d.AnchorRisk = "high"
	case anyChanged:
		d.AnchorRisk = "low"
	default:
		d.AnchorRisk = "none"
	}
	return d
}

// ChapterChange returns the change kind of the spine item whose href matches a
// Kobo location source (matched as a path suffix), or "" if none matches.
func ChapterChange(d *model.Diff, source string) string {
	if d == nil || source == "" {
		return ""
	}
	if i := strings.LastIndex(source, "!"); i >= 0 {
		source = source[i+1:]
	}
	source = strings.TrimPrefix(source, "/")
	if j := strings.IndexByte(source, '#'); j >= 0 {
		source = source[:j]
	}
	best := ""
	bestLen := -1
	for _, c := range d.SpineChanges {
		h := c.Href
		if source == h || strings.HasSuffix(source, "/"+h) || strings.HasSuffix(h, "/"+source) || strings.HasSuffix(source, h) {
			if len(h) > bestLen {
				best, bestLen = c.Change, len(h)
			}
		}
	}
	return best
}
