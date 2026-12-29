package cover

import (
	"bytes"
	"image"
	"image/jpeg"
	"strings"
	"testing"
)

// darkIn counts the dark dots of a drawn cover: those of its letters, inside
// the light panel, and outside of it.
func darkIn(t *testing.T, title, author string) (inside, outside int) {
	t.Helper()
	c, err := Generate(title, author)
	if err != nil {
		t.Fatal(err)
	}
	img, err := jpeg.Decode(bytes.NewReader(c.JPEG))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b != image.Rect(0, 0, MaxWidth, MaxHeight) || c.Width != MaxWidth || c.Height != MaxHeight || !c.Generated {
		t.Fatalf("%v, %+v", b, c.Width)
	}
	panel := image.Rect(80, 220, MaxWidth-80, MaxHeight-220).Inset(8) // away from the edge, which JPEG blurs
	for y := range MaxHeight {
		for x := range MaxWidth {
			switch r, _, _, _ := img.At(x, y).RGBA(); {
			case image.Pt(x, y).In(panel):
				if r < 0x9000 {
					inside++
				}
			case r < 0x3000: // the background is lighter
				outside++
			}
		}
	}
	return inside, outside
}

// TestDrawnCover: a cover is drawn for a book without one. The fonts for it
// know Latin, Greek and Cyrillic letters. In place of others they have a box,
// and a title made of boxes looks like a fault.
func TestDrawnCover(t *testing.T) {
	for _, title := range []string{"The Lighthouse Keeper", "Ο φαροφύλακας", "Смотритель маяка", strings.Repeat("A long title about a lighthouse ", 16), strings.Repeat("W", 500)} {
		if in, out := darkIn(t, title, "Ada Writer"); in == 0 || out > 0 {
			t.Errorf("%.40q: %d dark dots on the panel, %d outside", title, in, out)
		}
	}
	for title, author := range map[string]string{"红楼梦": "曹雪芹", "銀河鉄道の夜 2": "宮沢賢治", "홍길동전": "허균", "ألف ليلة وليلة": "مجهول", "מגילת רות": "שמואל", "गोदान": "प्रेमचंद"} {
		if in, _ := darkIn(t, title, author); in != 0 {
			t.Errorf("%s: %d dark dots", title, in)
		}
	}
	loadFonts()
	for in, want := range map[string]string{
		"Café — “naïve”":      "Café — “naïve”",
		"Ngữ pháp tiếng Việt": "Ngu pháp tieng Viet",
		"Happy 🎉 Days":        "Happy Days",
		"東京 Tokyo Guide":      "Tokyo Guide",
		"銀河鉄道の夜 2":            "",
		"  ":                  "",
	} {
		if got := inFont(boldFace, in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
