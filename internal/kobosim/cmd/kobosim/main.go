// Command kobosim plays a paired Kobo against a running hub, for end-to-end
// tests of the app: it reads the endpoint that pairing wrote to a (fake)
// Kobo volume and syncs, downloads, reads and deletes books with the same
// requests a Kobo makes. Its state (the sync token and the books it holds)
// is kept in a file between runs, as the device keeps it between Syncs.
//
//	kobosim -volume DIR [-host HOST:PORT] sync | list | read BOOK PERCENT | finish BOOK | delete BOOK
//
// BOOK is part of a title or the start of a book ID. -host replaces the
// host in the endpoint (the hub may have given the Kobo a LAN address that
// the test machine cannot reach).
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/JonathanJiWu/ebook_sync/internal/kobosim"
	"github.com/JonathanJiWu/ebook_sync/internal/pairing"
)

type savedBook struct {
	*kobosim.Book
	Have bool // the file was downloaded
}

type saved struct {
	Token string
	Books map[string]*savedBook
}

func main() {
	vol := flag.String("volume", "", "the Kobo volume that was paired")
	host := flag.String("host", "", "connect to this host:port instead of the endpoint's")
	stateFile := flag.String("state", "", "where to keep the device state (default: in the volume)")
	noDownload := flag.Bool("no-download", false, "sync without downloading the books")
	flag.Parse()
	if err := run(*vol, *host, *stateFile, *noDownload, flag.Args()); err != nil {
		fmt.Fprintln(os.Stderr, "kobosim:", err)
		os.Exit(1)
	}
}

func run(vol, host, stateFile string, noDownload bool, args []string) error {
	if vol == "" || len(args) == 0 {
		return errors.New("usage: kobosim -volume DIR [-host HOST:PORT] sync|list|read BOOK PERCENT|finish BOOK|delete BOOK")
	}
	v, err := pairing.Open(vol)
	if err != nil {
		return err
	}
	if !kobosim.IsSimulated(vol) {
		return fmt.Errorf("%s is not a test volume (it has no .kobo/%s): kobosim plays a Kobo for tests and never runs on a real one", vol, kobosim.Marker)
	}
	conf, err := os.ReadFile(v.ConfPath())
	if err != nil {
		return err
	}
	ep, _ := pairing.GetKey(conf, pairing.Section, "api_endpoint")
	if !strings.Contains(ep, "/kobo/") {
		return fmt.Errorf("the Kobo is not paired (api_endpoint %s)", ep)
	}
	if host != "" {
		u, err := url.Parse(ep)
		if err != nil {
			return err
		}
		u.Host = host
		ep = u.String()
	}
	if stateFile == "" {
		stateFile = filepath.Join(vol, ".kobo", "kobosim-state.json")
	}
	d := kobosim.New(ep)
	d.KoboID = v.Serial
	var st saved
	if b, err := os.ReadFile(stateFile); err == nil {
		if err := json.Unmarshal(b, &st); err != nil {
			return err
		}
	}
	d.Token = st.Token
	for id, b := range st.Books {
		if b.Have {
			b.File = []byte{} // downloaded before; the bytes are not kept
		}
		d.Books[id] = b.Book
	}
	err = command(d, noDownload, args)
	st = saved{Token: d.Token, Books: map[string]*savedBook{}}
	for id, b := range d.Books {
		st.Books[id] = &savedBook{Book: &kobosim.Book{ID: b.ID, Title: b.Title, Authors: b.Authors, Removed: b.Removed, URL: b.URL, Size: b.Size,
			Format: b.Format, FileURL: b.FileURL, Announced: b.Announced, Changed: b.Changed}, Have: b.File != nil}
	}
	out, _ := json.MarshalIndent(st, "", "  ")
	if werr := os.WriteFile(stateFile, out, 0o644); err == nil {
		err = werr
	}
	return err
}

func find(d *kobosim.Device, q string) (*kobosim.Book, error) {
	var hits []*kobosim.Book
	for id, b := range d.Visible() {
		if strings.HasPrefix(id, q) || strings.Contains(strings.ToLower(b.Title), strings.ToLower(q)) {
			hits = append(hits, b)
		}
	}
	switch len(hits) {
	case 0:
		return nil, fmt.Errorf("no book %q on the Kobo", q)
	case 1:
		return hits[0], nil
	}
	return nil, fmt.Errorf("%q matches %d books", q, len(hits))
}

func command(d *kobosim.Device, noDownload bool, args []string) error {
	switch args[0] {
	case "sync":
		pages, err := d.Sync()
		if err != nil {
			return err
		}
		got := 0
		if !noDownload {
			for id, b := range d.Visible() {
				if b.File == nil && b.URL != "" && !b.FromStore {
					if err := d.Download(id); err != nil {
						return fmt.Errorf("%s: %w", b.Title, err)
					}
					got++
				}
			}
		}
		fmt.Printf("synced %d page(s); %d book(s) in My Books; downloaded %d\n", pages, len(d.Visible()), got)
		return nil
	case "list":
		var lines []string
		for id, b := range d.Visible() {
			state := "not downloaded"
			if b.File != nil {
				state = "downloaded"
			}
			lines = append(lines, fmt.Sprintf("%s\t%s\t%s\t%s", id[:8], b.Title, strings.Join(b.Authors, ", "), state))
		}
		sort.Strings(lines)
		for _, l := range lines {
			fmt.Println(l)
		}
		return nil
	case "read", "finish":
		if len(args) < 2 {
			return errors.New("which book?")
		}
		b, err := find(d, args[1])
		if err != nil {
			return err
		}
		status, pct := "Finished", 100.0
		if args[0] == "read" {
			status = "Reading"
			if len(args) > 2 {
				if pct, err = strconv.ParseFloat(args[2], 64); err != nil {
					return err
				}
			}
		}
		return d.PutState(b.ID, status, "", pct)
	case "delete":
		if len(args) < 2 {
			return errors.New("which book?")
		}
		b, err := find(d, args[1])
		if err != nil {
			return err
		}
		return d.Delete(b.ID)
	}
	return fmt.Errorf("unknown command %q", args[0])
}
