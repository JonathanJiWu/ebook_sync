package mobi

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"html"
	"io"
	"math/bits"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/JonathanJiWu/ebook_sync/internal/epub"
	"github.com/JonathanJiWu/ebook_sync/internal/model"
)

// KF8 is the format of today's Kindle files. Its pages are XHTML like those
// of an EPUB, but packed in a way of its own:
//
//   - The text of all pages comes first, then each stylesheet and drawing. A
//     record (FDST) tells where each of them begins.
//   - A page is a frame, <html>…</html> with nothing in its body, followed by
//     the pieces that belong into it. One table lists the frames, another the
//     pieces and where they go.
//   - A link names a piece and a place in it: kindle:pos:fid:000A:off:…
//     Pictures and fonts are kindle:embed:0001, stylesheets and drawings
//     kindle:flow:0001. The numbers have the digits 0-9 and A-V.
//   - A third table is the list of contents.

// Limits of the tables.
const (
	maxEntries  = 1 << 18   // of one table
	maxTags     = 128       // kinds of values in one table
	maxLevels   = 10        // of the list of contents
	maxContents = 4 << 20   // the list of contents, in bytes
	maxFonts    = 64 << 20  // all fonts, in bytes
	maxShifted  = 256 << 20 // see page
)

const none = 0xFFFFFFFF

// kf8Book is what the tables of a KF8 file say.
type kf8Book struct {
	pages  []kf8Page
	pieces []int          // where each piece begins, in the text of all pages
	files  map[int][]byte // stylesheets and drawings
	fonts  map[int][]byte // numbered like the pictures
	toc    []kf8Entry
	noTOC  bool           // the file has a list of contents that cannot be read
	paths  map[int]string // of pictures and fonts, from a page
	drawn  map[int][]byte // drawings that are ready for a page
	size   int            // of the finished pages
}

// kf8Page is a page of the book.
type kf8Page struct {
	start, end int // in the text of all pages
	text       []byte
	places     []int    // from its start, that something links to
	names      []string // of these places
	shown      int      // where the last thing to see on it ends, if something links to it
}

// kf8Entry is an entry of the list of contents.
type kf8Entry struct {
	label  string
	place  int // in the text of all pages, or -1
	target string
	parent int // the number of the entry that it belongs to, or -1
}

// kf8 reads the tables of a KF8 file and puts its pages together.
func (p *pdb) kf8(rec0, text []byte) (*kf8Book, error) {
	k := &kf8Book{files: map[int][]byte{}, fonts: map[int][]byte{}, paths: map[int]string{}, drawn: map[int][]byte{}}
	text, err := k.split(text, p.record(number(rec0, 192)))
	if err != nil {
		return nil, err
	}
	if err := k.readPages(p, text, rec0); err != nil {
		return nil, err
	}
	if be32(rec0, 244) != none {
		k.toc, err = p.contents(number(rec0, 244), k.pieces)
		k.noTOC = err != nil
	}
	return k, nil
}

// readFonts unpacks the fonts among the resources of a file.
func (k *kf8Book) readFonts(resources [][]byte) {
	tries, size := 0, 0
	for i, r := range resources {
		if !bytes.HasPrefix(r, []byte("FONT")) || tries == epub.MaxFonts || size >= maxFonts {
			continue
		}
		tries++
		if f := font(r); f != nil {
			k.fonts[i+1] = f
			size += len(f)
		}
	}
}

// split takes the text apart: the pages come first, then the stylesheets and
// drawings.
func (k *kf8Book) split(text, table []byte) ([]byte, error) {
	if !bytes.HasPrefix(table, []byte("FDST")) {
		return text, nil // there are only pages
	}
	pages, end := text, 0
	for i := range number(table, 8) {
		from, to := number(table, 12+8*i), number(table, 16+8*i)
		if from < end || to < from || to > len(text) {
			return nil, damaged("part %d is out of place", i)
		}
		if i == 0 {
			pages = text[from:to]
		} else {
			k.files[i] = text[from:to]
		}
		end = to
	}
	return pages, nil
}

