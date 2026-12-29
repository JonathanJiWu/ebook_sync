package epub

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	_ "image/png"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/url"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/image/font/gofont/goregular"

	"github.com/JonathanJiWu/ebook_sync/internal/model"
)

func junk(n int) string {
	r := rand.New(rand.NewPCG(3, 4))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return string(b)
}

func jpegOf(t *testing.T, w, h int) string {
	t.Helper()
	m := image.NewGray(image.Rect(0, 0, w, h))
	copy(m.Pix, junk(len(m.Pix)))
	var b bytes.Buffer
	if err := jpeg.Encode(&b, m, nil); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// TestDamagedPictures: a picture reaches the Kobo only if it is one. What is
// left of a damaged one is shown.
func TestDamagedPictures(t *testing.T) {
	pic, photo := pngOf(t, 30, 40), jpegOf(t, 60, 40)
	var lyingGIF bytes.Buffer
	if err := gif.Encode(&lyingGIF, image.NewPaletted(image.Rect(0, 0, 32, 32), color.Palette{color.White, color.Black}), nil); err != nil {
		t.Fatal(err)
	}
	copy(lyingGIF.Bytes()[6:], "\x01\x00\x01\x00")
	const same, less, gone = "same", "less", "gone"
	for name, c := range map[string]struct {
		file, data, want, code string
	}{
		"a picture":                        {"a.png", pic, same, ""},
		"a photo":                          {"a.jpg", photo, same, ""},
		"a photo with the wrong name":      {"a.png", photo, same, ""},
		"half a photo":                     {"a.jpg", photo[:len(photo)*3/4], less, "IMG-003"},
		"a picture without its end":        {"a.png", pic[:len(pic)-10], less, "IMG-003"},
		"a picture with a note of 1 MB":    {"a.png", pic[:33] + string(pngChunk("zTXt", junk(1<<20))) + pic[33:], less, ""},
		"a frame larger than its picture":  {"a.gif", lyingGIF.String(), less, ""},
		"only the start of a picture":      {"a.png", pic[:33], gone, "IMG-003"},
		"the start of a picture and noise": {"a.png", pic[:33] + junk(5000), gone, "IMG-003"},
		"the start of a photo and noise":   {"a.jpg", photo[:20] + junk(5000), gone, "IMG-003"},
		"a WebP image that is none":        {"a.webp", "RIFF\x20\x00\x00\x00WEBPVP8 " + junk(40), gone, "IMG-003"},
		"a TIFF image that is none":        {"a.tif", "II*\x00" + junk(40), gone, "IMG-003"},
		"unknown bytes":                    {"a.png", junk(500), gone, "IMG-002"},
		"nothing":                          {"a.png", "", gone, "IMG-002"},
	} {
		t.Run(name, func(t *testing.T) {
			data := bookOf(t, opfOf("", pageItem+`<item id="a" href="`+c.file+`" media-type="image/png"/>`, pageRef),
				map[string]string{"c.xhtml": `<html><body><p>x<img src="` + c.file + `" alt="A boat"/>y</p></body></html>`, c.file: c.data})
			b, pkg := finish(t, data, true)
			if it := pkg.ItemByPath(c.file); c.want == same && it != nil && it.MediaType != http.DetectContentType([]byte(c.data)) {
				t.Errorf("it is listed as %s", it.MediaType)
			}
			got := gone
			switch d := b.Files.Get(c.file); {
			case string(d) == c.data && b.Files.Has(c.file):
				got = same
			case len(d) > 0:
				got = less
				if _, _, err := image.Decode(bytes.NewReader(d)); err != nil && strings.HasPrefix(name, "a ") {
					t.Errorf("what is left cannot be read: %v", err)
				}
			}
			if got != c.want || (pkg.ItemByPath(c.file) != nil) != (got != gone) {
				t.Errorf("the picture is %s, want %s; it is listed: %v", got, c.want, pkg.ItemByPath(c.file) != nil)
			}
			var codes []string
			for _, f := range b.Findings {
				if strings.HasPrefix(f.Code, "IMG") {
					codes = append(codes, f.Code)
				}
			}
			if strings.Join(codes, " ") != c.code {
				t.Errorf("findings %q, want %q", codes, c.code)
			}
		})
	}
}

// TestPictureNames: readers take a file for a drawing if its name ends in .svg,
// and only then. What shows a picture follows it to its new name.
func TestPictureNames(t *testing.T) {
	bmp := func(w, h int) string {
		b := binary.LittleEndian.AppendUint32([]byte("BM"), uint32(54+w*h*4))
		for _, v := range []int{0, 54, 40, w, h, 1 | 32<<16, 0, 0, 0, 0, 0, 0} {
			b = binary.LittleEndian.AppendUint32(b, uint32(v))
		}
		return string(b) + strings.Repeat("\x10\x20\x30\xff", w*h)
	}
	const drawing = `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink"><image xlink:href="pic.bmp"/><image xlink:href="b.svg"/><image xlink:href="large.svg"/></svg>`
	b, pkg := finish(t, bookOf(t, opfOf("", pageItem+
		`<item id="a" href="i/a.png" media-type="image/png"/>`+
		`<item id="b" href="i/b.svg" media-type="image/svg+xml"/>`+
		`<item id="c" href="i/b.png" media-type="image/png"/>`+
		`<item id="l" href="i/large.svg" media-type="image/svg+xml"/>`+
		`<item id="p" href="i/pic.bmp" media-type="image/bmp"/>`, pageRef), map[string]string{
		"c.xhtml":     `<html><body><p>x<img src="i/a.png"/><img src="i/b.svg"/><img src="i/b.png"/></p></body></html>`,
		"i/a.png":     drawing,
		"i/b.svg":     pngOf(t, 30, 40),
		"i/b.png":     pngOf(t, 31, 40),
		"i/large.svg": pngOf(t, 3300, 2),
		"i/pic.bmp":   bmp(2, 3),
	}), true)
	for name, want := range map[string]string{
		"i/a.svg": "image/svg+xml", "i/b-2.png": "image/png", "i/b.png": "image/png", "i/large.png": "image/png", "i/pic.png": "image/png",
	} {
		if it := pkg.ItemByPath(name); it == nil || it.MediaType != want || !b.Files.Has(name) {
			t.Errorf("%s is listed as %+v", name, it)
		}
	}
	if got := string(b.Files.Get("i/a.svg")); !strings.Contains(got, `"pic.png"`) || !strings.Contains(got, `"b-2.png"`) || !strings.Contains(got, `"large.png"`) {
		t.Errorf("the drawing is %s", got)
	}
	if got := string(b.Files.Get("c.xhtml")); !strings.Contains(got, `"i/a.svg"`) || !strings.Contains(got, `"i/b-2.png"`) || !strings.Contains(got, `"i/b.png"`) {
		t.Errorf("the page is %s", got)
	}
	if got := b.Files.Get("i/b-2.png"); string(got) != pngOf(t, 30, 40) {
		t.Error("the pictures have changed places")
	}
}

func pngChunk(kind, data string) []byte {
	b := binary.BigEndian.AppendUint32(nil, uint32(len(data)))
	b = append(append(b, kind...), data...)
	return binary.BigEndian.AppendUint32(b, crcOf(b[4:]))
}

// TestTooManyLargePictures: to make a picture smaller takes time, 20 seconds
// for a thousand megapixels. A small file can have far more.
func TestTooManyLargePictures(t *testing.T) {
	blank := pngOf(t, 8000, 5000)
	items, files := pageItem, map[string]string{"c.xhtml": onePage}
	for i := range 111 {
		name := "p" + itoa(i) + ".png"
		items += `<item id="p` + itoa(i) + `" href="` + name + `" media-type="image/png"/>`
		files[name] = blank
	}
	b, err := Open(bookOf(t, opfOf("", items, pageRef), files), DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	var rej *model.Reject
	if err := b.Normalize(); !errors.As(err, &rej) || rej.Code != "IMG-007" || rej.Reason != model.RejectTooLarge {
		t.Errorf("4,440 megapixels: %v", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("it took %v to refuse them", took)
	}
}

// TestTooManyLayers: a photo can have layers, and to read a hundred of them
// takes five times as long as to read one, however small the file is.
func TestTooManyLayers(t *testing.T) {
	photo := []byte(jpegOf(t, 60, 40))
	copy(photo[bytes.Index(photo, []byte{0xFF, 0xC0})+5:], "\x13\x88\x1f\x40") // 5000 rows of 8000
	at := bytes.Index(photo, []byte{0xFF, 0xDA})
	layer, end := photo[at:len(photo)-2], photo[len(photo)-2:]
	for _, c := range []struct {
		pictures, layers int
		refused          bool
	}{{20, 100, true}, {12, 100, false}, {20, 10, false}} {
		items, files := pageItem, map[string]string{"c.xhtml": onePage}
		for i := range c.pictures {
			name := "p" + itoa(i) + ".jpg"
			items += `<item id="p` + itoa(i) + `" href="` + name + `" media-type="image/jpeg"/>`
			files[name] = string(photo[:at]) + strings.Repeat(string(layer), c.layers) + string(end)
		}
		b, err := Open(bookOf(t, opfOf("", items, pageRef), files), DefaultLimits)
		if err != nil {
			t.Fatal(err)
		}
		var rej *model.Reject
		err = b.Normalize()
		if refused := errors.As(err, &rej) && rej.Code == "IMG-007" && strings.Contains(rej.Message, "800 megapixels"); refused != c.refused || err != nil && !refused {
			t.Errorf("%d pictures of 40 megapixels with %d layers: %v", c.pictures, c.layers, err)
		}
	}
}

// TestPicturesInAddresses: a picture can be a part of the page itself.
func TestPicturesInAddresses(t *testing.T) {
	pic, photo := pngOf(t, 30, 40), jpegOf(t, 60, 40)
	in := func(kind, data string) string {
		return "data:" + kind + ";base64," + base64.StdEncoding.EncodeToString([]byte(data))
	}
	huge := []byte(pic)
	copy(huge[16:], "\x00\x00\x9c\x40\x00\x00\x9c\x40")
	binary.BigEndian.PutUint32(huge[29:], crcOf(huge[12:29]))
	noted := pic[:33] + string(pngChunk("zTXt", junk(1000))) + pic[33:]
	wrapped := in("image/png", pic)
	wrapped = wrapped[:60] + "\n  " + wrapped[60:]

	for name, c := range map[string]struct{ address, want string }{
		"a picture":                  {in("image/png", pic), in("image/png", pic)},
		"a photo, called a picture":  {in("image/png", photo), in("image/jpeg", photo)},
		"with a note in it":          {in("image/png", noted), in("image/png", pic)},
		"written another way":        {"DATA:image/png," + url.PathEscape(pic), in("image/png", pic)},
		"in two lines":               {wrapped, in("image/png", pic)},
		"without padding":            {strings.TrimRight(in("image/png", pic), "="), in("image/png", pic)},
		"a picture that is too huge": {in("image/png", string(huge)), ""},
		"noise":                      {in("image/png", junk(100)), ""},
		"a page":                     {"data:text/html,<script>alert(1)</script>", ""},
		"a page, called a picture":   {"data:image/png,<script>alert(1)</script>", ""},
	} {
		oneLine := strings.ReplaceAll(c.address, "\n", "") // CSS has to have it so
		page := `<html><body><p>x<img src="` + xmlAttrEscape(c.address) + `" alt="A boat"/>y</p><p style="background: url('` + xmlAttrEscape(oneLine) + `')">z</p></body></html>`
		drawing := `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink"><image xlink:href="` + xmlAttrEscape(c.address) + `"/><rect id="r"/></svg>`
		css := `p { color: red; background: url("` + oneLine + `") }`
		b, _ := finish(t, bookOf(t, opfOf("", pageItem+`<item id="d" href="d.svg" media-type="image/svg+xml"/><item id="s" href="s.css" media-type="text/css"/>`, pageRef),
			map[string]string{"c.xhtml": page, "d.svg": drawing, "s.css": css}), true)
		for file, times := range map[string]int{"c.xhtml": 2, "d.svg": 1, "s.css": 1} {
			got := string(b.Files.Get(file))
			if c.want == "" {
				if strings.Contains(got, "base64") || strings.Contains(got, "script") {
					t.Errorf("%s: %s is %q", name, file, got)
				}
			} else if n := strings.Count(got, c.want); n != times {
				t.Errorf("%s: %s has the picture %d times, want %d: %q", name, file, n, times, got)
			}
			if file != "c.xhtml" && !strings.Contains(got, "red") && !strings.Contains(got, `id="r"`) {
				t.Errorf("%s: %s lost the rest: %q", name, file, got)
			}
		}
	}
}

// A picture that is a part of a page is not left out in silence. A background
// is no loss.
func TestLostPictureInPage(t *testing.T) {
	webp := "data:image/webp;base64," + base64.StdEncoding.EncodeToString([]byte("RIFF\x20\x00\x00\x00WEBPVP8 "+junk(40)))
	page := `<html><body><p>x<img src="` + webp + `"/><img src="` + webp + `"/><img src="http://example.com/a.png"/></p><p style="background: url(` + webp + `)">y</p></body></html>`
	_, findings, err := SanitizeDoc("c.xhtml", []byte(page), nil)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range findings {
		got = append(got, f.Code+" "+string(f.Severity)+" "+strings.Join(strings.Fields(f.Message)[:3], " "))
	}
	if want := []string{"SAN-001 warn Removed 1 reference(s)", "SAN-002 info Removed 1 script,", "IMG-008 warn Left out 2"}; !slices.Equal(got, want) {
		t.Errorf("it says %q, want %q", got, want)
	}
}

// A stylesheet can have a drawing in an address. It is still a stylesheet.
func TestDrawingInStylesheet(t *testing.T) {
	css := `.x { background: url("data:image/svg+xml;utf8,<svg xmlns='http://www.w3.org/2000/svg'/>") } .y { color: blue }`
	b, pkg := finish(t, bookOf(t, opfOf("", pageItem+`<item id="s" href="s.css" media-type="text/css"/>`, pageRef), map[string]string{"c.xhtml": onePage, "s.css": css}), true)
	if got := string(b.Files.Get("s.css")); !strings.Contains(got, "color: blue") || strings.Contains(got, "svg") || pkg.ItemByPath("s.css") == nil {
		t.Errorf("the stylesheet is %q: %+v", got, b.Findings)
	}
}

// tablesOf takes a font apart.
func tablesOf(font []byte) map[string][]byte {
	t := map[string][]byte{}
	for i := range int(binary.BigEndian.Uint16(font[4:])) {
		e := font[12+16*i:]
		at, n := binary.BigEndian.Uint32(e[8:]), binary.BigEndian.Uint32(e[12:])
		t[string(e[:4])] = font[at : at+n]
	}
	return t
}

// fontOf puts a font together.
func fontOf(kind string, tables map[string][]byte) []byte {
	b := append([]byte(kind), 0, byte(len(tables)), 0, 0, 0, 0, 0, 0)
	at := uint32(12 + 16*len(tables))
	var data []byte
	for _, name := range slices.Sorted(maps.Keys(tables)) {
		b = append(append(b, name...), 0, 0, 0, 0)
		b = binary.BigEndian.AppendUint32(b, at+uint32(len(data)))
		b = binary.BigEndian.AppendUint32(b, uint32(len(tables[name])))
		data = append(data, tables[name]...)
		for len(data)%4 != 0 {
			data = append(data, 0)
		}
	}
	return append(b, data...)
}

// woffOf packs a font for the web. say is what it adds to the size that it says
// a table has: the one with this name, or each one.
func woffOf(tables map[string][]byte, table string, say int) []byte {
	b := append([]byte("wOFF\x00\x01\x00\x00"), 0, 0, 0, 0, 0, byte(len(tables)))
	b = append(b, make([]byte, 30)...)
	at := uint32(44 + 20*len(tables))
	var data []byte
	for _, name := range slices.Sorted(maps.Keys(tables)) {
		var z bytes.Buffer
		w := zlib.NewWriter(&z)
		w.Write(tables[name])
		w.Close()
		packed := z.Bytes()
		if len(packed) >= len(tables[name]) {
			packed = tables[name]
		}
		b = append(b, name...)
		size := len(tables[name])
		if table == name || table == "" {
			size += say
		}
		for _, v := range []int{int(at) + len(data), len(packed), size, 0} {
			b = binary.BigEndian.AppendUint32(b, uint32(v))
		}
		data = append(data, packed...)
		for len(data)%4 != 0 {
			data = append(data, 0)
		}
	}
	b = append(b, data...)
	binary.BigEndian.PutUint32(b[8:], uint32(len(b)))
	return b
}

// TestFonts: a font reaches the Kobo only if a reader can find its way in it.
func TestFonts(t *testing.T) {
	regular := goregular.TTF
	with := func(name string, change func(b []byte) []byte) []byte {
		tables := tablesOf(regular)
		if tables[name] = change(bytes.Clone(tables[name])); tables[name] == nil {
			delete(tables, name)
		}
		return fontOf("\x00\x01\x00\x00", tables)
	}
	put := func(at int, v ...byte) func(b []byte) []byte {
		return func(b []byte) []byte { copy(b[at:], v); return b }
	}
	none := func([]byte) []byte { return nil }
	cff := func(table string) []byte {
		tables := tablesOf(regular)
		delete(tables, "glyf")
		delete(tables, "loca")
		tables["CFF "] = []byte(table)
		return fontOf("OTTO", tables)
	}
	const goodCFF = "\x01\x00\x04\x01" + "\x00\x01\x01\x01\x05Test" + "\x00\x01\x01\x01\x03\x8b\x0f" + "\x00\x00" + "\x00\x02\x01\x01\x02\x04abc"
	collection := func() []byte {
		b := []byte("ttcf\x00\x01\x00\x00\x00\x00\x00\x01\x00\x00\x00\x10")
		f := bytes.Clone(regular)
		for i := range int(binary.BigEndian.Uint16(f[4:])) {
			e := f[12+16*i+8:]
			binary.BigEndian.PutUint32(e, binary.BigEndian.Uint32(e)+16)
		}
		return append(b, f...)
	}

	for name, data := range map[string][]byte{
		"TrueType":        regular,
		"put together":    with("OS/2", none),
		"OpenType":        cff(goodCFF),
		"packed":          woffOf(tablesOf(regular), "", 0),
		"a collection":    collection(),
		"Apple's":         append([]byte("true"), regular[4:]...),
		"no width at all": with("hhea", put(34, 0, 1)),
	} {
		if err := checkFont(data); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	bad := map[string][]byte{
		"nothing":                             nil,
		"noise":                               []byte(junk(5000)),
		"the right start, then noise":         []byte("\x00\x01\x00\x00" + junk(5000)),
		"only the start":                      []byte("OTTO"),
		"half a font":                         regular[:len(regular)/2],
		"an old PostScript font":              []byte("%!PS-AdobeFont-1.0: Test"),
		"no tables":                           fontOf("\x00\x01\x00\x00", nil),
		"no head":                             with("head", none),
		"a wrong head":                        with("head", put(12, 1, 2, 3, 4)),
		"letters of no size":                  with("head", put(18, 0, 0)),
		"no letters":                          with("maxp", put(4, 0, 0)),
		"more letters than there are":         with("maxp", put(4, 0xFF, 0xFF)),
		"no list of characters":               with("cmap", none),
		"a list of characters that runs out":  with("cmap", put(8, 0, 0xFF, 0xFF, 0xFF)),
		"more widths than letters":            with("hhea", put(34, 0xFF, 0xFF)),
		"no widths":                           with("hmtx", func(b []byte) []byte { return b[:4] }),
		"no drawings of the letters":          with("glyf", none),
		"letters that begin after their end":  with("loca", func(b []byte) []byte { copy(b[len(b)/8*4:], "\x00\x00\x00\x00"); return b }),
		"letters behind the end of the table": with("glyf", func(b []byte) []byte { return b[:100] }),
		"OpenType that is noise":              cff(junk(500)),
		"OpenType that runs out":              cff(goodCFF[:len(goodCFF)-2]),
		"packed, larger than it says":         woffOf(tablesOf(regular), "name", -100),
		"packed, smaller than it says":        woffOf(tablesOf(regular), "name", 100),
		"packed, cut in half":                 woffOf(tablesOf(regular), "", 0)[:20000],
		"packed for new programs, and noise":  []byte("wOF2\x00\x01\x00\x00" + junk(5000)),
		"a collection of nothing":             []byte("ttcf\x00\x01\x00\x00\x00\x00\x00\x00"),
		"a collection of noise":               []byte("ttcf\x00\x01\x00\x00\x00\x00\x00\x01\x00\x00\x00\x10" + junk(5000)),
	}
	twice := fontOf("\x00\x01\x00\x00", tablesOf(regular))
	copy(twice[12+16:], twice[12:12+4]) // the second table has the name of the first
	bad["two tables with one name"] = twice
	for name, data := range bad {
		if err := checkFont(data); err == nil {
			t.Errorf("%s: it was taken for a font", name)
		}
	}

	// What a small file says about its size is not believed.
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	err := checkFont(woffOf(tablesOf(regular), "", 1<<30))
	runtime.ReadMemStats(&after)
	if mb := (after.TotalAlloc - before.TotalAlloc) >> 20; err == nil || mb > 50 {
		t.Errorf("a font that says it has gigabytes: %v, after %d MB", err, mb)
	}

	// In a book: the good one stays as it is, the bad one is left out.
	const css = `@font-face { font-family: F; src: url(good.ttf) } @font-face { font-family: G; src: url(bad.ttf) }`
	b, pkg := finish(t, bookOf(t, opfOf("", pageItem+`<item id="s" href="s.css" media-type="text/css"/>`+
		`<item id="g" href="good.ttf" media-type="application/vnd.ms-opentype"/><item id="b" href="bad.ttf" media-type="application/x-font-ttf"/>`, pageRef),
		map[string]string{"c.xhtml": onePage, "s.css": css, "good.ttf": string(regular), "bad.ttf": string(bad["half a font"])}), true)
	if !bytes.Equal(b.Files.Get("good.ttf"), regular) || pkg.ItemByPath("good.ttf") == nil {
		t.Error("the good font is gone, or has changed")
	}
	if b.Files.Has("bad.ttf") || pkg.ItemByPath("bad.ttf") != nil {
		t.Error("the bad font is still there")
	}
}

// TestPicturesInTheReadingOrder: some books have pictures where others have
// chapters. Each gets a page, whatever its name is.
func TestPicturesInTheReadingOrder(t *testing.T) {
	names := []string{"img/a#b.png", "img/a?b.png", "img/a%41.png", "img/a:b.png", "img/c:1/x.png", "img/ü &amp; b.png", "im:g.png"}
	items, refs, files := "", "", map[string]string{}
	for i, name := range names {
		name = strings.ReplaceAll(name, "&amp;", "&")
		var segments []string
		for _, s := range strings.Split(name, "/") {
			segments = append(segments, strings.ReplaceAll(url.PathEscape(s), ":", "%3A"))
		}
		items += `<item id="i` + itoa(i) + `" href="` + strings.Join(segments, "/") + `" media-type="image/png"/>`
		refs += `<itemref idref="i` + itoa(i) + `"/>`
		files[name] = pngOf(t, 3+i, 4)
	}
	b, pkg := finish(t, bookOf(t, opfOf("", items, refs), files), true)
	spine := pkg.SpineItems()
	if len(spine) != len(names) {
		t.Fatalf("%d pages for %d pictures", len(spine), len(names))
	}
	for i, it := range spine {
		d := b.Docs[it.Path]
		if d == nil || len(d.Images) != 1 {
			t.Errorf("%s: the page %s has no picture: %+v", names[i], it.Path, d)
			continue
		}
		if m, _, err := image.Decode(bytes.NewReader(b.Files.Get(d.Images[0]))); err != nil || m.Bounds().Dx() != 3+i {
			t.Errorf("%s: the page shows %s (%v)", names[i], d.Images[0], err)
		}
	}
}
