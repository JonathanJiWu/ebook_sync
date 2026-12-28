package main

import (
	"archive/zip"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/JonathanJiWu/ebook_sync/internal/hub"
	"github.com/JonathanJiWu/ebook_sync/internal/kobosim"
	"github.com/JonathanJiWu/ebook_sync/internal/library"
	"github.com/JonathanJiWu/ebook_sync/internal/store"
	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
)

// TestUpgrade: a library that version 1.1.0 made goes on working. The Kobo is
// not sent again what it has, the files it knows are the same, and what the
// user changed stays when a book is updated.
//
// The library in testdata was made by the code of 1.1.0: three books that a
// Kobo has, one of them updated and then edited, and one book in the Trash.
func TestUpgrade(t *testing.T) {
	const (
		token     = "sBICk_9c16e8xnrqTaCHq4xVBqaC6BGnJNM5V4gv1OU"
		syncToken = "ebs1.eyJ2IjoxLCJkZXYiOiJjYmNmYTlkYy1iMzVlLTRlZWEtYTY5OC01M2U0ZTAzOTRhN2UiLCJzZXNzIjoiZDlxaFQwUjJETVNWU3lpZiIsImJhdGNoIjpudWxsLCJuZXdfaW5fc2VzcyI6MCwicGFnZXMiOjEsInN0b3JlIjoic3RvcmU6MiIsImNvbnQiOmZhbHNlfQ.W1lAyf2Y_U_EJqqC6KPqGmDD327E1Sl5oKBiGQHvSDE"
	)
	data, cfg := dataDir(t)
	z, err := zip.OpenReader(filepath.Join("testdata", "library-1.1.0.zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	if err := os.CopyFS(data, z); err != nil {
		t.Fatal(err)
	}
	shop := kobosim.NewStore(2)
	t.Cleanup(shop.Close)
	cfg.Upstream = shop.URL()
	if err := hub.SaveConfig(data, cfg); err != nil {
		t.Fatal(err)
	}
	// books returns the library's books by their first file's name.
	books := func() map[string]*library.Book {
		t.Helper()
		s, err := store.Open(data)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		l := library.New(s)
		out := map[string]*library.Book{}
		list, err := l.Books(nil, "active")
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range list {
			first, err := l.Revision(nil, b.BookID, 1)
			if err != nil {
				t.Fatal(err)
			}
			out[first.Source.OriginalFilename] = b
		}
		return out
	}
	before := books()
	if len(before) != 3 {
		t.Fatalf("%d books in the library of 1.1.0", len(before))
	}

	kobo := kobosim.New(fmt.Sprintf("http://127.0.0.1:%d/kobo/%s", cfg.GatewayPort, token))
	kobo.Token = syncToken
	serve := startServe(t, data, cfg)
	if _, err := kobo.Sync(); err != nil {
		t.Fatal(err)
	}
	if len(kobo.Books) != 0 {
		t.Fatalf("the Kobo was sent %d books that it has", len(kobo.Books))
	}
	for name, b := range before {
		resp, file, err := kobo.Do("GET", library.DownloadPath(b.BookID, b.Rec.Artifact, b.Rec.ContentRev), nil, nil)
		if err != nil || resp.StatusCode != 200 || store.SHA256Hex(file) != b.Rec.Artifact.SHA256 {
			t.Errorf("%s: its file: %v, %v", name, resp, err)
		}
	}

	// A new version of the book that the user edited, and a damaged file.
	lantern := before["lantern.epub"]
	s, err := store.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.Blobs.Path(lantern.Rec.Artifact.SHA256), []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if resp, _, err := kobo.Do("GET", library.DownloadPath(lantern.BookID, lantern.Rec.Artifact, 1), nil, nil); err != nil || resp.StatusCode == 200 {
		t.Errorf("a damaged file of 1.1.0: %v, %v; this version makes another file of it, which needs a new address", resp, err)
	}
	update := filepath.Join(t.TempDir(), "harbor-3.epub")
	if err := os.WriteFile(update, testbooks.EPUB(testbooks.Spec{Title: "quiet_harbor_final", Author: "Ada Writer", Language: "en",
		UniqueID: "urn:uuid:00000000-0000-4000-8000-000000000001", Chapters: testbooks.Prose(1, 3, map[int]int{2: 1, 3: 1}), Cover: true}), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code := ebsync(t, nil, "--data", data, "add", update)
	want(t, "add", out, code, 0, "(rev 4)")
	if _, err := kobo.Sync(); err != nil {
		t.Fatal(err)
	}
	after := books()
	for _, name := range []string{"harbor.epub", "lantern.epub"} {
		b := after[name]
		on := kobo.Books[b.BookID]
		if on == nil || on.Changed != 1 {
			t.Errorf("%s: the Kobo got no update: %+v", name, on)
			continue
		}
		if err := kobo.Download(b.BookID); err != nil || store.SHA256Hex(on.File) != b.Rec.Artifact.SHA256 {
			t.Errorf("%s: the update's file: %v", name, err)
		}
		if on.Title != before[name].Rec.Metadata.Title {
			t.Errorf("%s: called %q, was %q", name, on.Title, before[name].Rec.Metadata.Title)
		}
	}
	if title := after["harbor.epub"].Rec.Metadata.Title; title != "The Quiet Harbor" {
		t.Errorf("the user's title is lost: %q", title)
	}
	serve.kill()
	checkWhole(t, data, "in the end")
}
