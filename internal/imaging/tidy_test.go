package imaging

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math/rand/v2"
	"strings"
	"testing"
)

// chunk is one part of a PNG file.
func chunk(kind string, data []byte) []byte {
	b := binary.BigEndian.AppendUint32(nil, uint32(len(data)))
	b = append(append(b, kind...), data...)
	return binary.BigEndian.AppendUint32(b, crc32.ChecksumIEEE(b[4:]))
}

// segment is one part of a JPEG file.
func segment(marker byte, data string) []byte {
	return append([]byte{0xFF, marker, byte((len(data) + 2) >> 8), byte(len(data) + 2)}, data...)
}

// layeredJPEG is a gray square, as a JPEG whose layers each make it finer.
func layeredJPEG(layers ...string) []byte {
	b := append([]byte{0xFF, 0xD8}, segment(0xDB, "\x00"+strings.Repeat("\x01", 64))...)
	b = append(b, segment(0xC2, "\x08\x00\x08\x00\x08\x03\x01\x11\x00\x02\x11\x00\x03\x11\x00")...)
	for _, table := range []string{"\x00", "\x10"} { // each has one code, which means zero
		b = append(b, segment(0xC4, table+"\x01"+strings.Repeat("\x00", 16))...)
	}
	for _, header := range layers {
		b = append(append(b, segment(0xDA, header)...), 0x1F)
	}
	return append(b, 0xFF, 0xD9)
}

// Two layers that a reader can use: the brightness and the colors of each
// square, then what is in it.
const wholeLayer, fineLayer = "\x03\x01\x00\x02\x00\x03\x00\x00\x00\x01", "\x01\x01\x00\x01\x3f\x02"

// insert puts something into a file at a place.
func insert(b []byte, at int, what ...[]byte) []byte {
	return bytes.Join([][]byte{b[:at], bytes.Join(what, nil), b[at:]}, nil)
}

