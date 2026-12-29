package epub

import (
	"errors"
	"math/rand/v2"
	"strings"
	"testing"

	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/unicode"

	"github.com/JonathanJiWu/ebook_sync/internal/model"
)

// randomBytes are what an encrypted file looks like.
func randomBytes(seed uint64, n int) string {
	r := rand.New(rand.NewPCG(seed, 7))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return string(b)
}

// TestCopyProtection: a book with copy protection is refused, whichever kind
// it has. The message does not say how to get around it (plan, D5).
func TestCopyProtection(t *testing.T) {
	encrypted := func(uri, algorithm string) string {
		return `<encryption xmlns="urn:oasis:names:tc:opendocument:xmlns:container" xmlns:enc="http://www.w3.org/2001/04/xmlenc#"><enc:EncryptedData><enc:EncryptionMethod Algorithm="` + algorithm + `"/><enc:CipherData><enc:CipherReference URI="` + uri + `"/></enc:CipherData></enc:EncryptedData></encryption>`
	}
	const aes = "http://www.w3.org/2001/04/xmlenc#aes128-cbc"
	const list = "META-INF/encryption.xml"
	font := `<item id="f" href="f.ttf" media-type="font/ttf"/>`
	many := func(n int) map[string]string { // a book from the Kobo store
		files := map[string]string{}
		for i, name := range []string{"c.xhtml", "d.xhtml", "e.xhtml"} {
			files[name] = randomBytes(uint64(100*n+i), n)
		}
		return files
	}
	items := pageItem + `<item id="d" href="d.xhtml" media-type="application/xhtml+xml"/><item id="e" href="e.xhtml" media-type="application/xhtml+xml"/>`
	refs := pageRef + `<itemref idref="d"/><itemref idref="e"/>`
	for name, c := range map[string]struct {
		files map[string]string
		code  string
	}{
		"Adobe":                                {map[string]string{"META-INF/rights.xml": "<rights/>"}, "DRM-001"},
		"Readium":                              {map[string]string{"META-INF/license.lcpl": "{}"}, "DRM-002"},
		"Apple":                                {map[string]string{"META-INF/sinf.xml": "<sinf/>"}, "DRM-003"},
		"a damaged list of encrypted files":    {map[string]string{list: encrypted("c.xhtml", aes)[:200] + "<"}, "DRM-004"},
		"a list without its namespace":         {map[string]string{list: strings.Replace(encrypted("c.xhtml", aes), "xmlns:enc=", "x=", 1)}, "DRM-004"},
		"an encrypted chapter":                 {map[string]string{list: encrypted("c.xhtml", aes)}, "DRM-005"},
		"an encrypted font":                    {map[string]string{list: encrypted("f.ttf", aes), "f.ttf": "x"}, "DRM-005"},
		"a hidden font":                        {map[string]string{list: encrypted("f.ttf", algIDPFObfuscation), "f.ttf": "x"}, ""},
		"a list with nothing in it":            {map[string]string{list: `<encryption xmlns="urn:oasis:names:tc:opendocument:xmlns:container"/>`}, ""},
		"no protection":                        {nil, ""},
		"encrypted chapters":                   {many(6000), "DRM-006"},
		"encrypted chapters after a short one": {map[string]string{"c.xhtml": randomBytes(1, 48), "d.xhtml": randomBytes(2, 4000), "e.xhtml": randomBytes(3, 4000)}, "DRM-006"},
		"encrypted chapters after the cover":   {map[string]string{"c.xhtml": onePage, "d.xhtml": randomBytes(4, 4000), "e.xhtml": randomBytes(5, 4000)}, "DRM-006"},
	} {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{"c.xhtml": onePage, "d.xhtml": onePage, "e.xhtml": onePage}
			for n, d := range c.files {
				files[n] = d
			}
			_, err := Open(bookOf(t, opfOf("", items+font, refs), files), DefaultLimits)
			var rej *model.Reject
			if c.code == "" {
				if err != nil {
					t.Error(err)
				}
				return
			}
			if !errors.As(err, &rej) || rej.Code != c.code || rej.Reason != model.RejectDRM {
				t.Fatalf("%v, want %s", err, c.code)
			}
			if !strings.Contains(rej.Message, "copy-protected") || strings.Contains(rej.Message, "remove") || strings.Contains(rej.Message, "%") {
				t.Errorf("it says %q", rej.Message)
			}
		})
	}

	// Books from the Kobo store have no list of encrypted files.
	for _, n := range []int{300, 1000} {
		for seed := range 50 {
			files := map[string]string{"c.xhtml": randomBytes(uint64(seed), n)}
			if _, err := Open(bookOf(t, opfOf("", pageItem, pageRef), files), DefaultLimits); err == nil {
				t.Errorf("a chapter of %d encrypted bytes (%d) was accepted", n, seed)
			}
		}
	}
	// Other encodings, a damaged letter and pictures are no protection.
	page := `<html><head><title>T</title></head><body><p>` + strings.Repeat("吾輩は猫である。名前はまだ無い。", 100) + `</p></body></html>`
	with := func(b []byte, err error) string {
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for name, chapter := range map[string]string{
		"UTF-8":                page,
		"UTF-8 with a fault":   page[:300] + "\xe9" + page[300:],
		"UTF-16":               with(unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewEncoder().Bytes([]byte(page))),
		"UTF-16 the other way": with(unicode.UTF16(unicode.BigEndian, unicode.UseBOM).NewEncoder().Bytes([]byte(page))),
		"UTF-16 without mark":  with(unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM).NewEncoder().Bytes([]byte(page))),
		"Shift JIS":            with(japanese.ShiftJIS.NewEncoder().Bytes([]byte(page))),
		"ISO-2022-JP":          with(japanese.ISO2022JP.NewEncoder().Bytes([]byte(page))),
		"GB18030":              with(simplifiedchinese.GB18030.NewEncoder().Bytes([]byte(page))),
		"windows-1251":         with(charmap.Windows1251.NewEncoder().Bytes([]byte("<html><body><p>" + strings.Repeat("Все счастливые семьи. ", 100)))),
		"a picture":            pngOf(t, 40, 40),
	} {
		if _, err := Open(bookOf(t, opfOf("", pageItem, pageRef), map[string]string{"c.xhtml": chapter}), DefaultLimits); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
