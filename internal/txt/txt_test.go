package txt

import (
	"strings"
	"testing"
)

func TestTextMeta(t *testing.T) {
	prose := "\n\nIt was a cold evening and the lamp burned over the grey water."
	for _, c := range []struct {
		name, file, text, title, author string
	}{
		{"header block wins", "whatever - else.txt", "Title: Pride and Prejudice\nAuthor: Jane Austen\nRelease date: 1998" + prose, "Pride and Prejudice", "Jane Austen"},
		{"author - title by default", "Mara Quill - The Lighthouse Keeper.txt", "Chapter 1" + prose, "The Lighthouse Keeper", "Mara Quill"},
		{"a byline shows title - author", "Notes from the Harbour - Ines Calder.txt", "Notes from the Harbour\n\nby Ines Calder" + prose, "Notes from the Harbour", "Ines Calder"},
		{"a byline confirms author - title", "Ines Calder - Notes from the Harbour.txt", "NOTES FROM THE HARBOUR\nBy Ines Calder" + prose, "Notes from the Harbour", "Ines Calder"},
		{"first line is the title", "Small Hours - Theo Brandt.txt", "Small Hours" + prose, "Small Hours", "Theo Brandt"},
		{"series number marks the title", "Salt Roads (Coast #2) - Ana Ruiz.txt", "Prologue" + prose, "Salt Roads (Coast #2)", "Ana Ruiz"},
		{"title page without a dash", "harbour_notes.txt", "Notes from the Harbour\nby Ines Calder" + prose, "harbour notes", "Ines Calder"},
		{"bare file name", "draft.txt", "It was a cold evening.", "draft", ""},
		{"no stem", ".txt", "Lonely Title\nby Some One" + prose, "Lonely Title", "Some One"},
	} {
		title, author := textMeta(strings.Split(c.text, "\n"), c.file)
		if title != c.title || author != c.author {
			t.Errorf("%s: got %q by %q, want %q by %q", c.name, title, author, c.title, c.author)
		}
	}
}
