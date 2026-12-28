package imaging

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"testing"

	xdraw "golang.org/x/image/draw"

	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
)

// The size of a picture is known even when this program cannot read the
// picture, because the reader on the Kobo may be able to.
func TestSizeOfPicturesWeCannotRead(t *testing.T) {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	big := b.Bytes()
	binary.BigEndian.PutUint32(big[16:], 40_000)
	binary.BigEndian.PutUint32(big[20:], 50_000)
	binary.BigEndian.PutUint32(big[29:], crc32.ChecksumIEEE(big[12:29]))
	badSum := bytes.Clone(big)
	badSum[29] ^= 1

	endless := bytes.Clone(big)
	copy(endless[16:], "\xff\xff\xff\xff\xff\xff\xff\xff")

	// An arithmetic-coded JPEG, which Go does not support: a comment, a
	// Huffman table, then the frame header.
	const start = "\xff\xd8\xff\xfe\x00\x05abc\xff\xc4\x00\x03\x00\xff\xff"
	arithmetic := start + "\xc9\x00\x0b\x08\xc3\x50\x9c\x40\x01\x01\x11\x00"

	for name, c := range map[string]struct {
		data   string
		w, h   int
		format string
	}{
		"PNG":                                {string(big), 40_000, 50_000, PNG},
		"PNG with a wrong checksum":          {string(badSum), 40_000, 50_000, PNG},
		"PNG of an impossible size":          {string(endless), math.MaxInt32, math.MaxInt32, PNG},
		"arithmetic JPEG":                    {arithmetic, 40_000, 50_000, JPEG},
		"JPEG that ends in the frame header": {start + "\xc9\x00\x0b\x08\xc3\x50", 0, 0, JPEG},
		"JPEG with a part that runs out":     {"\xff\xd8\xff\xfe\xff\xffabc", 0, 0, JPEG},
		"JPEG with a part of no length":      {"\xff\xd8\xff\xfe\x00\x00\xff\xfe\x00\x00", 0, 0, JPEG},
		"short PNG":                          {"\x89PNG\r\n\x1a\n\x00\x00", 0, 0, PNG},
	} {
		if w, h, f, _ := Config([]byte(c.data)); w != c.w || h != c.h || f != c.format {
			t.Errorf("%s: %d x %d, %q; want %d x %d, %q", name, w, h, f, c.w, c.h, c.format)
		}
	}
}

// scene is a picture with soft colors, hard edges and, if the kind of picture
// can have them, parts to see through.
func scene(dst draw.Image) {
	b := dst.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			c := color.NRGBA{uint8(255 * (x - b.Min.X) / b.Dx()), uint8(255 * (y - b.Min.Y) / b.Dy()), uint8(x * y / 40), 255}
			switch {
			case (x/9+y/14)%5 == 0:
				c = color.NRGBA{255, 255, 255, 255}
			case (x/13)%7 == 0:
				c = color.NRGBA{10, 0, 30, 90}
			case (y/11)%6 == 0:
				c.A = 0
			}
			dst.Set(x, y, c)
		}
	}
}

// TestFit: pictures are made smaller the way golang.org/x/image/draw does it.
func TestFit(t *testing.T) {
	r := image.Rect(5, 3, 405, 283) // pictures need not begin at 0, 0
	rgba, nrgba, deep, gray := image.NewRGBA(r), image.NewNRGBA(r), image.NewNRGBA64(r), image.NewGray(r)
	cmyk, paletted := image.NewCMYK(r), image.NewPaletted(r, color.Palette{color.White, color.Black, color.RGBA{200, 30, 30, 255}, color.Transparent})
	for _, m := range []draw.Image{rgba, nrgba, deep, gray, cmyk, paletted} {
		scene(m)
	}
	photo := image.NewYCbCr(r, image.YCbCrSubsampleRatio420)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			c := rgba.RGBAAt(x, y)
			yy, cb, cr := color.RGBToYCbCr(c.R, c.G, c.B)
			photo.Y[photo.YOffset(x, y)], photo.Cb[photo.COffset(x, y)], photo.Cr[photo.COffset(x, y)] = yy, cb, cr
		}
	}
	all := sha256.New()
	for _, m := range []image.Image{rgba, nrgba, deep, gray, cmyk, paletted, photo} {
		for _, box := range [][2]int{{399, 9999}, {263, 263}, {120, 90}, {31, 300}, {1, 1}, {9999, 2}} {
			got := Fit(m, box[0], box[1])
			b := got.Bounds()
			want := image.NewRGBA(b)
			xdraw.CatmullRom.Scale(want, b, m, m.Bounds(), draw.Src, nil)
			name := fmt.Sprintf("%T into %d x %d", m, box[0], box[1])
			if b.Min != (image.Point{}) || b.Dx() > box[0] || b.Dy() > box[1] || (b.Dx() != box[0] && b.Dy() != box[1]) {
				t.Errorf("%s: %v", name, b)
			}
			all.Write(got.(*image.RGBA).Pix)
			worst := 0
			for y := 0; y < b.Dy(); y++ {
				for x := 0; x < b.Dx(); x++ {
					g, w := color.RGBAModel.Convert(got.At(x, y)).(color.RGBA), want.RGBAAt(x, y)
					for _, d := range []int{int(g.R) - int(w.R), int(g.G) - int(w.G), int(g.B) - int(w.B), int(g.A) - int(w.A)} {
						worst = max(worst, d, -d)
					}
				}
			}
			if worst > 2 {
				t.Errorf("%s: a color is off by %d", name, worst)
			}
		}
	}
	// The same on every kind of computer, so that a book gives the same file.
	if sum := fmt.Sprintf("%x", all.Sum(nil)); sum != "9e55406e1074c721e895e53bfa8aa3cc815027aaf16c37e777fed2572e9ed1e0" {
		t.Errorf("the pictures came out differently: %s", sum)
	}
	if m := Fit(rgba, 400, 280); m != image.Image(rgba) {
		t.Error("a picture that fits was changed")
	}
}

// TestFitMemory: a large photo in a book took half a gigabyte while it was made
// smaller, more than a small server has.
func TestFitMemory(t *testing.T) {
	photo := image.NewYCbCr(image.Rect(0, 0, 8000, 5000), image.YCbCrSubsampleRatio420)
	var small image.Image
	mb := testbooks.PeakMB(func() { small = Fit(photo, 3200, 3200) })
	if small.Bounds().Dx() != 3200 || mb > 60 {
		t.Errorf("%v took %d MB", small.Bounds(), mb)
	}
}