// kf8Piece is a piece of a page, as the table has it.
type kf8Piece struct{ at, length int }

// readPages reads the tables of the frames and the pieces.
func (k *kf8Book) readPages(p *pdb, text, rec0 []byte) error {
	if be32(rec0, 252) == none {
		k.pages = []kf8Page{{end: len(text), text: text}}
		return nil
	}
	var pieces []kf8Piece
	if be32(rec0, 248) != none {
		t, err := p.table(number(rec0, 248))
		if err != nil {
			return err
		}
		err = t.each(func(name []byte, v map[int][]int) error {
			at, err := strconv.Atoi(string(name))
			if err != nil || len(v[6]) < 2 {
				return damaged("piece %d cannot be read", len(pieces))
			}
			pieces = append(pieces, kf8Piece{at, v[6][1]})
			return nil
		})
		if err != nil {
			return err
		}
	}
	t, err := p.table(number(rec0, 252))
	if err != nil {
		return err
	}
	end, budget := 0, maxShifted
	return t.each(func(_ []byte, v map[int][]int) error {
		if len(v[1]) < 1 || len(v[6]) < 2 {
			return damaged("page %d cannot be read", len(k.pages)+1)
		}
		n, start, length := v[1][0], v[6][0], v[6][1]
		if start < end || length > len(text)-start || n > len(pieces) {
			return damaged("page %d is out of place", len(k.pages)+1)
		}
		page, err := k.page(text[start:], start, length, pieces[:n], &budget)
		if err != nil {
			return err
		}
		pieces = pieces[n:]
		end = start + len(page)
		k.pages = append(k.pages, kf8Page{start: start, end: end, text: page})
		return nil
	})
}

// page puts a page together from its frame and its pieces, which follow the
// frame in the text. A piece goes to its place in the page as it is by then:
// after the piece before it, nearly always. Pieces that go elsewhere make
// room by shifting the rest, which budget limits.
func (k *kf8Book) page(text []byte, start, frame int, pieces []kf8Piece, budget *int) ([]byte, error) {
	var out []byte
	rest, next := text[:frame], text[frame:]
	for i, f := range pieces {
		at := f.at - start
		if at < 0 || f.length > len(next) {
			return nil, damaged("a piece of page %d is out of place", len(k.pages)+1)
		}
		piece := next[:f.length]
		next = next[f.length:]
		if at < len(out) {
			if *budget -= len(out); *budget < 0 {
				return nil, damaged("the pieces of page %d are mixed up", len(k.pages)+1)
			}
			if i := bytes.LastIndexAny(out[:at], "<>"); i >= 0 && out[i] == '<' {
				at += bytes.IndexByte(out[at:], '>') + 1
			}
			k.pieces = append(k.pieces, start+at)
			out = slices.Insert(out, at, piece...)
			continue
		}
		if n := min(at-len(out), len(rest)); n > 0 || i == 0 {
			// Never inside a tag.
			if i := bytes.LastIndexAny(rest[:n], "<>"); i >= 0 && rest[i] == '<' {
				n += bytes.IndexByte(rest[n:], '>') + 1
			}
			out = append(out, rest[:n]...)
			rest = rest[n:]
		}
		k.pieces = append(k.pieces, start+len(out))
		out = append(out, piece...)
	}
	return append(out, rest...), nil
}

// contents reads the list of contents.
func (p *pdb) contents(rec int, pieces []int) ([]kf8Entry, error) {
	t, err := p.table(rec)
	if err != nil {
		return nil, err
	}
	var list []kf8Entry
	size := 0
	err = t.each(func(_ []byte, v map[int][]int) error {
		e := kf8Entry{place: -1, parent: -1}
		if l := v[3]; len(l) > 0 {
			text := t.text(l[0])
			text = text[:min(len(text), 2000)] // no list shows a longer one
			e.label = strings.Join(strings.Fields(html.UnescapeString(decodeString(text, true))), " ")
		}
		if l := v[6]; len(l) > 1 {
			if l[0] < len(pieces) {
				e.place = pieces[l[0]] + l[1]
			}
		} else if l := v[1]; len(l) > 0 {
			e.place = l[0]
		}
		if l := v[21]; len(l) > 0 {
			e.parent = l[0]
		}
		if size += len(e.label) + 200; size > maxContents {
			return nil // the deepest levels come last
		}
		list = append(list, e)
		return nil
	})
	return list, err
}