func testPictures(t testing.TB) (pngFile, palettePNG, jpegFile, gifFile []byte) {
	t.Helper()
	r := image.Rect(0, 0, 90, 70)
	m, p := image.NewNRGBA(r), image.NewPaletted(r, color.Palette{color.White, color.Black, color.RGBA{200, 30, 30, 255}, color.Transparent})
	scene(m)
	scene(p)
	var a, b, c, d bytes.Buffer
	for _, err := range []error{png.Encode(&a, m), png.Encode(&b, p), jpeg.Encode(&c, m, nil), gif.Encode(&d, p, nil)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	return a.Bytes(), b.Bytes(), c.Bytes(), d.Bytes()
}

func samePicture(t *testing.T, name string, got, want []byte) {
	t.Helper()
	g, _, err := Decode(got)
	if err != nil {
		t.Errorf("%s: %v", name, err)
		return
	}
	w, _, err := Decode(want)
	if err != nil {
		t.Fatal(err)
	}
	if g.Bounds() != w.Bounds() {
		t.Errorf("%s: %v, want %v", name, g.Bounds(), w.Bounds())
		return
	}
	for y := range w.Bounds().Dy() {
		for x := range w.Bounds().Dx() {
			if g.At(x, y) != w.At(x, y) {
				t.Errorf("%s: the picture changed at %d, %d", name, x, y)
				return
			}
		}
	}
}

// TestTidy: a picture keeps what it shows, and loses what only strains or
// tricks a reader.
func TestTidy(t *testing.T) {
	pngFile, palettePNG, jpegFile, gifFile := testPictures(t)
	const ihdrEnd = 8 + 25
	sos := bytes.Index(jpegFile, []byte{0xFF, 0xDA})
	exif := func(order string, tags ...string) string {
		s := "Exif\x00\x00" + order
		if order == "II" {
			return s + "\x2a\x00\x08\x00\x00\x00" + string(rune(len(tags))) + "\x00" + strings.Join(tags, "") + "\x00\x00\x00\x00"
		}
		return s + "\x00\x2a\x00\x00\x00\x08\x00" + string(rune(len(tags))) + strings.Join(tags, "") + "\x00\x00\x00\x00"
	}
	animated := func(n int, w, h int) []byte {
		g := &gif.GIF{}
		for i := range n {
			f := image.NewPaletted(image.Rect(0, 0, w, h), color.Palette{color.White, color.Black})
			f.Pix[i%len(f.Pix)] = 1
			g.Image, g.Delay = append(g.Image, f), append(g.Delay, 10)
		}
		var b bytes.Buffer
		if err := gif.EncodeAll(&b, g); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}

	// The packed picture can be cut into parts of any size.
	inParts := func(sizes ...int) []byte {
		at := bytes.Index(pngFile, []byte("IDAT")) - 4
		packed := pngFile[at+8 : at+8+int(binary.BigEndian.Uint32(pngFile[at:]))]
		var parts [][]byte
		for _, n := range append(sizes, len(packed)) {
			n = min(n, len(packed))
			parts, packed = append(parts, chunk("IDAT", packed[:n])), packed[n:]
		}
		return insert(append(bytes.Clone(pngFile[:at]), chunk("IEND", nil)...), at, parts...)
	}

	for name, b := range map[string][]byte{"PNG": pngFile, "PNG in tiny parts": inParts(1, 1, 1, 5), "PNG with a palette": palettePNG, "JPEG": jpegFile,
		"JPEG in layers": layeredJPEG(wholeLayer, fineLayer, "\x03\x01\x00\x02\x00\x03\x00\x00\x00\x10", "\x01\x01\x00\x01\x3f\x21"), "GIF": gifFile, "animated GIF": animated(3, 9, 9)} {
		if out, whole, err := Tidy(b); err != nil || !whole || !bytes.Equal(out, b) {
			t.Errorf("%s: an ordinary picture was changed (whole %v, %v)", name, whole, err)
		}
	}

	for name, c := range map[string]struct{ in, want []byte }{
		"PNG with text, a profile and a part that nobody knows": {
			insert(insert(pngFile, len(pngFile)-12, chunk("tEXt", []byte("Comment\x00hello")), chunk("xyZz", nil)), ihdrEnd,
				chunk("zTXt", []byte("c\x00\x00bomb")), chunk("iCCP", []byte("p\x00\x00bomb")), chunk("eXIf", []byte("MM"))), pngFile},
		"PNG with an empty part":       {inParts(0, 1), inParts(1)},
		"PNG that is animated":         {insert(pngFile, ihdrEnd, chunk("acTL", make([]byte, 8)), chunk("fcTL", make([]byte, 26))), pngFile},
		"PNG with something behind it": {append(bytes.Clone(pngFile), "PK\x03\x04 and a ZIP file"...), pngFile},
		"PNG with two palettes":        {insert(palettePNG, bytes.Index(palettePNG, []byte("IDAT"))-4, chunk("PLTE", make([]byte, 9))), palettePNG},
		"JPEG with notes, a preview and a profile": {
			insert(jpegFile, 2, segment(0xE1, "http://ns.adobe.com/xap/1.0/\x00<x/>"), segment(0xE2, "ICC_PROFILE\x00\x01\x01xyz"), segment(0xED, "Photoshop 3.0"), segment(0xFE, "hello")), jpegFile},
		"JPEG with something behind it": {append(bytes.Clone(jpegFile), jpegFile...), jpegFile},
		"JPEG with junk between parts":  {insert(jpegFile, sos, []byte("junk\xff\x00")), jpegFile},
		"JPEG with a preview inside": {insert(jpegFile, 2, segment(0xE0, "JFIF\x00\x01\x01\x01\x00\x60\x00\x60\x02\x01abcdef"), segment(0xE0, "JFXX\x00")),
			insert(jpegFile, 2, segment(0xE0, "JFIF\x00\x01\x01\x01\x00\x60\x00\x60\x00\x00"))},
		"JPEG that says more than it has to about its colors": {insert(jpegFile, 2, segment(0xEE, "Adobe\x00\x64\x00\x00\x00\x00\x01and more")),
			insert(jpegFile, 2, segment(0xEE, "Adobe\x00\x64\x00\x00\x00\x00\x01"))},
		"JPEG with odd numbers where readers look for none": {bytes.Replace(jpegFile, []byte("\x03\x11\x00\x3f\x00"), []byte("\x03\x11\xf5\x3e\x21"), 1), jpegFile},
		"JPEG with zeros there":                             {bytes.Replace(jpegFile, []byte("\x03\x11\x00\x3f\x00"), []byte("\x03\x11\x00\x00\x00"), 1), jpegFile},
		"JPEG that says it is upright":                      {insert(jpegFile, 2, segment(0xE1, exif("II", "\x12\x01\x03\x00\x01\x00\x00\x00\x01\x00\x00\x00"))), jpegFile},
		"GIF with a comment, a text and a part of another program": {
			insert(gifFile, len(gifFile)-1, []byte("\x21\xfe\x05hello\x00\x21\x01\x0c123456789012\x02hi\x00\x21\xff\x0bXMP DataXMP\x03abc\x00")), gifFile},
		"GIF with something behind it": {append(bytes.Clone(gifFile), "more"...), gifFile},
	} {
		if out, whole, err := Tidy(c.in); err != nil || !whole || !bytes.Equal(out, c.want) {
			t.Errorf("%s: %d bytes, want %d (whole %v, %v)", name, len(out), len(c.want), whole, err)
		}
	}

	// Another photo behind the first one is gone, and its layers do not count.
	two := insert(jpegFile, len(jpegFile)-2, jpegFile[sos:len(jpegFile)-2])
	for name, c := range map[string]struct {
		in   []byte
		want int
	}{"PNG": {pngFile, 1}, "JPEG": {jpegFile, 1}, "JPEG with two layers": {two, 2}, "JPEG with another behind it": {append(bytes.Clone(two), two...), 2}} {
		if out, _, err := Tidy(c.in); err != nil || Layers(out) != c.want {
			t.Errorf("%s: %d layers, want %d (%v)", name, Layers(out), c.want, err)
		}
	}

	// Which way is up stays, and nothing else that the camera wrote.
	for _, order := range []string{"II", "MM"} {
		camera, turned := "\x0f\x01\x02\x00\x04\x00\x00\x00ACME", "\x12\x01\x03\x00\x01\x00\x00\x00\x06\x00\x00\x00"
		if order == "MM" {
			camera, turned = "\x01\x0f\x00\x02\x00\x00\x00\x04ACME", "\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06\x00\x00"
		}
		want := insert(jpegFile, 2, segment(0xE1, exif("MM", "\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06\x00\x00")))
		if out, whole, err := Tidy(insert(jpegFile, 2, segment(0xE1, exif(order, camera, turned)))); err != nil || !whole || !bytes.Equal(out, want) {
			t.Errorf("turned JPEG (%s): %d bytes, want %d (whole %v, %v)", order, len(out), len(want), whole, err)
		}
	}

	// A frame that is larger than the picture says: the picture says the truth
	// afterwards, so that its size can be judged.
	small := bytes.Clone(gifFile)
	copy(small[6:], "\x01\x00\x01\x00")
	out, whole, err := Tidy(small)
	if err != nil || !whole {
		t.Errorf("GIF with a wrong size: whole %v, %v", whole, err)
	}
	samePicture(t, "GIF with a wrong size", out, gifFile)

	// A reader keeps something for each frame.
	out, whole, err = Tidy(animated(maxFrames+5, 2, 2))
	if g, gerr := gif.DecodeAll(bytes.NewReader(out)); err != nil || !whole || gerr != nil || len(g.Image) != maxFrames {
		t.Errorf("endless animation: whole %v, %v, %v", whole, err, gerr)
	}
}

// TestTidyDamaged: what is left of a damaged picture is a well-formed file; if
// nothing is left, that is said.
func TestTidyDamaged(t *testing.T) {
	pngFile, palettePNG, jpegFile, gifFile := testPictures(t)
	noise := make([]byte, 5000)
	r := rand.New(rand.NewPCG(1, 2))
	for i := range noise {
		noise[i] = byte(r.Uint32())
	}
	idat := bytes.Index(pngFile, []byte("IDAT"))
	sos := bytes.Index(jpegFile, []byte{0xFF, 0xDA})
	sof := bytes.Index(jpegFile, []byte{0xFF, 0xC0})
	change := func(b []byte, at int, to string) []byte {
		b = bytes.Clone(b)
		copy(b[at:], to)
		return b
	}
	fixSum := func(b []byte) []byte {
		binary.BigEndian.PutUint32(b[29:], crc32.ChecksumIEEE(b[12:29]))
		return b
	}

	for name, b := range map[string][]byte{
		"PNG cut in half":  pngFile[:len(pngFile)/2],
		"PNG without end":  pngFile[:len(pngFile)-12],
		"PNG, wrong sum":   change(pngFile, idat+8, "\x00\x00"),
		"JPEG cut in half": jpegFile[:(sos+len(jpegFile))/2],
		"JPEG without end": jpegFile[:len(jpegFile)-2],
		"GIF cut in half":  gifFile[:len(gifFile)*3/4],
		"GIF without end":  gifFile[:len(gifFile)-1],
	} {
		out, whole, err := Tidy(b)
		if err != nil || whole {
			t.Errorf("%s: whole %v, %v", name, whole, err)
			continue
		}
		again, whole, err := Tidy(out)
		if err != nil || !whole || !bytes.Equal(again, out) {
			t.Errorf("%s: what is left is not whole (%v, %v)", name, whole, err)
		}
	}

	// A reader refuses the whole picture over a layer whose numbers cannot be.
	for name, header := range map[string]string{
		"the first and more":       "\x01\x01\x00\x00\x05\x00",
		"backwards":                "\x01\x01\x00\x06\x05\x00",
		"backwards to the first":   "\x01\x01\x00\x05\x00\x00",
		"beyond the last":          "\x01\x01\x00\x01\x40\x00",
		"several colors":           "\x03\x01\x00\x02\x00\x03\x00\x01\x05\x00",
		"two steps finer":          "\x01\x01\x00\x01\x3f\x31",
		"coarser than anything is": "\x01\x01\x00\x01\x3f\x0e",
		"coarser than it was":      "\x01\x01\x00\x01\x3f\x23",
		"as fine as it was":        "\x01\x01\x00\x01\x3f\xff",
	} {
		for _, kind := range []string{"\xff\xc2", "\xff\xca"} { // packed in the usual way, and in a rare one
			of := func(layers ...string) []byte {
				return bytes.Replace(layeredJPEG(layers...), []byte("\xff\xc2"), []byte(kind), 1)
			}
			out, whole, err := Tidy(of(wholeLayer, fineLayer, header, fineLayer))
			if want := of(wholeLayer, fineLayer); err != nil || whole || !bytes.Equal(out, want) {
				t.Errorf("JPEG with a wrong layer (%s): %d bytes, want %d (whole %v, %v)", name, len(out), len(want), whole, err)
			}
		}
		if _, _, err := Tidy(layeredJPEG(header)); err == nil {
			t.Errorf("JPEG whose only layer is wrong (%s) is taken for a picture", name)
		}
	}
	if _, _, err := Decode(layeredJPEG(wholeLayer, fineLayer)); err != nil {
		t.Fatal("the test's own picture:", err)
	}

	for name, b := range map[string][]byte{
		"nothing":                             nil,
		"unknown":                             []byte("\x00\x01\x02hello"),
		"PNG, only its start":                 pngFile[:8],
		"PNG, then noise":                     append(bytes.Clone(pngFile[:33]), noise...),
		"PNG without a picture":               append(bytes.Clone(pngFile[:33]), chunk("IEND", nil)...),
		"PNG whose picture is noise":          append(append(bytes.Clone(pngFile[:33]), chunk("IDAT", noise)...), chunk("IEND", nil)...),
		"PNG without a palette":               bytes.Replace(palettePNG, []byte("PLTE"), []byte("plTe"), 1),
		"PNG of no width":                     fixSum(change(pngFile, 16, "\x00\x00\x00\x00")),
		"PNG with 3 bits for a color":         fixSum(change(pngFile, 24, "\x03")),
		"PNG packed in an unknown way":        fixSum(change(pngFile, 26, "\x01")),
		"PNG for Apple's devices only":        insert(pngFile, 8, chunk("CgBI", []byte("\x50\x00\x20\x06"))),
		"PNG with a part that stops a reader": insert(pngFile, 33, chunk("QQQQ", nil)),
		"JPEG, only its start":                jpegFile[:3],
		"JPEG, noise after the start":         append(bytes.Clone(jpegFile[:2]), append([]byte{0xFF}, noise...)...),
		"JPEG without a picture":              append(bytes.Clone(jpegFile[:sos]), 0xFF, 0xD9),
		"JPEG without a size":                 append(bytes.Clone(jpegFile[:sof]), jpegFile[sof+2+int(binary.BigEndian.Uint16(jpegFile[sof+2:])):]...),
		"JPEG of no height":                   change(jpegFile, sof+5, "\x00\x00"),
		"JPEG of a rare kind":                 change(jpegFile, sof+1, "\xc3"),
		"JPEG with 12 bits for a color":       change(jpegFile, sof+4, "\x0c"),
		"JPEG with two sizes":                 insert(jpegFile, sof, jpegFile[sof:sos]),
		"JPEG with 200 layers":                insert(jpegFile, len(jpegFile)-2, bytes.Repeat(jpegFile[sos:len(jpegFile)-2], 200)),
		"GIF, only its start":                 gifFile[:13],
		"GIF without a picture":               append(bytes.Clone(gifFile[:13+3*4]), 0x3B),
		"GIF, then noise":                     append(bytes.Clone(gifFile[:13]), noise...),
	} {
		if out, _, err := Tidy(b); err == nil {
			t.Errorf("%s: there is no picture in it, but %d bytes came out", name, len(out))
		}
	}
}

// FuzzTidy: whatever a file contains, what comes out is well-formed, and shows
// the same picture if there is one.
func FuzzTidy(f *testing.F) {
	pngFile, palettePNG, jpegFile, gifFile := testPictures(f)
	for _, b := range [][]byte{pngFile, palettePNG, jpegFile, layeredJPEG(wholeLayer, fineLayer), gifFile} {
		f.Add(b)
		f.Add(b[:len(b)*2/3])
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		out, _, err := Tidy(b)
		if err != nil {
			return
		}
		again, whole, err := Tidy(out)
		if err != nil || !whole || !bytes.Equal(again, out) {
			t.Fatalf("what came out is not tidy: whole %v, %v", whole, err)
		}
		w, h, format, err := Config(b)
		if err != nil || int64(w)*int64(h) > 1<<20 {
			return
		}
		if _, _, err := Decode(b); err != nil {
			return
		}
		if format == GIF {
			return // the size may have been put right
		}
		samePicture(t, format, out, b)
	})
}
