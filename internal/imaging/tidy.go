package imaging

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
)

const (
	maxFrames = 1000 // of an animated GIF; a reader keeps something for each
	maxScans  = 100  // of a JPEG; a reader goes through the whole picture for each
)

var (
	errNoPicture = errors.New("there is no picture in it")
	errRareKind  = errors.New("it is of a kind that readers do not know")
	errScans     = errors.New("it has too many layers")
)

// Tidy looks through a PNG, JPEG or GIF without decoding its pixels, which
// would take far longer. What it returns has the parts in it that show the
// picture, and only them: notes, previews, color profiles and parts that
// nobody knows are gone, and so is what comes after the picture. If something
// is damaged or missing, whole is false, and what could be read makes a
// well-formed file. If that is nothing, there is an error.
//
// It is the same slice if nothing had to change.
func Tidy(b []byte) (out []byte, whole bool, err error) {
	t := &tidier{src: b}
	switch Sniff(b) {
	case PNG:
		whole, err = t.png()
	case JPEG:
		whole, err = t.jpeg()
	case GIF:
		whole, err = t.gif()
	default:
		err = errRareKind
	}
	if err != nil {
		return nil, false, err
	}
	n := 0
	for _, p := range t.parts {
		n += len(p)
	}
	if !t.changed && n == len(b) {
		return b, whole, nil
	}
	return bytes.Join(t.parts, nil), whole, nil
}

// Layers returns how many times a reader has to go through a picture that
// Tidy has seen to: once, or for each layer of a JPEG.
func Layers(b []byte) int {
	if Sniff(b) != JPEG {
		return 1
	}
	return bytes.Count(b, []byte{0xFF, 0xDA}) // inside a layer, a zero follows 0xFF
}

// tidier collects the parts of a picture that stay.
type tidier struct {
	src     []byte
	parts   [][]byte
	changed bool // some are not as they were
}

// keep keeps a part of the file as it is.
func (t *tidier) keep(from, to int) { t.parts = append(t.parts, t.src[from:to]) }

// add adds a part that is not in the file, or not like this.
func (t *tidier) add(p []byte) { t.parts, t.changed = append(t.parts, p), true }

// A PNG consists of parts with a length, a name and a checksum.
type pngPart struct {
	name  string
	data  []byte
	end   int
	cut   bool // the file ends before it does
	right bool // the checksum is right
}

func pngPartAt(b []byte, pos int) (p pngPart) {
	if len(b)-pos < 8 {
		return pngPart{cut: true}
	}
	n, body := uint64(binary.BigEndian.Uint32(b[pos:])), b[pos+8:]
	p.name = string(b[pos+4 : pos+8])
	if n+4 > uint64(len(body)) {
		p.data, p.end, p.cut = body, len(b), true
		return p
	}
	p.data, p.end = body[:n], pos+12+int(n)
	p.right = crc32.ChecksumIEEE(b[pos+4:p.end-4]) == binary.BigEndian.Uint32(body[n:])
	return p
}

func (p pngPart) bytes() []byte {
	b := make([]byte, 0, len(p.data)+12)
	b = binary.BigEndian.AppendUint32(b, uint32(len(p.data)))
	b = append(append(b, p.name...), p.data...)
	return binary.BigEndian.AppendUint32(b, crc32.ChecksumIEEE(b[4:]))
}