// nest puts the entries of the list of contents into each other. An entry
// comes after the one that it belongs to. Those of an entry that has nothing
// to show go where it would have gone.
func nest(list []kf8Entry) []epub.TOCEntry {
	// Entry i has the number i+1 here; number 0 is the whole list.
	inside := make([][]int, len(list)+1)
	owner := make([]int, len(list)+1) // the entry that it is shown in
	shown := make([]int, len(list)+1) // itself, or the one that is shown in its place
	level := make([]int, len(list)+1)
	for i, e := range list {
		n, in := i+1, 0
		if e.parent >= 0 && e.parent < i {
			in = shown[e.parent+1]
		}
		if level[in] == maxLevels {
			in = owner[in]
		}
		if e.label == "" || e.target == "" {
			shown[n] = in
			continue
		}
		owner[n], shown[n], level[n] = in, n, level[in]+1
		inside[in] = append(inside[in], n)
	}
	var build func(n int) []epub.TOCEntry
	build = func(n int) []epub.TOCEntry {
		var out []epub.TOCEntry
		for _, c := range inside[n] {
			out = append(out, epub.TOCEntry{Label: list[c-1].label, Target: list[c-1].target, Children: build(c)})
		}
		return out
	}
	return build(0)
}

// ---- tables ----

// table is a table of a KF8 file. Each entry has a name, and lists of
// numbers.
type table struct {
	tags    []tableTag
	set     int      // bytes in an entry that tell which lists it has
	entries [][]byte // the records with the entries
	texts   [][]byte // the records with texts, which entries point to
}

// tableTag is a kind of list. Its bits (mask) in an entry tell how long the
// list is.
type tableTag struct {
	number, values int
	mask           byte
	last           bool // the next kind has its bits in the next byte
}

func (p *pdb) table(rec int) (*table, error) {
	about := p.record(rec)
	head := number(about, 4)
	if !bytes.HasPrefix(about, []byte("INDX")) || head+12 > len(about) || string(about[head:head+4]) != "TAGX" {
		return nil, damaged("table %d cannot be read", rec)
	}
	end, entries, texts := head+number(about, head+4), number(about, 24), number(about, 52)
	if end > len(about) || end-head > 12+4*maxTags || rec+entries+texts >= len(p.offsets) {
		return nil, damaged("table %d is out of place", rec)
	}
	t := &table{set: number(about, head+8)}
	for at := head + 12; at+4 <= end; at += 4 {
		t.tags = append(t.tags, tableTag{int(about[at]), int(about[at+1]), about[at+2], about[at+3] == 1})
	}
	for i := range entries {
		t.entries = append(t.entries, p.record(rec+1+i))
	}
	for i := range texts {
		t.texts = append(t.texts, p.record(rec+1+entries+i))
	}
	return t, nil
}

// each calls f for every entry, with its lists of numbers.
func (t *table) each(f func(name []byte, numbers map[int][]int) error) error {
	total := 0
	for _, r := range t.entries {
		at, n := number(r, 20), number(r, 24)
		if at+4 > len(r) || string(r[at:at+4]) != "IDXT" {
			return damaged("a table cannot be read")
		}
		if total += n; total > maxEntries {
			return damaged("a table is too long")
		}
		for i := range n {
			from, to := be16(r, at+4+2*i), at
			if i+1 < n {
				to = be16(r, at+6+2*i)
			}
			if from >= to || to > at {
				return damaged("an entry of a table is out of place")
			}
			name, numbers, ok := t.entry(r[from:to])
			if !ok {
				return damaged("an entry of a table cannot be read")
			}
			if err := f(name, numbers); err != nil {
				return err
			}
		}
	}
	return nil
}

