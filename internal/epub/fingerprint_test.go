package epub

import (
	"hash/fnv"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
)

// plainMinHash is the signature as the libraries of version 1 have it: over
// every five words in a row, with each Chinese, Japanese, Korean or Thai
// character counting as a word.
func plainMinHash(paragraphs []string) []uint64 {
	var words []string
	word := ""
	for _, r := range strings.ToLower(strings.Join(paragraphs, "\n") + "\n") {
		alone := unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul, unicode.Thai)
		if !alone && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			word += string(r)
			continue
		}
		if word != "" {
			words, word = append(words, word), ""
		}
		if alone {
			words = append(words, string(r))
		}
	}
	sig := make([]uint64, MinHashSize)
	for i := range sig {
		sig[i] = ^uint64(0)
	}
	for i := 0; i == 0 && len(words) > 0 || i+5 <= len(words); i++ {
		h := fnv.New64a()
		for _, w := range words[i:min(i+5, len(words))] {
			h.Write([]byte(w + "\x00"))
		}
		for p := range sig {
			sig[p] = min(sig[p], splitmix(h.Sum64()^seeds[p]))
		}
	}
	return sig
}

// The library compares new books with signatures that older versions stored,
// so they must never change.
func TestSignatures(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	letters := []string{"a", "B", "é", "É", "ß", "İ", "Σ", "ς", "я", "Ж", "字", "漢", "あ", "ア", "한", "ก", "ᄀ", "7", "٣", " ", " ", " ", "\u00a0", ".", ",", "-", "'", "\u0301", "\xff", "𝔘", "𠀀"}
	for range 3000 {
		var paragraphs []string
		for range r.Intn(5) {
			var b strings.Builder
			for range r.Intn(40) {
				b.WriteString(letters[r.Intn(len(letters))])
			}
			paragraphs = append(paragraphs, b.String())
		}
		got := Fingerprint([]SpineText{{Paragraphs: paragraphs}}).MinHash
		if want := plainMinHash(paragraphs); !slices.Equal(got, want) {
			t.Fatalf("%q: got %x, want %x", paragraphs, got[:3], want[:3])
		}
	}
	// Two values of version 1.1.0.
	for text, want := range map[string]string{
		"It was a cold evening and the lamp burned over the grey water.": "2b6e20ef1763e69a02da63bca58a2a64",
		"字は五つ": "e3a9a5c0b0874353cb24960647987a72",
	} {
		if got := EncodeMinHash(Fingerprint([]SpineText{{Paragraphs: []string{text}}}).MinHash)[:32]; got != want {
			t.Errorf("%q: %q", text, got)
		}
	}
}

func TestFingerprintOfALongBook(t *testing.T) {
	if testbooks.RaceDetector {
		t.Skip("the race detector is too slow for the time limits")
	}
	paragraphs := make([]string, 100000)
	for i := range paragraphs {
		paragraphs[i] = strings.Repeat("Es war kalt. ", 16) + "寒い夜だった"
	}
	testbooks.Within(t, 20*time.Second, func() {
		start := time.Now()
		mb := testbooks.PeakMB(func() { Fingerprint([]SpineText{{Paragraphs: paragraphs}}) })
		t.Logf("%d MB of memory, %v", mb, time.Since(start).Round(time.Millisecond))
		if mb > 20 {
			t.Errorf("used %d MB", mb)
		}
	})
}