func (t *tidier) png() (whole bool, err error) {
	var kind byte     // how it stores colors
	palette := 0      // the number of colors in its palette
	begun := false    // the picture has begun
	var packed []byte // its first two bytes, which can be in two parts
	seen := map[string]bool{}
	whole = true
	t.keep(0, 8)
	pos := 8
parts:
	for {
		p := pngPartAt(t.src, pos)
		n, first, stays := len(p.data), pos == 8, false
		if p.cut && p.name != "IDAT" {
			whole = false
			break
		}
		if first != (p.name == "IHDR") {
			if first {
				return false, errRareKind // for Apple's devices only, for example
			}
			whole = false
			break
		}
		switch p.name {
		case "IHDR":
			if !pngHeaderOK(p.data) {
				return false, errRareKind
			}
			kind, stays = p.data[9], true
		case "PLTE":
			if kind&3 != 0 && palette == 0 && !begun && n > 0 && n%3 == 0 && n <= 3*256 {
				palette, stays = n/3, true
			}
		case "tRNS": // which colors to see through
			stays = !begun && !seen[p.name] && (kind == 0 && n == 2 || kind == 2 && n == 6 || kind == 3 && n > 0 && n <= palette)
		case "gAMA": // how bright it is
			stays = !begun && !seen[p.name] && palette == 0 && n == 4 && binary.BigEndian.Uint32(p.data) != 0
		case "pHYs": // how large it is meant to be
			stays = !begun && !seen[p.name] && n == 9
		case "IDAT":
			packed = append(packed, p.data[:min(n, 2-len(packed))]...)
			if kind == 3 && palette == 0 || len(packed) == 2 && !zlibOK(packed) {
				return false, errNoPicture
			}
			begun, stays = true, n > 0
		case "IEND":
			break parts
		default:
			if p.name[0]&0x20 == 0 {
				// A capital letter: who does not know it has to stop here.
				whole = false
				break parts
			}
		}
		if stays {
			seen[p.name] = true
			if p.right {
				t.keep(pos, p.end)
			} else {
				whole = false
				t.add(p.bytes())
			}
		}
		pos = p.end
	}
	if len(packed) < 2 {
		return false, errNoPicture
	}
	if p := pngPartAt(t.src, pos); p.name == "IEND" && p.right && len(p.data) == 0 {
		t.keep(pos, p.end)
	} else {
		t.add(pngPart{name: "IEND"}.bytes())
	}
	return whole, nil
}

func pngHeaderOK(h []byte) bool {
	if len(h) != 13 {
		return false
	}
	w, height := binary.BigEndian.Uint32(h), binary.BigEndian.Uint32(h[4:])
	depths := map[byte]string{0: "\x01\x02\x04\x08\x10", 2: "\x08\x10", 3: "\x01\x02\x04\x08", 4: "\x08\x10", 6: "\x08\x10"}[h[9]]
	return w > 0 && w < 1<<31 && height > 0 && height < 1<<31 && bytes.IndexByte([]byte(depths), h[8]) >= 0 &&
		h[10] == 0 && h[11] == 0 && h[12] <= 1
}

// zlibOK reports whether packed data can begin with these two bytes.
func zlibOK(b []byte) bool {
	return b[0]&0x0F == 8 && b[0]>>4 <= 7 && b[1]&0x20 == 0 && binary.BigEndian.Uint16(b)%31 == 0
}

func (t *tidier) jpeg() (whole bool, err error) {
	b := t.src
	var colors map[byte]bool // the names of the color channels, once the size is known
	layered := false         // each layer makes the picture finer
	scans := 0
	seen := map[string]bool{}
	once := func(name string) bool { first := !seen[name]; seen[name] = true; return first }
	t.keep(0, 2)
	pos := 2
parts:
	for {
		// A part begins with 0xFF and its kind. Readers skip what is before.
		for pos+1 < len(b) && (b[pos] != 0xFF || b[pos+1] == 0xFF || b[pos+1] == 0) {
			pos++
		}
		if pos+1 >= len(b) {
			break
		}
		kind := b[pos+1]
		switch {
		case kind == 0xD9: // the end
			if scans == 0 {
				return false, errNoPicture
			}
			t.keep(pos, pos+2)
			return true, nil
		case kind == 0xD8, kind == 0x01, kind >= 0xD0 && kind <= 0xD7: // they have no content
			pos += 2
			continue
		case kind < 0xC0, kind >= 0xF0 && kind < 0xFE:
			break parts // nobody uses these
		}
		if pos+4 > len(b) {
			break
		}
		n := int(binary.BigEndian.Uint16(b[pos+2:]))
		end := pos + 2 + n
		if n < 2 || end > len(b) {
			break
		}
		data := b[pos+4 : end]
		switch kind {
		case 0xC0, 0xC1, 0xC2, 0xC9, 0xCA: // the size, and the kind of JPEG
			if colors != nil {
				break parts
			}
			if colors = jpegColors(data); colors == nil {
				return false, errRareKind
			}
			layered = kind == 0xC2 || kind == 0xCA
			t.keep(pos, end)
		case 0xC3, 0xC5, 0xC6, 0xC7, 0xC8, 0xCB, 0xCD, 0xCE, 0xCF, 0xDE, 0xDF:
			if scans > 0 {
				break parts
			}
			return false, errRareKind
		case 0xC4: // tables to unpack it with
			if !huffmanOK(data) {
				break parts
			}
			t.keep(pos, end)
		case 0xDB:
			if !quantizationOK(data) {
				break parts
			}
			t.keep(pos, end)
		case 0xCC:
			if len(data) == 0 || len(data)%2 != 0 {
				break parts
			}
			t.keep(pos, end)
		case 0xDD:
			if len(data) != 2 {
				break parts
			}
			t.keep(pos, end)
		case 0xDA: // the picture, or a layer of it
			if !scanOK(data, colors, layered) {
				break parts
			}
			start := end
			if end = scanEnd(b, start); end == start {
				break parts
			}
			if scans++; scans > maxScans {
				return false, errScans
			}
			if !layered && string(data[len(data)-3:]) != onlyLayer {
				t.keep(pos, start-3)
				t.add([]byte(onlyLayer))
				pos = start
			}
			t.keep(pos, end)
		case 0xE0:
			if len(data) >= 14 && string(data[:5]) == "JFIF\x00" && once("JFIF") {
				if len(data) == 14 && data[12] == 0 && data[13] == 0 {
					t.keep(pos, end)
				} else { // without the preview
					t.add(append([]byte{0xFF, 0xE0, 0, 16}, append(bytes.Clone(data[:12]), 0, 0)...))
				}
			}
		case 0xE1:
			if o := orientation(data); o > 1 && once("Exif") {
				t.add([]byte("\xff\xe1\x00\x22Exif\x00\x00MM\x00\x2a\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00" + string(rune(o)) + "\x00\x00\x00\x00\x00\x00"))
			}
		case 0xEE: // how the colors are meant
			if len(data) >= 12 && string(data[:5]) == "Adobe" && once("Adobe") {
				if len(data) == 12 {
					t.keep(pos, end)
				} else {
					t.add(append([]byte{0xFF, 0xEE, 0, 14}, data[:12]...))
				}
			}
		}
		pos = end
	}
	if scans == 0 {
		return false, errNoPicture
	}
	t.add([]byte{0xFF, 0xD9})
	return false, nil
}

