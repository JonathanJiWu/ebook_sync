package imaging

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/png"
	"math"
	"testing"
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