func (t *table) entry(e []byte) (name []byte, numbers map[int][]int, ok bool) {
	n := 1 + int(e[0])
	if n+t.set > len(e) {
		return nil, nil, false
	}
	name, set, rest := e[1:n], e[n:n+t.set], e[n+t.set:]
	// First how long each list is, as a number of values or of bytes.
	type list struct{ tag, values, bytes int }
	var lists []list
	for _, tag := range t.tags {
		if len(set) == 0 {
			return nil, nil, tag.last
		}
		if tag.last {
			set = set[1:]
			continue
		}
		v := set[0] & tag.mask
		if v != 0 && v == tag.mask && bits.OnesCount8(tag.mask) > 1 {
			if n, rest, ok = varint(rest); !ok || n > len(rest) {
				return nil, nil, false
			}
			lists = append(lists, list{tag.number, 0, n})
		} else if v != 0 {
			lists = append(lists, list{tag.number, tag.values * int(v>>bits.TrailingZeros8(tag.mask)), 0})
		}
	}
	numbers = map[int][]int{}
	for _, l := range lists {
		for end := len(rest) - l.bytes; l.values > 0 || l.bytes > 0 && len(rest) > end; l.values-- {
			if n, rest, ok = varint(rest); !ok {
				return nil, nil, false
			}
			numbers[l.tag] = append(numbers[l.tag], n)
		}
	}
	return name, numbers, true
}

// varint reads a number that is written in groups of seven bits. The last
// one is marked. Like number, it returns half a billion for all that is
// larger.
func varint(b []byte) (int, []byte, bool) {
	n := int64(0)
	for i, c := range b[:min(len(b), 8)] {
		n = min(n<<7|int64(c&0x7F), 1<<29)
		if c&0x80 != 0 {
			return int(n), b[i+1:], true
		}
	}
	return 0, nil, false
}

// text returns the text that an entry points to.
func (t *table) text(at int) []byte {
	if at>>16 >= len(t.texts) {
		return nil
	}
	r := t.texts[at>>16]
	n, rest, _ := varint(r[min(len(r), at&0xFFFF):])
	return rest[:min(n, len(rest))]
}

// ---- links ----

var (
	kindleRE = regexp.MustCompile(`kindle:(embed|flow|pos:fid):([0-9A-Va-v]+)(?::off:([0-9A-Va-v]+))?(?:\?mime=[^\s"'()<>;,&]*)?`)
	svgRE    = regexp.MustCompile(`(?i)<svg[\s>]`)
)

// base32 reads a number of a link. Like number, it returns half a billion
// for all that is larger.
func base32(digits string) int {
	n := int64(0)
	for _, c := range strings.ToLower(digits) {
		d := int64(c - '0')
		if c >= 'a' {
			d = int64(c-'a') + 10
		}
		n = min(n*32+d, 1<<29)
	}
	return int(n)
}

// linked returns the place that a link leads to, or -1.
func (k *kf8Book) linked(piece, offset string) int {
	n := base32(piece)
	if n >= len(k.pieces) || offset == "" {
		return -1
	}
	return k.pieces[n] + base32(offset)
}

// find returns the page that a place is in, or nil.
func (k *kf8Book) find(place int) (*kf8Page, int) {
	i := sort.Search(len(k.pages), func(i int) bool { return k.pages[i].start > place }) - 1
	if i < 0 || place >= k.pages[i].end {
		return nil, 0
	}
	return &k.pages[i], i
}

// markPlaces names every place that a link or the list of contents leads to.
func (k *kf8Book) markPlaces() {
	add := func(place int) {
		if p, _ := k.find(place); p != nil {
			p.places = append(p.places, place-p.start)
		}
	}
	for _, p := range k.pages {
		for text := p.text; ; {
			m := kindleRE.FindSubmatchIndex(text)
			if m == nil {
				break
			}
			if m[6] >= 0 {
				add(k.linked(string(text[m[4]:m[5]]), string(text[m[6]:m[7]])))
			}
			text = text[m[1]:]
		}
	}
	for _, e := range k.toc {
		add(e.place)
	}
	for i := range k.pages {
		p := &k.pages[i]
		slices.Sort(p.places)
		p.places = slices.Compact(p.places)
		if len(p.places) > 0 && i+1 < len(k.pages) {
			// What comes after a place with nothing more to see is the next page.
			// Files have such places when a new page was begun at a heading, and
			// the anchor before the heading was left behind.
			if p.shown = shown(p.text); p.shown > 0 {
				n, _ := slices.BinarySearch(p.places, p.shown)
				p.places = p.places[:n]
			}
		}
		p.text, p.names = mark(p.text, p.places)
	}
}