// jpegColors returns the names of the color channels of a JPEG, from the part
// that says how large it is; nil if readers cannot show such a JPEG.
func jpegColors(d []byte) map[byte]bool {
	if len(d) < 6 || d[0] != 8 || d[1]|d[2] == 0 || d[3]|d[4] == 0 || d[5] == 0 || d[5] == 2 || d[5] > 4 || len(d) != 6+3*int(d[5]) {
		return nil
	}
	names := map[byte]bool{}
	for c := d[6:]; len(c) > 0; c = c[3:] {
		if across, down := c[1]>>4, c[1]&15; names[c[0]] || across == 0 || across > 4 || down == 0 || down > 4 || c[2] > 3 {
			return nil
		}
		names[c[0]] = true
	}
	return names
}

func huffmanOK(d []byte) bool {
	for len(d) > 0 {
		if len(d) < 17 || d[0]&^0x13 != 0 {
			return false
		}
		n := 17
		for _, c := range d[1:17] {
			n += int(c)
		}
		if n > 17+256 || n > len(d) {
			return false
		}
		d = d[n:]
	}
	return true
}

func quantizationOK(d []byte) bool {
	for len(d) > 0 {
		n := 1 + 64<<(d[0]>>4&1)
		if d[0]&^0x13 != 0 || n > len(d) {
			return false
		}
		d = d[n:]
	}
	return true
}

// onlyLayer is how a JPEG that does not come in layers begins its picture: with
// all 64 numbers of each square, as fine as they are. Some files say something
// else, which readers do not look at.
const onlyLayer = "\x00\x3f\x00"

// scanOK checks what stands before packed data. Readers refuse a JPEG in layers
// as a whole when one of them says something impossible: which numbers it has
// of each square, and how fine they were and are now.
func scanOK(d []byte, colors map[byte]bool, layered bool) bool {
	if len(d) == 0 || d[0] == 0 || d[0] > 4 || len(d) != 4+2*int(d[0]) {
		return false
	}
	for c := d[1 : 1+2*int(d[0])]; len(c) > 0; c = c[2:] {
		if !colors[c[0]] || c[1]&^0x33 != 0 {
			return false
		}
	}
	first, last, before, now := d[len(d)-3], d[len(d)-2], d[len(d)-1]>>4, d[len(d)-1]&15
	return !layered || (first|last == 0 || 0 < first && first <= last && last < 64 && d[0] == 1) && (before == 0 || before == now+1) && now <= 13
}

