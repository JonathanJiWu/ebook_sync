package library

import (
	"reflect"
	"slices"
	"strings"

	"github.com/JonathanJiWu/ebook_sync/internal/cover"
	"github.com/JonathanJiWu/ebook_sync/internal/model"
	"github.com/JonathanJiWu/ebook_sync/internal/pipeline"
)

// changedDetails names the details in which two revisions' metadata
// differ. The cover is not metadata; callers add it.
func changedDetails(a, b model.Metadata) []string {
	out := []string{}
	add := func(name string, x, y any) {
		if !reflect.DeepEqual(x, y) {
			out = append(out, name)
		}
	}
	add(model.EditTitle, a.Title, b.Title)
	add(model.EditAuthors, a.Authors, b.Authors)
	add(model.EditSeries, a.Series, b.Series)
	add(model.EditDescription, a.DescriptionHTML, b.DescriptionHTML)
	add(model.EditTags, a.Tags, b.Tags)
	add(model.EditLanguage, a.Language, b.Language)
	return out
}

// union adds to a the names in b that it lacks. The result is never nil.
func union(a, b []string) []string {
	out := append([]string{}, a...)
	for _, s := range b {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// userEdits names the details the user set in a revision. Versions of
// ebook_sync before 1.2 did not record them: for their revisions, the edits
// are worked out from the book's history.
func (l *Library) userEdits(rec *model.RevisionRecord) ([]string, error) {
	if rec.UserEdits != nil {
		return rec.UserEdits, nil
	}
	revs, err := l.Revisions(rec.BookID)
	if err != nil {
		return nil, err
	}
	slices.Reverse(revs) // oldest first
	edits := map[int][]string{}
	var prev *model.RevisionRecord
	for _, r := range revs {
		switch {
		case r.UserEdits != nil:
			edits[r.Rev] = r.UserEdits
		case prev != nil && (r.CreatedBy == "metadata_edit" || r.CreatedBy == "cover_edit"):
			edits[r.Rev] = union(edits[prev.Rev], changedDetails(prev.Metadata, r.Metadata))
			if r.CreatedBy == "cover_edit" {
				edits[r.Rev] = union(edits[r.Rev], []string{model.EditCover})
			}
		case r.RollbackOfRev != nil:
			edits[r.Rev] = edits[*r.RollbackOfRev]
		default:
			// Those versions took every detail from a new file.
			edits[r.Rev] = []string{}
		}
		prev = r
	}
	return union(edits[rec.Rev], nil), nil
}

// keepUserEdits puts the details the user set in a book's current revision
// into a newly analyzed file of that book: user edits win over what the
// file says (plan section 4.9). It returns the cover to keep, or nil to use
// the file's.
func keepUserEdits(r *pipeline.Result, cur *model.RevisionRecord, edits []string) *model.Cover {
	m := &r.Metadata
	for _, e := range edits {
		switch e {
		case model.EditTitle:
			m.Title, m.SortTitle = cur.Metadata.Title, cur.Metadata.SortTitle
		case model.EditAuthors:
			m.Authors = cur.Metadata.Authors
		case model.EditSeries:
			m.Series = cur.Metadata.Series
		case model.EditDescription:
			m.DescriptionHTML = cur.Metadata.DescriptionHTML
		case model.EditTags:
			m.Tags = cur.Metadata.Tags
		case model.EditLanguage:
			m.Language = cur.Metadata.Language
		}
	}
	if slices.Contains(edits, model.EditCover) && cur.Cover != nil {
		return cur.Cover
	}
	// A drawn cover shows the title and author.
	if r.Cover != nil && r.Cover.Generated && (slices.Contains(edits, model.EditTitle) || slices.Contains(edits, model.EditAuthors)) {
		if c, err := cover.Generate(m.Title, strings.Join(m.AuthorNames(), ", ")); err == nil {
			r.Cover = c
		}
	}
	return nil
}
