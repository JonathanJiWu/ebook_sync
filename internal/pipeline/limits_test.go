package pipeline

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/model"
	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
)

// chaptersOf is an EPUB with the given chapters and nothing else.
func chaptersOf(chapters []string) []byte {
	files := map[string][]byte{}
	var items, refs strings.Builder
	for i, c := range chapters {
		files[fmt.Sprintf("OEBPS/x%d.xhtml", i)] = []byte(`<html xmlns="http://www.w3.org/1999/xhtml"><head><title>x</title></head><body>` + c + `</body></html>`)
		fmt.Fprintf(&items, `<item id="x%d" href="x%d.xhtml" media-type="application/xhtml+xml"/>`, i, i)
		fmt.Fprintf(&refs, `<itemref idref="x%d"/>`, i)
	}
	return archive(items.String(), refs.String(), files, zip.Deflate)
}

func archive(items, refs string, files map[string][]byte, method uint16) []byte {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	put := func(name string, data []byte, method uint16) {
		w, _ := z.CreateHeader(&zip.FileHeader{Name: name, Method: method})
		w.Write(data)
	}
	put("mimetype", []byte("application/epub+zip"), zip.Store)
	put("META-INF/container.xml", []byte(`<?xml version="1.0"?><container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="OEBPS/c.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`), zip.Deflate)
	put("OEBPS/c.opf", []byte(`<?xml version="1.0"?><package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="u"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>Big</dc:title><dc:creator>Ada</dc:creator><dc:language>en</dc:language><dc:identifier id="u">x</dc:identifier></metadata><manifest>`+items+`</manifest><spine>`+refs+`</spine></package>`), zip.Deflate)
	for name, data := range files {
		put(name, data, method)
	}
	z.Close()
	return b.Bytes()
}

// pictures is an EPUB with n pages, each with a picture of 5 MB.
func pictures(n int) []byte {
	var small bytes.Buffer
	jpeg.Encode(&small, image.NewRGBA(image.Rect(0, 0, 800, 1000)), nil)
	files := map[string][]byte{}
	var items, refs strings.Builder
	for i := range n {
		// Data after the end of the picture is ignored, and does not pack.
		noise := make([]byte, 5<<20)
		rand.New(rand.NewSource(int64(i))).Read(noise)
		files[fmt.Sprintf("OEBPS/p%d.jpg", i)] = append(bytes.Clone(small.Bytes()), noise...)
		files[fmt.Sprintf("OEBPS/x%d.xhtml", i)] = []byte(fmt.Sprintf(`<html xmlns="http://www.w3.org/1999/xhtml"><head><title>x</title></head><body><p>Page %d.</p><p><img src="p%d.jpg" alt=""/></p></body></html>`, i, i))
		fmt.Fprintf(&items, `<item id="x%d" href="x%d.xhtml" media-type="application/xhtml+xml"/><item id="p%d" href="p%d.jpg" media-type="image/jpeg"/>`, i, i, i, i)
		fmt.Fprintf(&refs, `<itemref idref="x%d"/>`, i)
	}
	return archive(items.String(), refs.String(), files, zip.Deflate)
}

// ebook_sync also runs on small home servers. A book may not take more memory
// than a few times its own size, and a small file must not grow into gigabytes.
func TestMemory(t *testing.T) {
	if testbooks.RaceDetector {
		t.Skip("the race detector is too slow for the time limits")
	}
	repeat := func(n int, chapter string) (list []string) {
		for range n {
			list = append(list, chapter)
		}
		return list
	}
	for _, c := range []struct {
		name   string
		data   []byte
		limit  int    // MB
		code   string // the expected refusal, or
		format string // the format the book comes out in
	}{
		{"40 MB of pictures", pictures(8), 110, "", model.FormatKEPUB},
		{"a chapter of 300,000 sentences", chaptersOf(repeat(1, "<p>"+strings.Repeat("A. ", 300000)+"</p>")), 200, "", model.FormatEPUB},
		{"a hundred chapters of 100,000 sentences", chaptersOf(repeat(100, "<p>"+strings.Repeat("A. ", 100000)+"</p>")), 400, "", model.FormatEPUB},
		{"200 MB of chapters in a small file", chaptersOf(repeat(210, "<p>"+strings.Repeat("abcdefgh ", 110000)+"</p>")), 50, "ZIP-008", ""},
		{"140 MB of chapters", archive(`<item id="x" href="x.xhtml" media-type="application/xhtml+xml"/>`, `<itemref idref="x"/>`, func() map[string][]byte {
			files := map[string][]byte{"OEBPS/x.xhtml": []byte("<html><body><p>x</p></body></html>")}
			for i := range 140 {
				files[fmt.Sprintf("OEBPS/z%d.html", i)] = bytes.Repeat([]byte("word "), 1<<20/5)
			}
			return files
		}(), zip.Store), 160, "EPUB-027", ""},
		{"900 MB of nothing in a small file", archive(`<item id="x" href="x.xhtml" media-type="application/xhtml+xml"/>`, `<itemref idref="x"/>`, func() map[string][]byte {
			files := map[string][]byte{"OEBPS/x.xhtml": []byte("<html><body><p>x</p></body></html>")}
			for i := range 900 {
				files[fmt.Sprintf("OEBPS/z%d.bin", i)] = make([]byte, 1<<20)
			}
			return files
		}(), zip.Deflate), 50, "ZIP-008", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			testbooks.Within(t, 40*time.Second, func() {
				var err error
				var a *Artifact
				start := time.Now()
				mb := testbooks.PeakMB(func() {
					var r *Result
					if r, err = Analyze(c.data, "big.epub", Options{}); err == nil {
						a, err = r.Build(bookID, false)
					}
				})
				t.Logf("%d KB: %d MB of memory, %v: %v", len(c.data)>>10, mb, time.Since(start).Round(time.Millisecond), err)
				if mb > c.limit {
					t.Errorf("used %d MB, want at most %d", mb, c.limit)
				}
				var rej *model.Reject
				switch {
				case c.code != "" && (!errors.As(err, &rej) || rej.Code != c.code):
					t.Errorf("got %v, want %s", err, c.code)
				case c.code == "" && err != nil:
					t.Errorf("refused: %v", err)
				case c.code == "" && a.Format != c.format:
					t.Errorf("came out as %s, want %s", a.Format, c.format)
				}
			})
		})
	}
}

// When the finished book fails its last check, the user has to read why.
func TestFinalCheckSaysWhy(t *testing.T) {
	r, err := Analyze(chaptersOf([]string{"<p>" + strings.Repeat("abcdefgh ", 110000) + "</p>"}), "x.epub", Options{})
	if err != nil {
		t.Fatal(err)
	}
	// 1 MB of one letter: the archive packs it more than 100:1.
	r.Book.Files.Put("OEBPS/x0.xhtml", append([]byte("<html><body><p>"), append(bytes.Repeat([]byte("a"), 2<<20), "</p></body></html>"...)...))
	_, err = r.Build(bookID, true)
	var rej *model.Reject
	if !errors.As(err, &rej) || rej.Code != "PKG-002" || !strings.Contains(rej.Message, "zip bomb") {
		t.Fatalf("got %v", err)
	}
}
