package epub

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/model"
)

// within runs f and fails the test if it does not finish in the given time.
func within(t *testing.T, limit time.Duration, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
	case <-time.After(limit):
		t.Fatalf("still working after %v", limit)
	}
}

// chapterOf fills a chapter up to the size limit with s.
func chapterOf(s string) string {
	const wrap = "<html><head></head><body></body></html>"
	return "<html><head></head><body>" + strings.Repeat(s, (XHTMLRejectBytes-len(wrap))/len(s)) + "</body></html>"
}

func numbered(n int, format string) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, format, i)
	}
	return b.String()
}

// Chapters made to keep the parser busy, or to run it out of memory, are
// refused or converted in a few seconds: a book from the internet must not
// be able to stop the program.
func TestHostileChapters(t *testing.T) {
	for _, c := range []struct {
		name, chapter string
		code          string // expected rejection, "" for none
	}{
		{"endless loop in a table", "<table><tbody><svg><td><desc><select></select></tbody>", ""},
		{"nested blocks", chapterOf("<div>"), "EPUB-014"},
		{"nested lists", chapterOf("<ul><li>"), "EPUB-014"},
		{"nested SVG groups", "<body><svg>" + strings.Repeat("<g>", 2_700_000), "EPUB-014"},
		{"nested unknown elements", chapterOf("<x>"), "EPUB-014"},
		{"nested fonts, all different", "<body>" + numbered(500_000, "<b x=%d>"), "EPUB-014"},
		{"fonts reopened in every paragraph", "<body><p>" + numbered(400, "<b x=%d>") + "</p>" + strings.Repeat("<p>x</p>", 800_000), "EPUB-015"},
		{"text in many pieces", chapterOf("a</x>"), ""},
		{"text in many pieces in a table", "<table>" + strings.Repeat("a</x>", 1_500_000), ""},
		{"links in links", chapterOf("<a href=x><p>"), "EPUB-015"},
		{"tables in tables", chapterOf("<table><td>"), "EPUB-014"},
		{"a long attribute checked again and again", `<math><annotation-xml encoding="` + strings.Repeat("a", 4_000_000) + `">` + strings.Repeat("<mi/>", 200_000), ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			within(t, 20*time.Second, func() {
				start := time.Now()
				_, _, err := SanitizeDoc("ch1.xhtml", []byte(c.chapter), nil)
				t.Logf("%.1f MB in %v: %v", float64(len(c.chapter))/(1<<20), time.Since(start).Round(time.Millisecond), err)
				var rej *model.Reject
				switch {
				case err != nil && !errors.As(err, &rej):
					t.Errorf("not a message for the user: %v", err)
				case c.code == "" && err != nil:
					t.Errorf("refused: %v", err)
				case c.code != "" && (err == nil || rej.Code != c.code):
					t.Errorf("got %v, want %s", err, c.code)
				}
			})
		})
	}
}
