package epub

import (
	"archive/zip"
	"bytes"
	"testing"

	"github.com/JonathanJiWu/ebook_sync/internal/model"
)

// TestZipSizesThatLie: a file inside a book can claim to be of any size, also
// of one that makes the sum of all sizes start again at zero.
func TestZipSizesThatLie(t *testing.T) {
	for name, size := range map[string]uint64{
		"the largest number":         1<<64 - 1,
		"back to zero":               1<<64 - 11, // "mimetype" has 11 bytes here
		"half of the largest number": 1 << 63,
		"one byte over the limit":    uint64(DefaultLimits.MaxTotalUncompressed) - 11 + 1,
	} {
		var b bytes.Buffer
		w := zip.NewWriter(&b)
		add := func(h *zip.FileHeader, data []byte) {
			f, err := w.CreateRaw(h)
			if err == nil {
				_, err = f.Write(data)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		add(&zip.FileHeader{Name: "mimetype", CompressedSize64: 11, UncompressedSize64: 11}, []byte("hello world"))
		add(&zip.FileHeader{Name: "OEBPS/ch1.xhtml", Method: zip.Deflate, CompressedSize64: 2, UncompressedSize64: size}, []byte{3, 0})
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		func() {
			defer func() {
				if p := recover(); p != nil {
					t.Errorf("%s: %v", name, p)
				}
			}()
			_, err := ReadZip(b.Bytes(), DefaultLimits)
			if rej, ok := err.(*model.Reject); !ok || rej.Code != "ZIP-003" {
				t.Errorf("%s: %v", name, err)
			}
		}()
	}
}
