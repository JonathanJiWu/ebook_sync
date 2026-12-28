package epub

import (
	"strings"
	"testing"
)

// The title and the language of a book are written into every page. Other
// formats say what they like there, so neither may make the book grow.
func TestGeneratedPagesStaySmall(t *testing.T) {
	long := strings.Repeat("ab ", 5000)
	b := GenBook{Title: long, Language: "en" + strings.Repeat("-abcdefgh", 1000)}
	for range 20 {
		b.Chapters = append(b.Chapters, GenChapter{Body: "<p>Night.</p>"}, GenChapter{Title: long, Body: "<p>Night.</p>"})
	}
	files := Generate(b)
	for _, name := range files.Order {
		if n := len(files.Get(name)); strings.HasPrefix(name, "OEBPS/text/") && n > 1500 || n > 80000 {
			t.Errorf("%s has %d bytes", name, n)
		}
	}
	if opf := string(files.Get("OEBPS/content.opf")); !strings.Contains(opf, "<dc:title>"+long) {
		t.Error("the book's own title was cut")
	}
	if page := string(Generate(GenBook{Title: "T", Language: "pt-BR", Chapters: b.Chapters[:1]}).Get("OEBPS/text/ch001.xhtml")); !strings.Contains(page, `<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops" lang="pt-BR" xml:lang="pt-BR">`) {
		t.Errorf("the language is missing: %s", page)
	}
}
