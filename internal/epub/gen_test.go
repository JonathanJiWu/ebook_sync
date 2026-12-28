package epub

import (
	"strings"
	"testing"

	"github.com/JonathanJiWu/ebook_sync/internal/model"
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

// What is written here has to be a valid EPUB 3.
func TestGeneratedPackage(t *testing.T) {
	files := Generate(GenBook{Title: "Alice", Identifiers: map[string]string{"ISBN": "9780141439761", "MOBI-ASIN": "B00ABCDEFG"},
		Chapters: []GenChapter{{Body: "<p>Night.</p>"}, {Page: []byte(`<html><body><svg xmlns="http://www.w3.org/2000/svg"/></body></html>`)}}})
	opf := string(files.Get("OEBPS/content.opf"))
	if strings.Contains(opf, " opf:") {
		t.Errorf("it has attributes of EPUB 2: %s", opf)
	}
	for id, want := range map[string]string{"ch001": "", "ch002": ` properties="svg"`} {
		if item := `<item id="` + id + `" href="text/` + id + `.xhtml" media-type="application/xhtml+xml"` + want + `/>`; !strings.Contains(opf, item) {
			t.Errorf("%s is missing in %s", item, opf)
		}
	}
	p, _, err := FindPackage(files)
	if err != nil {
		t.Fatal(err)
	}
	if ids := p.ExtractMetadata().Identifiers; len(ids) != 3 || ids[1].Scheme != "isbn" || ids[2] != (model.EmbeddedID{Scheme: "mobi_asin", Value: "B00ABCDEFG"}) {
		t.Errorf("the identifiers are read as %v", ids)
	}
}
