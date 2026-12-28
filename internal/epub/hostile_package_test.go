package epub

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/model"
	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
)

// opfOf builds a package document around a manifest and a spine.
func opfOf(metadata, manifest, spine string) string {
	return `<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="uid"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/">` +
		`<dc:identifier id="uid">x</dc:identifier><dc:title>T</dc:title>` + metadata + `</metadata><manifest>` + manifest + `</manifest><spine>` + spine + `</spine></package>`
}

// bookOf zips a book whose package document is opf.
func bookOf(t *testing.T, opf string, files map[string]string) []byte {
	t.Helper()
	all := map[string][]byte{"META-INF/container.xml": containerXML("content.opf"), "content.opf": []byte(opf)}
	for name, s := range files {
		all[name] = []byte(s)
	}
	data, err := WriteZip(all)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// repeat joins n strings made by f.
func repeat(n int, f func(i int) string) string {
	var b strings.Builder
	for i := range n {
		b.WriteString(f(i))
	}
	return b.String()
}

// A package document, table of contents, encryption list or image is only as
// good as whoever made it: a few megabytes of it must not keep the program
// busy for minutes or take gigabytes of memory.
func TestHostilePackages(t *testing.T) {
	if testbooks.RaceDetector {
		t.Skip("it measures time, and the race detector slows it down ten times or more")
	}
	const page = `<html><body><p>x</p></body></html>`
	const chapter = `<item id="c" href="c.xhtml" media-type="application/xhtml+xml"/>`
	const ref = `<itemref idref="c"/>`
	r := rand.New(rand.NewPCG(1, 2))
	noise := func(int) string { return fmt.Sprintf(" %016x", r.Uint64()) }
	for name, c := range map[string]struct {
		opf   string
		files map[string]string
		code  string // the expected rejection, "" if the book is fine
	}{
		"one chapter, 15,000 times in the reading order": {
			opf:   opfOf("", chapter, strings.Repeat(ref, 15000)),
			files: map[string]string{"c.xhtml": `<html><body><p>` + repeat(12000, noise) + `</p></body></html>`},
		},
		"one image, 15,000 times in the reading order": {
			opf:   opfOf("", `<item id="i" href="i.png" media-type="image/png"/>`, strings.Repeat(`<itemref idref="i"/>`, 15000)),
			files: map[string]string{"i.png": "\x89PNG\r\n\x1a\nnot really"},
		},
		"one chapter, listed 15,000 times": {
			opf: opfOf("", repeat(15000, func(i int) string {
				return fmt.Sprintf(`<item id="c%d" href="c.xhtml" media-type="application/xhtml+xml"/>`, i)
			}), repeat(15000, func(i int) string { return fmt.Sprintf(`<itemref idref="c%d"/>`, i) })),
			files: map[string]string{"c.xhtml": `<html><body><p>` + repeat(12000, noise) + `</p></body></html>`},
		},
		"4,900 pictures as pages": {
			opf: opfOf("", repeat(4900, func(i int) string {
				return fmt.Sprintf(`<item id="p%d" href="p%d.png" media-type="image/png"/>`, i, i)
			}), repeat(4900, func(i int) string { return fmt.Sprintf(`<itemref idref="p%d"/>`, i) })),
			files: func() map[string]string {
				m := map[string]string{}
				for i := range 4900 {
					m[fmt.Sprintf("p%d.png", i)] = "\x89PNG\r\n\x1a\nnot really"
				}
				return m
			}(),
		},
		"300,000 files listed that are not there": {
			opf:   opfOf("", chapter+repeat(300000, func(i int) string { return fmt.Sprintf(`<item id="m%d" href="m%d"/>`, i, i) }), ref),
			files: map[string]string{"c.xhtml": page},
			code:  "EPUB-006",
		},
		"a reading order of 300,000 chapters": {
			opf:   opfOf("", chapter, repeat(300000, func(int) string { return fmt.Sprintf(`<itemref id="%08x" idref="c"/>`, r.Uint32()) })),
			files: map[string]string{"c.xhtml": page},
			code:  "EPUB-006",
		},
		"a title in 400,000 pieces": {
			opf:   opfOf("<dc:description>"+repeat(400000, func(int) string { return fmt.Sprintf("<![CDATA[%04x]]>", r.IntN(1<<16)) })+"</dc:description>", chapter, ref),
			files: map[string]string{"c.xhtml": page},
		},
		"50,000 authors with details": {
			opf: opfOf(repeat(50000, func(i int) string {
				return fmt.Sprintf(`<dc:creator id="a%d">A%d</dc:creator><meta refines="#a%d" property="role">aut</meta>`, i, i, i)
			}), chapter, ref),
			files: map[string]string{"c.xhtml": page},
		},
		"a table of contents of 60 MB": {
			opf:   opfOf("", chapter+`<item id="ncx" href="toc.ncx" media-type="application/x-dtbncx+xml"/>`, ref),
			files: map[string]string{"c.xhtml": page, "toc.ncx": `<ncx><navMap>` + repeat(2500000, func(i int) string { return fmt.Sprintf(`<navPoint id="%08x"/>`, r.Uint32()) }) + `</navMap></ncx>`},
		},
		"a list of contents 120 levels deep": {
			opf: opfOf("", chapter+`<item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/>`, ref),
			files: map[string]string{"c.xhtml": page, "nav.xhtml": `<html><body><nav>` + strings.Repeat(`<ol><li><a href="c.xhtml">x</a>`, 120) +
				`<ol>` + repeat(80000, func(int) string { return `<li><a href="c.xhtml">` + fmt.Sprintf("%04x", r.IntN(1<<16)) + `</a></li>` }) + `</ol>` + strings.Repeat(`</li></ol>`, 120) + `</nav></body></html>`},
		},
		"a drawing of 60 MB": {
			opf:   opfOf("", chapter+`<item id="s" href="s.svg" media-type="image/svg+xml"/>`, ref),
			files: map[string]string{"c.xhtml": page, "s.svg": `<svg xmlns="http://www.w3.org/2000/svg">` + repeat(3000000, func(i int) string { return fmt.Sprintf(`<g id="%08x"/>`, r.Uint32()) }) + `</svg>`},
		},
		"a drawing with 600,000 scripts": {
			opf:   opfOf("", chapter+`<item id="s" href="s.svg" media-type="image/svg+xml"/>`, ref),
			files: map[string]string{"c.xhtml": page, "s.svg": `<svg xmlns="http://www.w3.org/2000/svg">` + repeat(600000, func(i int) string { return fmt.Sprintf(`<script id="%08x"/>`, r.Uint32()) }) + `</svg>`},
		},
		"9,000 pictures that are not listed": {
			opf: opfOf("", chapter, ref),
			files: func() map[string]string {
				m := map[string]string{"c.xhtml": page}
				for i := range 9000 {
					m[fmt.Sprintf("%d.png", i)] = "\x89PNG\r\n\x1a\nnot really"
				}
				return m
			}(),
		},
		"9,000 fonts scrambled": {
			opf: opfOf("", chapter+repeat(9000, func(i int) string { return fmt.Sprintf(`<item id="f%d" href="f%d" media-type="font/otf"/>`, i, i) }), ref),
			files: map[string]string{"c.xhtml": page, "META-INF/encryption.xml": `<encryption>` + repeat(60000, func(i int) string {
				return fmt.Sprintf(`<EncryptedData><EncryptionMethod Algorithm="%s"/><CipherReference URI="f%d"/></EncryptedData>`, algIDPFObfuscation, i%9000)
			}) + `</encryption>`},
		},
		"8,000 leftovers from a Mac": {
			opf: opfOf("", chapter+repeat(8000, func(i int) string { return fmt.Sprintf(`<item id="j%d" href="__MACOSX/._%d"/>`, i, i) }), ref),
			files: func() map[string]string {
				m := map[string]string{"c.xhtml": page}
				for i := range 8000 {
					m[fmt.Sprintf("__MACOSX/._%d", i)] = "x"
				}
				return m
			}(),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			data := bookOf(t, c.opf, c.files)
			var rej *model.Reject
			code := ""
			testbooks.Within(t, 20*time.Second, func() {
				b, err := Open(data, DefaultLimits)
				if err == nil {
					err = b.Normalize()
				}
				var out []byte
				if err == nil {
					b.Pkg.ExtractMetadata()
					Fingerprint(b.SpineTexts())
					out, err = b.Package(PackageOptions{BookID: "x", KEPUB: true})
				}
				if err == nil {
					for _, f := range Lint(out, b.Pkg.Path) {
						t.Errorf("the finished book: %s %s", f.Code, f.Message)
					}
				}
				if err != nil && !errors.As(err, &rej) {
					t.Errorf("failed without a message for the user: %v", err)
				}
				if rej != nil {
					code = rej.Code
				}
			})
			if code != c.code {
				t.Errorf("rejected as %q, want %q", code, c.code)
			}
		})
	}
}
