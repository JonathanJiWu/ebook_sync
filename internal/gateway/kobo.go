package gateway

import (
	"strings"
	"time"
	"unicode"

	"github.com/JonathanJiWu/ebook_sync/internal/library"
	"github.com/JonathanJiWu/ebook_sync/internal/model"
)

// Kobo JSON shapes (plan section 5.7). Field names follow the shape
// calibre-web and other servers have used with stock firmware for years.

const dummyCategory = "00000000-0000-0000-0000-000000000001"

const unknownDate = "0101-01-01T00:00:00Z"

type koboEntitlement struct {
	Accessibility       string           `json:"Accessibility"`
	ActivePeriod        koboActivePeriod `json:"ActivePeriod"`
	Created             string           `json:"Created"`
	CrossRevisionID     string           `json:"CrossRevisionId"`
	ID                  string           `json:"Id"`
	IsHiddenFromArchive bool             `json:"IsHiddenFromArchive"`
	IsLocked            bool             `json:"IsLocked"`
	IsRemoved           bool             `json:"IsRemoved"`
	LastModified        string           `json:"LastModified"`
	OriginCategory      string           `json:"OriginCategory"`
	RevisionID          string           `json:"RevisionId"`
	Status              string           `json:"Status"`
}

type koboActivePeriod struct {
	From string `json:"From"`
}

type koboContributor struct {
	Name string `json:"Name"`
}

type koboPrice struct {
	CurrencyCode string `json:"CurrencyCode"`
	TotalAmount  int    `json:"TotalAmount"`
}

type koboLovePrice struct {
	TotalAmount int `json:"TotalAmount"`
}

type koboDownload struct {
	Format   string `json:"Format"`
	Platform string `json:"Platform"`
	Size     int64  `json:"Size"`
	URL      string `json:"Url"`
}

type koboPublisher struct {
	Imprint string `json:"Imprint"`
	Name    string `json:"Name"`
}

type koboSeries struct {
	Name        string  `json:"Name"`
	Number      float64 `json:"Number"`
	NumberFloat float64 `json:"NumberFloat"`
	ID          string  `json:"Id"`
}

type koboMetadata struct {
	Categories              []string          `json:"Categories"`
	ContributorRoles        []koboContributor `json:"ContributorRoles"`
	Contributors            []string          `json:"Contributors"`
	CoverImageID            string            `json:"CoverImageId,omitempty"`
	CrossRevisionID         string            `json:"CrossRevisionId"`
	CurrentDisplayPrice     koboPrice         `json:"CurrentDisplayPrice"`
	CurrentLoveDisplayPrice koboLovePrice     `json:"CurrentLoveDisplayPrice"`
	Description             string            `json:"Description"`
	DownloadUrls            []koboDownload    `json:"DownloadUrls"`
	EntitlementID           string            `json:"EntitlementId"`
	ExternalIds             []string          `json:"ExternalIds"`
	Genre                   string            `json:"Genre"`
	IsEligibleForKoboLove   bool              `json:"IsEligibleForKoboLove"`
	IsInternetArchive       bool              `json:"IsInternetArchive"`
	IsPreOrder              bool              `json:"IsPreOrder"`
	IsSocialEnabled         bool              `json:"IsSocialEnabled"`
	Language                string            `json:"Language"`
	PhoneticPronunciations  struct{}          `json:"PhoneticPronunciations"`
	PublicationDate         string            `json:"PublicationDate"`
	Publisher               koboPublisher     `json:"Publisher"`
	RevisionID              string            `json:"RevisionId"`
	Series                  *koboSeries       `json:"Series,omitempty"`
	Title                   string            `json:"Title"`
	WorkID                  string            `json:"WorkId"`
}

type koboBook struct {
	BookEntitlement koboEntitlement `json:"BookEntitlement"`
	BookMetadata    koboMetadata    `json:"BookMetadata"`
}

type newEntitlement struct {
	NewEntitlement koboBook `json:"NewEntitlement"`
}

type changedEntitlement struct {
	ChangedEntitlement koboBook `json:"ChangedEntitlement"`
}

// entitlement builds a BookEntitlement. Every Kobo ID is the book_id and
// never changes (P7).
func entitlement(b *library.Book, removed bool) koboEntitlement {
	rec := b.Rec
	return koboEntitlement{
		Accessibility:   "Full",
		ActivePeriod:    koboActivePeriod{From: b.CreatedAt},
		Created:         b.CreatedAt,
		CrossRevisionID: b.BookID,
		ID:              b.BookID,
		IsRemoved:       removed,
		LastModified:    rec.CreatedAt,
		OriginCategory:  "Imported",
		RevisionID:      b.BookID,
		Status:          "Active",
	}
}