// link returns the address of a place, from another page, or "".
func (k *kf8Book) link(place int) string {
	p, i := k.find(place)
	if p == nil {
		return ""
	}
	if p.shown > 0 && place-p.start >= p.shown {
		return pageID(i+1) + ".xhtml"
	}
	if n, ok := slices.BinarySearch(p.places, place-p.start); ok && p.names[n] != "" {
		return pageID(i) + ".xhtml#" + p.names[n]
	}
	return pageID(i) + ".xhtml"
}

func pageID(i int) string    { return fmt.Sprintf("part%04d", i+1) }
func styleName(n int) string { return fmt.Sprintf("flow%04d.css", n) }
func isDrawing(file []byte) bool {
	m := svgRE.FindIndex(file)
	return m != nil && !bytes.Contains(file[:m[0]], []byte("{")) // or it is a picture in a stylesheet
}

// address returns what an EPUB has in place of a link of a Kindle, or "" if
// it leads nowhere.
func (k *kf8Book) address(link []byte) string {
	m := kindleRE.FindSubmatch(link)
	n := base32(string(m[2]))
	switch string(m[1]) {
	case "embed":
		return k.paths[n]
	case "flow":
		if f := k.files[n]; f != nil && !isDrawing(f) {
			return "../styles/" + styleName(n)
		}
		return ""
	}
	return k.link(k.linked(string(m[2]), string(m[3])))
}

// css replaces the links in a stylesheet.
func (k *kf8Book) css(text []byte) []byte {
	return kindleRE.ReplaceAllFunc(text, func(link []byte) []byte {
		if a := k.address(link); a != "" {
			return []byte(a)
		}
		return []byte("../images/missing")
	})
}

// finish replaces the links in a page, puts drawings where they belong, and
// leaves out the marks that only a Kindle understands.
func (k *kf8Book) finish(text []byte, drawing bool) ([]byte, error) {
	out := make([]byte, 0, len(text))
	m := &markup{page: text}
	for m.next() {
		kindle := bytes.Contains(m.piece, []byte("kindle:"))
		var d []byte
		if kindle && !drawing && m.kind == pieceStart && (m.name == "img" || m.name == "image") {
			d = k.shows(m.piece)
		}
		switch {
		case m.kind == pieceInside && kindle:
			out = append(out, k.css(m.piece)...)
		case d != nil:
			if k.size+len(out)+len(d) > MaxText {
				return nil, tooLong()
			}
			out = append(out, d...)
		case m.kind == pieceStart && (kindle || bytes.Contains(m.piece, []byte("aid"))):
			out = k.tag(out, m.piece)
		default:
			out = append(out, m.piece...)
		}
	}
	return out, nil
}

// shows returns the drawing that a tag shows, or nil.
func (k *kf8Book) shows(tag []byte) []byte {
	m := kindleRE.FindSubmatch(tag)
	if m == nil || string(m[1]) != "flow" {
		return nil
	}
	n := base32(string(m[2]))
	if d, ok := k.drawn[n]; ok {
		return d
	}
	var d []byte
	if f := k.files[n]; isDrawing(f) {
		f = f[svgRE.FindIndex(f)[0]:]
		if end := bytes.LastIndex(f, []byte("</svg>")); end > 0 {
			d, _ = k.finish(f[:end+len("</svg>")], true)
		}
	}
	k.drawn[n] = d
	return d
}

