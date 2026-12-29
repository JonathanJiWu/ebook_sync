// Package cover normalizes book covers, draws covers for books that have none
// and resizes covers for the reader's requests.
package cover

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/color"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
	"golang.org/x/text/unicode/norm"

	"github.com/JonathanJiWu/ebook_sync/internal/imaging"
)

// Maximum stored cover size (Kobo Libra 2 screen).
const (
	MaxWidth  = 1264
	MaxHeight = 1680
)

// Image is a normalized cover.
type Image struct {
	JPEG      []byte
	SHA256    string
	Width     int
	Height    int
	Generated bool
}

// Normalize converts a cover image to a JPEG no larger than the screen.
func Normalize(data []byte) (*Image, error) {
	img, _, err := imaging.Decode(data)
	if err != nil {
		return nil, err
	}
	img = imaging.Fit(img, MaxWidth, MaxHeight)
	out, err := imaging.EncodeJPEG(img, 85)
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	return &Image{JPEG: out, SHA256: sum(out), Width: b.Dx(), Height: b.Dy()}, nil
}

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

var (
	fontsOnce sync.Once
	boldFace  *opentype.Font
	regFace   *opentype.Font
)

func loadFonts() {
	fontsOnce.Do(func() {
		boldFace, _ = opentype.Parse(gobold.TTF)
		regFace, _ = opentype.Parse(goregular.TTF)
	})
}

// Generate draws a plain typographic cover from the title and author, as far
// as they are in Latin, Greek or Cyrillic letters.
func Generate(title, author string) (*Image, error) {
	loadFonts()
	const w, h = MaxWidth, MaxHeight
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	// A muted background whose shade depends on the title, so covers differ.
	hs := sha1.Sum([]byte(title + "\x00" + author))
	shade := uint8(70 + int(hs[0])%60)
	bg := color.RGBA{shade, shade, shade, 255}
	draw.Draw(img, img.Bounds(), &image.Uniform{C: bg}, image.Point{}, draw.Src)
	// A light panel for the text.
	panel := image.Rect(80, 220, w-80, h-220)
	draw.Draw(img, panel, &image.Uniform{C: color.RGBA{245, 245, 240, 255}}, image.Point{}, draw.Src)
	inner := panel.Inset(70)
	y := inner.Min.Y
	titleFace, err := opentype.NewFace(boldFace, &opentype.FaceOptions{Size: 96, DPI: 72, Hinting: font.HintingFull})
	if err != nil {
		return nil, err
	}
	defer titleFace.Close()
	size := 96.0
	title, author = inFont(boldFace, title), inFont(regFace, author)
	lines := wrap(titleFace, title, inner.Dx())
	for len(lines) > 6 && size > 40 {
		size -= 8
		titleFace.Close()
		titleFace, _ = opentype.NewFace(boldFace, &opentype.FaceOptions{Size: size, DPI: 72, Hinting: font.HintingFull})
		lines = wrap(titleFace, title, inner.Dx())
	}
	if len(lines) > 8 {
		lines = append(lines[:7], lines[7]+"…")
	}
	y = drawLines(img, titleFace, lines, inner, y, color.Black, size*1.2)
	authorFace, err := opentype.NewFace(regFace, &opentype.FaceOptions{Size: 56, DPI: 72, Hinting: font.HintingFull})
	if err != nil {
		return nil, err
	}
	defer authorFace.Close()
	alines := wrap(authorFace, author, inner.Dx())
	if len(alines) > 3 {
		alines = alines[:3]
	}
	ay := inner.Max.Y - int(float64(len(alines))*56*1.25)
	if ay < y+40 {
		ay = y + 40
	}
	drawLines(img, authorFace, alines, inner, ay, color.RGBA{60, 60, 60, 255}, 56*1.25)
	out, err := imaging.EncodeJPEG(img, 85)
	if err != nil {
		return nil, err
	}
	return &Image{JPEG: out, SHA256: sum(out), Width: w, Height: h, Generated: true}, nil
}

// inFont leaves out the letters that a font does not have: it would draw a box
// in the place of each. A letter with a mark is better without it than not
// there. If more is lost than left, the text is in another script: then all of
// it goes.
func inFont(f *opentype.Font, text string) string {
	has := func(r rune) bool {
		i, err := f.GlyphIndex(nil, r)
		return err == nil && i != 0
	}
	lost := 0
	text = strings.Map(func(r rune) rune {
		if has(r) || unicode.IsSpace(r) {
			return r
		}
		if letter, _ := utf8.DecodeRuneInString(norm.NFD.String(string(r))); has(letter) {
			return letter
		}
		lost++
		return -1
	}, text)
	text = strings.Join(strings.Fields(text), " ")
	if lost > utf8.RuneCountInString(text) {
		return ""
	}
	return text
}

func wrap(face font.Face, text string, width int) []string {
	var lines []string
	cur := ""
	for _, word := range strings.Fields(text) {
		try := word
		if cur != "" {
			try = cur + " " + word
		}
		if font.MeasureString(face, try).Ceil() <= width || cur == "" {
			cur = try
			continue
		}
		lines = append(lines, cur)
		cur = word
	}
	if cur != "" {
		lines = append(lines, cur)
	}
	// Hard-break words wider than the panel.
	var out []string
	for _, l := range lines {
		for font.MeasureString(face, l).Ceil() > width && len([]rune(l)) > 1 {
			r := []rune(l)
			n := len(r) - 1
			for n > 1 && font.MeasureString(face, string(r[:n])).Ceil() > width {
				n--
			}
			out = append(out, string(r[:n]))
			l = string(r[n:])
		}
		out = append(out, l)
	}
	return out
}

func drawLines(img *image.RGBA, face font.Face, lines []string, box image.Rectangle, y int, c color.Color, lineHeight float64) int {
	d := &font.Drawer{Dst: img, Src: image.NewUniform(c), Face: face}
	for _, l := range lines {
		y += int(lineHeight)
		wid := font.MeasureString(face, l).Ceil()
		x := box.Min.X + (box.Dx()-wid)/2
		d.Dot = fixed.P(x, y)
		d.DrawString(l)
	}
	return y
}

// Resize scales a stored cover for a device request (fits within w x h).
func Resize(jpegData []byte, w, h int) ([]byte, error) {
	if w <= 0 && h <= 0 {
		return jpegData, nil
	}
	img, _, err := imaging.Decode(jpegData)
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	if w <= 0 {
		w = b.Dx() * h / max(1, b.Dy())
	}
	if h <= 0 {
		h = b.Dy() * w / max(1, b.Dx())
	}
	if w >= b.Dx() && h >= b.Dy() {
		return jpegData, nil
	}
	return imaging.EncodeJPEG(imaging.Fit(img, max(1, w), max(1, h)), 80)
}