// deletedBook stands for a deleted book of which only the ID is kept, so
// that the Kobo is told to remove it in the form it knows from other books.
func deletedBook(id, now string) *library.Book {
	return &library.Book{Row: library.Row{BookID: id, CreatedAt: now}, Rec: &model.RevisionRecord{BookID: id, CreatedAt: now,
		Metadata: model.Metadata{Title: "Deleted book", Language: "en"}}}
}

// metadata builds BookMetadata for a book's current revision.
func (g *Gateway) metadata(b *library.Book, base string) koboMetadata {
	rec := b.Rec
	m := rec.Metadata
	md := koboMetadata{
		Categories:              []string{dummyCategory},
		ContributorRoles:        []koboContributor{},
		Contributors:            []string{},
		CrossRevisionID:         b.BookID,
		CurrentDisplayPrice:     koboPrice{CurrencyCode: "USD"},
		CurrentLoveDisplayPrice: koboLovePrice{},
		DownloadUrls:            downloadURLs(rec, base),
		EntitlementID:           b.BookID,
		ExternalIds:             []string{},
		Genre:                   dummyCategory,
		IsSocialEnabled:         g.cfg.SocialEnabled,
		Language:                model.PrimaryLanguage(m.Language),
		PublicationDate:         publicationDate(m.Published),
		RevisionID:              b.BookID,
		Title:                   koboText(m.Title),
		WorkID:                  b.BookID,
	}
	for _, a := range m.Authors {
		if a.Role == "" || a.Role == "author" {
			md.ContributorRoles = append(md.ContributorRoles, koboContributor{Name: koboText(a.Name)})
			md.Contributors = append(md.Contributors, koboText(a.Name))
		}
	}
	if len(md.Contributors) == 0 {
		for _, a := range m.Authors {
			md.ContributorRoles = append(md.ContributorRoles, koboContributor{Name: koboText(a.Name)})
			md.Contributors = append(md.Contributors, koboText(a.Name))
		}
	}
	if rec.Cover != nil {
		md.CoverImageID = rec.Cover.ImageID
	}
	if m.DescriptionHTML != nil {
		md.Description = koboText(*m.DescriptionHTML)
	}
	if m.Publisher != nil {
		md.Publisher.Name = koboText(*m.Publisher)
	}
	if m.Series != nil && m.Series.Name != "" {
		idx := 1.0
		if m.Series.Index != nil {
			idx = *m.Series.Index
		}
		md.Series = &koboSeries{Name: koboText(m.Series.Name), Number: idx, NumberFloat: idx, ID: library.SeriesID(m.Series.Name)}
	}
	return md
}

// koboText turns control characters, which no title, name or description
// needs, into spaces, so that the Kobo is never sent one.
func koboText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

// downloadURLs lists the artifact under the format names Nickel expects:
// KEPUB for the kepub renderer, EPUB3 and EPUB for the Adobe renderer, and
// EPUB3FL first for fixed layout [H8].
func downloadURLs(rec *model.RevisionRecord, base string) []koboDownload {
	if rec.Artifact.SHA256 == "" {
		return []koboDownload{} // of a deletedBook
	}
	url := base + library.DownloadPath(rec.BookID, rec.Artifact, rec.ContentRev)
	size := rec.Artifact.Size
	var formats []string
	switch {
	case rec.Artifact.Format == model.FormatKEPUB:
		formats = []string{"KEPUB"}
	case rec.Source.FormatDetails.FixedLayout != nil && *rec.Source.FormatDetails.FixedLayout:
		formats = []string{"EPUB3FL", "EPUB3", "EPUB"}
	default:
		formats = []string{"EPUB3", "EPUB"}
	}
	out := make([]koboDownload, 0, len(formats))
	for _, f := range formats {
		out = append(out, koboDownload{Format: f, Platform: "Generic", Size: size, URL: url})
	}
	return out
}

// publicationDate converts "2026", "2026-03" or "2026-03-04" to a Kobo
// timestamp.
func publicationDate(p *string) string {
	if p == nil {
		return unknownDate
	}
	s := *p
	switch len(s) {
	case 4:
		s += "-01-01"
	case 7:
		s += "-01"
	}
	if len(s) >= 10 {
		if _, err := time.Parse("2006-01-02", s[:10]); err == nil {
			return s[:10] + "T00:00:00Z"
		}
	}
	return unknownDate
}

// defaultReadingState is the state of a hub book the device never reported.
func defaultReadingState(b *library.Book) map[string]any {
	ts := b.UpdatedAt
	return map[string]any{
		"EntitlementId":     b.BookID,
		"Created":           b.CreatedAt,
		"LastModified":      ts,
		"PriorityTimestamp": ts,
		"StatusInfo":        map[string]any{"LastModified": ts, "Status": "ReadyToRead", "TimesStartedReading": 0},
		"Statistics":        map[string]any{"LastModified": ts},
		"CurrentBookmark":   map[string]any{"LastModified": ts},
	}
}
