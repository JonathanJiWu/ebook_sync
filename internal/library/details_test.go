package library

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/JonathanJiWu/ebook_sync/internal/model"
	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
)

// Names of files and what a book says about itself can hold anything. The
// record follows the revision format all the same.
func TestOddDetailsAreRecorded(t *testing.T) {
	l, _ := newTestLib(t)
	long := strings.Repeat("ab ", 1300)
	for i, name := range []string{"\xcd\n\x00" + strings.Repeat("长", 3000) + ".mobi", "a/b\\c\x1b[2J.mobi", "\x00"} {
		book := testbooks.MOBI(testbooks.MOBISpec{Title: fmt.Sprintf("Night\x00\x1b[31m\n%d %s", i, long), Author: long, HTML: "<p>" + strings.Join(prose(uint64(i+1), 3, nil), "</p><p>") + "</p>"})
		res := ingest(t, l, book, name, OutcomePublished)
		rec := revision(t, l, res.BookID, 1)
		if !strings.HasPrefix(rec.Metadata.Title, fmt.Sprintf("Night[31m %d ab", i)) {
			t.Errorf("title %.40q", rec.Metadata.Title)
		}
	}
	rows, err := l.Intake(10)
	if err != nil || len(rows) != 3 {
		t.Fatalf("%d rows, %v", len(rows), err)
	}
	for _, r := range rows {
		if !utf8.ValidString(r.Filename) || r.Filename == "" || len([]rune(r.Filename)) > 255 || strings.ContainsAny(r.Filename, "\x00\x1b\n/\\") {
			t.Errorf("listed as %.60q", r.Filename)
		}
	}
}

// The user's words are tidied like those of a book. What is too long is
// refused with the reason, and nothing changes.
func TestEditLimits(t *testing.T) {
	l, _ := newTestLib(t)
	id := ingest(t, l, epubBook("Lantern Road", uidA, prose(5, 4, nil)), "road.epub", OutcomePublished).BookID
	ptr := func(s string) *string { return &s }
	names := func(n, length int) *[]string {
		var out []string
		for i := range n {
			out = append(out, fmt.Sprintf("%0*d", length, i))
		}
		return &out
	}
	num := func(f float64) *float64 { return &f }
	for name, c := range map[string]struct {
		patch MetadataPatch
		want  string
	}{
		"no title":              {MetadataPatch{Title: ptr(" \u200b\x01 ")}, "title"},
		"title too long":        {MetadataPatch{Title: ptr(strings.Repeat("é", 513))}, "512"},
		"no authors":            {MetadataPatch{Authors: &[]string{"\x02", " "}}, "author"},
		"author too long":       {MetadataPatch{Authors: names(1, 257)}, "256"},
		"too many authors":      {MetadataPatch{Authors: names(33, 5)}, "32"},
		"series too long":       {MetadataPatch{SeriesName: ptr(strings.Repeat("s", 257))}, "256"},
		"negative number":       {MetadataPatch{SeriesName: ptr("S"), SeriesIndex: num(-1)}, "99999"},
		"number too large":      {MetadataPatch{SeriesName: ptr("S"), SeriesIndex: num(100000)}, "99999"},
		"number that is no one": {MetadataPatch{SeriesName: ptr("S"), SeriesIndex: num(math.NaN())}, "99999"},
	} {
		if _, err := l.EditMetadata(id, c.patch); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want a message about %q", name, err, c.want)
		}
	}
	if b, _ := l.Book(nil, id); b.CurrentRev != 1 {
		t.Fatalf("version %d after edits that were refused", b.CurrentRev)
	}
	rec, err := l.EditMetadata(id, MetadataPatch{Title: ptr(" Night\x00 and\n day "), Authors: &[]string{"Ada\tWriter\x1b", "ada writer", "Ben"}, SeriesName: ptr("\u200b")})
	if err != nil {
		t.Fatal(err)
	}
	if m := rec.Metadata; m.Title != "Night and day" || len(m.Authors) != 2 || m.Authors[0].Name != "Ada Writer" || m.Series != nil {
		t.Errorf("details %+v", m)
	}
	rec, err = l.EditMetadata(id, MetadataPatch{Title: ptr("The " + strings.Repeat("é", 508)), Authors: names(32, 256), SeriesName: ptr(strings.Repeat("s", 256)), SeriesIndex: num(99999)})
	if err != nil {
		t.Fatal(err)
	}
	revision(t, l, id, rec.Rev)
}

// A book that is refused late, while it is being packed, is refused like any
// other: with its own message and code.
func TestRefusalsExplainThemselves(t *testing.T) {
	var res IngestResult
	res.problem(fmt.Errorf("packing: %w", model.Rejectf("PKG-001", model.RejectTooLarge, "The converted book is larger than 200 MB.")), "The book could not be published")
	if res.Outcome != OutcomeRejected || res.Code != "PKG-001" || res.Message != "The converted book is larger than 200 MB." {
		t.Errorf("a refusal became %+v", res)
	}
	res = IngestResult{}
	res.problem(errors.New("disk full"), "The book could not be published")
	if res.Outcome != OutcomeFailed || res.Code != "" || res.Message != "The book could not be published: disk full." {
		t.Errorf("a failure became %+v", res)
	}
}

// A question stays until it has an answer that worked.
func TestFailedAnswerKeepsTheQuestion(t *testing.T) {
	l, _ := newTestLib(t)
	waiting := func(id int64) bool {
		rows, err := l.Intake(50)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.ID == id {
				return r.Outcome == OutcomeNeedsInput
			}
		}
		return false
	}
	// The encoding does not exist, or does not fit.
	text := ingest(t, l, []byte("Caf\xe9 au lait, cr\xe8me br\xfbl\xe9e.\n\nNa\xefve fa\xe7ade.\n"), "short.txt", OutcomeNeedsInput)
	if res, err := l.ResolveIntake(text.IntakeID, "encoding:klingon"); err == nil && res.Outcome == OutcomePublished {
		t.Fatalf("published with an unknown encoding: %+v", res)
	}
	if !waiting(text.IntakeID) {
		t.Error("the question about the encoding is gone after an answer that did not work")
	}
	if res, err := l.ResolveIntake(text.IntakeID, "encoding:windows-1252"); err != nil || res.Outcome != OutcomePublished {
		t.Errorf("the second answer: %+v, %v", res, err)
	}
	if waiting(text.IntakeID) {
		t.Error("the question is still there after an answer that worked")
	}
	// The book to update went to the Trash meanwhile.
	old := ingest(t, l, epubBook("The Quiet Harbor", uidA, prose(1, 5, nil)), "a.epub", OutcomePublished)
	ask := ingest(t, l, epubBook("The Quiet Harbour", uidB, prose(500, 4, nil)), "b.epub", OutcomeNeedsInput)
	if err := l.Trash(old.BookID, true); err != nil {
		t.Fatal(err)
	}
	if res, err := l.ResolveIntake(ask.IntakeID, "update"); err == nil && res.Outcome == OutcomePublished {
		t.Fatalf("updated a book in the Trash: %+v", res)
	}
	if !waiting(ask.IntakeID) {
		t.Error("the question is gone, and with it the file")
	}
	if res, err := l.ResolveIntake(ask.IntakeID, "new"); err != nil || res.Outcome != OutcomePublished {
		t.Errorf("the second answer: %+v, %v", res, err)
	}
}