// tag finishes a start tag.
func (k *kf8Book) tag(out, tag []byte) []byte {
	done := 0
	for _, a := range attributes(tag) {
		value := tag[a.valueStart:a.valueEnd]
		if bytes.Contains(value, []byte("kindle:")) {
			found := true
			value = kindleRE.ReplaceAllFunc(value, func(link []byte) []byte {
				address := k.address(link)
				found = found && address != ""
				return []byte(address)
			})
			if found && !bytes.Contains(value, []byte("kindle:")) {
				out = append(append(out, tag[done:a.valueStart]...), value...)
				done = a.valueEnd
				continue
			}
		} else if a.name != "aid" {
			continue
		}
		out = append(out, tag[done:a.from]...)
		done = a.to
	}
	return append(out, tag[done:]...)
}

// ---- fonts ----

func fontExt(font []byte) string {
	for magic, ext := range map[string]string{"OTTO": ".otf", "\x00\x01\x00\x00": ".ttf", "true": ".ttf", "ttcf": ".ttf"} {
		if bytes.HasPrefix(font, []byte(magic)) {
			return ext
		}
	}
	return ""
}

// font unpacks a font, which can be compressed, with its start disguised. It
// returns nil for a damaged one.
func font(rec []byte) []byte {
	flags, start, keyLen, key := number(rec, 8), number(rec, 12), number(rec, 16), number(rec, 20)
	if start > len(rec) || key+keyLen > len(rec) {
		return nil
	}
	data := rec[start:]
	head := bytes.Clone(data[:min(len(data), 1040)])
	if flags&2 != 0 && keyLen > 0 {
		for i := range head {
			head[i] ^= rec[key+i%keyLen]
		}
	}
	var r io.Reader = io.MultiReader(bytes.NewReader(head), bytes.NewReader(data[len(head):]))
	if flags&1 != 0 {
		z, err := zlib.NewReader(r)
		if err != nil {
			return nil
		}
		r = z
	}
	out, err := io.ReadAll(io.LimitReader(r, epub.MaxFontBytes+1))
	if err != nil || len(out) > epub.MaxFontBytes || fontExt(out) == "" {
		return nil
	}
	return out
}

// ---- the book ----

// addPages adds what is in a KF8 file to the book.
func (b *Book) addPages(g *epub.GenBook, pictures map[int]string) ([]model.Finding, error) {
	k := b.kf8
	if !slices.ContainsFunc(k.pages, func(p kf8Page) bool { return !noText(string(p.text)) }) {
		return nil, model.Rejectf("MOBI-007", model.RejectDamaged, "This MOBI book contains no text.")
	}
	g.Fonts, g.Styles = map[string][]byte{}, map[string][]byte{}
	for n, name := range pictures {
		k.paths[n] = "../images/" + name
	}
	for n, f := range k.fonts {
		name := fmt.Sprintf("%05d%s", n, fontExt(f))
		k.paths[n] = "../fonts/" + name
		g.Fonts[name] = f
	}
	k.markPlaces()
	for n, f := range k.files {
		if !isDrawing(f) {
			g.Styles[styleName(n)] = []byte(decodeString(k.css(f), b.UTF8))
		}
	}
	if len(k.pages)+len(g.Images)+len(g.Fonts)+len(g.Styles) > maxParts {
		return nil, tooMany()
	}
	for i := range k.pages {
		page, err := k.finish(k.pages[i].text, false)
		if err != nil {
			return nil, err
		}
		k.size += len(page)
		g.Chapters = append(g.Chapters, epub.GenChapter{ID: pageID(i), Page: []byte(decodeString(page, b.UTF8))})
	}
	for i, e := range k.toc {
		if a := k.link(e.place); a != "" {
			k.toc[i].target = "OEBPS/text/" + a
		}
	}
	if g.TOC = nest(k.toc); len(g.TOC) == 0 {
		for i, c := range g.Chapters {
			g.Chapters[i].Title = heading(string(c.Page))
		}
		nameChapters(g.Chapters)
	}
	g.RightToLeft, g.FixedLayout = b.RightToLeft, b.FixedLayout
	if k.noTOC {
		return []model.Finding{model.NewFinding("MOBI-012", model.SevInfo, "", "The list of contents of this file is damaged; ebook_sync made one from its headings.")}, nil
	}
	return nil, nil
}