// scanEnd finds the end of the packed data that begins at pos: 0xFF followed
// by neither 0 nor a restart marker.
func scanEnd(b []byte, pos int) int {
	for {
		i := bytes.IndexByte(b[pos:], 0xFF)
		if i < 0 {
			return len(b)
		}
		pos += i
		next := pos + 1
		for next < len(b) && b[next] == 0xFF {
			next++
		}
		if next == len(b) || b[next] != 0 && (b[next] < 0xD0 || b[next] > 0xD7) {
			return pos
		}
		pos = next + 1
	}
}

// orientation reads how a camera was held: 1 to 8, 1 if it was upright.
func orientation(exif []byte) uint16 {
	t, ok := bytes.CutPrefix(exif, []byte("Exif\x00\x00"))
	if !ok || len(t) < 8 {
		return 1
	}
	var order binary.ByteOrder = binary.BigEndian
	if t[0] == 'I' {
		order = binary.LittleEndian
	}
	at := uint64(order.Uint32(t[4:]))
	if order.Uint16(t[2:]) != 42 || at+2 > uint64(len(t)) {
		return 1
	}
	n := int(order.Uint16(t[at:]))
	for e := t[at+2:]; n > 0 && len(e) >= 12; n, e = n-1, e[12:] {
		if v := order.Uint16(e[8:]); order.Uint16(e) == 0x0112 && order.Uint16(e[2:]) == 3 && v >= 1 && v <= 8 {
			return v
		}
	}
	return 1
}

func (t *tidier) gif() (whole bool, err error) {
	b := t.src
	if len(b) < 13 {
		return false, errNoPicture
	}
	table := func(flags byte) int {
		if flags&0x80 == 0 {
			return 0
		}
		return 3 << (flags&7 + 1)
	}
	u16 := func(at int) int { return int(binary.LittleEndian.Uint16(b[at:])) }
	width, height := u16(6), u16(8)
	pos := 13 + table(b[10])
	if pos > len(b) {
		return false, errNoPicture
	}
	t.keep(0, pos)
	frames, looped := 0, false
	var control [2]int // how to show the next frame
parts:
	for {
		switch {
		case pos >= len(b):
			break parts
		case b[pos] == 0x3B: // the end
			whole = true
			break parts
		case frames == maxFrames:
			whole = true
			break parts
		case b[pos] == 0x21 && pos+2 < len(b):
			end, ok := gifBlocks(b, pos+2)
			if !ok {
				break parts
			}
			switch kind := b[pos+1]; {
			case kind == 0xF9 && end == pos+8 && b[pos+2] == 4:
				control = [2]int{pos, end}
			case kind == 0xFF && end == pos+19 && string(b[pos+2:pos+14]) == "\x0bNETSCAPE2.0" && b[pos+14] == 3 && frames == 0 && !looped:
				looped = true
				t.keep(pos, end)
			}
			pos = end
		case b[pos] == 0x2C && pos+10 < len(b):
			start := pos + 10 + table(b[pos+9])
			if start+1 >= len(b) || b[start] == 0 || b[start] > 8 {
				break parts
			}
			end, ok := gifBlocks(b, start+1)
			w, h := u16(pos+5), u16(pos+7)
			if w > 0 && h > 0 && end > start+2 {
				frames++
				width, height = max(width, u16(pos+1)+w), max(height, u16(pos+3)+h)
				t.keep(control[0], control[1])
				t.keep(pos, end)
				if !ok {
					t.add([]byte{0})
				}
			}
			if !ok {
				break parts
			}
			control, pos = [2]int{}, end
		default:
			break parts
		}
	}
	if frames == 0 || width > 0xFFFF || height > 0xFFFF {
		return false, errNoPicture
	}
	if width != u16(6) || height != u16(8) {
		head := bytes.Clone(t.parts[0])
		binary.LittleEndian.PutUint16(head[6:], uint16(width))
		binary.LittleEndian.PutUint16(head[8:], uint16(height))
		t.parts[0], t.changed = head, true
	}
	if whole && b[pos] == 0x3B {
		t.keep(pos, pos+1)
	} else {
		t.add([]byte{0x3B})
	}
	return whole, nil
}

// gifBlocks finds the end of a row of blocks, each with its length in front,
// after which comes an empty one. ok is false if the file ends before that;
// then it is the end of the last block that is there.
func gifBlocks(b []byte, pos int) (end int, ok bool) {
	for pos < len(b) {
		next := pos + 1 + int(b[pos])
		if next == pos+1 {
			return next, true
		}
		if next > len(b) {
			return pos, false
		}
		pos = next
	}
	return pos, false
}
