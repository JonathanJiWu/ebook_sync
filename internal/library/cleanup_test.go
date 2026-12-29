package library

import (
	"database/sql"
	"fmt"
	"image/color"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/model"
	"github.com/JonathanJiWu/ebook_sync/internal/store"
	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
)

// everything returns all the text in the database, one line per row.
func everything(t *testing.T, l *Library) string {
	t.Helper()
	var out strings.Builder
	names, err := l.S.DB.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for names.Next() {
		var n string
		if err := names.Scan(&n); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, n)
	}
	names.Close()
	for _, table := range tables {
		rows, err := l.S.DB.Query(`SELECT * FROM ` + table)
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			vals := make([]any, len(cols))
			for i := range vals {
				vals[i] = new(any)
			}
			if err := rows.Scan(vals...); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&out, "%s:", table)
			for i, v := range vals {
				fmt.Fprintf(&out, " %s=%v", cols[i], *v.(*any))
			}
			out.WriteString("\n")
		}
		rows.Close()
	}
	return out.String()
}

// storedFiles lists the library's stored files.
func storedFiles(l *Library) []string {
	var out []string
	_ = l.S.Blobs.Walk(func(sum string, _ os.FileInfo) { out = append(out, sum) })
	slices.Sort(out)
	return out
}

// checkFiles fails unless every file a book needs is stored and whole.
func checkFiles(t *testing.T, l *Library, when, bookID string) {
	t.Helper()
	revs, err := l.Revisions(bookID)
	if err != nil || len(revs) == 0 {
		t.Fatalf("%s: revisions of %s: %d, %v", when, bookID, len(revs), err)
	}
	for _, r := range revs {
		sums := []string{r.Source.SHA256, r.Artifact.SHA256}
		if r.Cover != nil {
			sums = append(sums, r.Cover.SHA256)
		}
		for _, sp := range r.ContentFingerprint.Spine {
			sums = append(sums, sp.ParagraphHashesBlob)
		}
		for _, sum := range sums {
			if err := l.S.Blobs.Verify(sum); err != nil {
				t.Errorf("%s: %s rev %d: %v", when, r.Metadata.Title, r.Rev, err)
			}
		}
	}
}

func cleanUp(t *testing.T, l *Library) {
	t.Helper()
	if err := l.CleanUp(); err != nil {
		t.Fatal(err)
	}
}

// TestCleanUpDeletedBooks: once the Trash no longer gives a book back, its
// files and everything the library knows about it are deleted. What another
// book needs too stays.
func TestCleanUpDeletedBooks(t *testing.T) {
	l, clock := newTestLib(t)
	const day = 24 * time.Hour
	shared := prose(61, 2, nil) // chapters that two books have in common
	kept := ingest(t, l, epubBook("The Kept Book", uidA, append(prose(62, 3, nil), shared...)), "kept.epub", OutcomePublished).BookID
	before := storedFiles(l)

	secret := testbooks.EPUB(testbooks.Spec{Title: "Private Matters", Author: "Nobody Ellse", Language: "en",
		UniqueID: "urn:isbn:9780306406157", Chapters: append(prose(63, 3, nil), shared...), Cover: true})
	res, err := l.Ingest(IngestRequest{Data: secret, Filename: "private-file.epub", OriginPath: filepath.Join(t.TempDir(), "private-path", "private-file.epub"), CreatedBy: "watch_folder"})
	if err != nil || res.Outcome != OutcomePublished {
		t.Fatalf("%+v %v", res, err)
	}
	gone := res.BookID
	if _, err := l.EditMetadata(gone, MetadataPatch{SeriesName: new("Private Series"), CoverImage: jpegCover(t, color.RGBA{200, 30, 30, 255})}); err != nil {
		t.Fatal(err)
	}
	addDevice(t, l, "dev1")
	addDevice(t, l, "dev2")
	deliver(t, l, "dev1", gone) // still has the book when it is deleted
	deliver(t, l, "dev2", gone)
	deliver(t, l, "dev2", kept)
	now := l.now().Format(time.RFC3339)
	if _, err := l.S.DB.Exec(`UPDATE devices SET bound_at = ?`, now); err != nil {
		t.Fatal(err)
	}
	if _, err := l.S.DB.Exec(`UPDATE device_books SET state = 'removed_on_kobo' WHERE device_id = 'dev2' AND book_id = ?`, gone); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{gone, kept} {
		if _, err := l.RecordReadingState(l.S.DB, "dev1", id, ReadingState{Status: "Reading", LocationSource: "ch1.xhtml"}, `{"at": "`+id+`"}`); err != nil {
			t.Fatal(err)
		}
	}
	for path, book := range map[string]string{"/books/private-gone.epub": gone, "/books/kept.epub": kept} {
		if _, err := l.S.DB.Exec(`INSERT INTO watched_files(path, size, mtime_ns, source_sha256, book_id, seen_at, missing_since) VALUES (?, 1, 1, '', ?, ?, ?)`, path, book, now, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Trash(gone, true); err != nil {
		t.Fatal(err)
	}

	clock.advance(TrashDays*day - time.Minute)
	cleanUp(t, l)
	checkFiles(t, l, "in its last minute", gone)
	if b, err := l.Book(nil, gone); err != nil || b.Rec.Metadata.Title != "Private Matters" {
		t.Fatalf("deleted too early: %+v %v", b, err)
	}

	clock.advance(2 * time.Minute)
	cleanUp(t, l)
	for range 2 { // the second time there is nothing left to do
		clock.advance(day)
		cleanUp(t, l)
		if after := storedFiles(l); !slices.Equal(after, before) {
			t.Errorf("stored files: %d, want the %d of the kept book", len(after), len(before))
		}
		checkFiles(t, l, "after the clean-up", kept)
		for _, line := range strings.Split(everything(t, l), "\n") {
			if low := strings.ToLower(line); strings.Contains(low, "private") || strings.Contains(low, "ellse") || strings.Contains(low, "9780306406157") {
				t.Errorf("still knows about the deleted book: %.300s", line)
			}
		}
	}
	if b, err := l.Book(nil, kept); err != nil || b.Status != "active" {
		t.Errorf("the kept book: %+v %v", b, err)
	}

	// A Kobo that was away is still told to remove the book, and the ID is
	// still known as one of the library's own.
	if !l.IsHubBook(gone) {
		t.Error("the ID of the deleted book is no longer known")
	}
	st, err := l.DeviceState(nil, "dev1")
	if err != nil || len(st.Removals) != 1 || st.Removals[0].BookID != gone || st.Removals[0].ChangeSeq == 0 {
		t.Fatalf("removals: %+v %v", st, err)
	}
	if err := ApplyEnvelope(l.S.DB, "dev1", LedgerEnvelope{BookID: gone, Kind: EnvRemove}, now); err != nil {
		t.Fatal(err)
	}
	cleanUp(t, l)
	var n int
	if err := l.S.DB.QueryRow(`SELECT COUNT(*) FROM device_books WHERE book_id = ?`, gone).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d Kobos still listed for the deleted book, %v", n, err)
	}
	if err := l.Restore(gone); err == nil {
		t.Error("restored a book that is gone")
	}
	if again := ingest(t, l, secret, "private-file.epub", OutcomePublished); again.BookID == gone || again.Rev != 1 {
		t.Errorf("added again as %+v, want a new book", again)
	}
}

// TestCleanUpWrongClock: the computer's clock can be wrong for a while. No
// book is deleted for good before its 30 days are over because of that, nor
// kept much longer.
func TestCleanUpWrongClock(t *testing.T) {
	const day = 24 * time.Hour
	for _, c := range []struct {
		name    string
		wrong   time.Duration
		deleted bool          // the book is moved to the Trash while the clock is wrong
		before  time.Duration // how wrong the clock was when another book was added long ago
	}{
		{"right", 0, false, 0},
		{"40 days ahead", 40 * day, false, 0},
		{"70 years ahead", 70 * 365 * day, false, 0},
		{"a year behind", -365 * day, true, 0},
		{"four years ahead, long ago", 0, false, 4 * 365 * day},
		{"four years ahead long ago, and 40 days now", 40 * day, false, 4 * 365 * day},
	} {
		t.Run(c.name, func(t *testing.T) {
			l, clock := newTestLib(t)
			clock.advance(c.before)
			ingest(t, l, epubBook("Another", uidB, prose(2, 3, nil)), "b.epub", OutcomePublished)
			clock.advance(-c.before)
			for range 3 {
				cleanUp(t, l)
				clock.advance(day)
			}
			id := ingest(t, l, epubBook("Quiet Harbor", uidA, prose(1, 3, nil)), "a.epub", OutcomePublished).BookID
			trash := func() {
				if err := l.Trash(id, true); err != nil {
					t.Fatal(err)
				}
			}
			if !c.deleted {
				trash()
			}
			clock.advance(c.wrong)
			for range 2 { // the program is started twice meanwhile
				cleanUp(t, l)
				clock.advance(time.Minute)
			}
			if c.deleted {
				trash()
			}
			clock.advance(-c.wrong)

			gone := 0
			var until time.Time // as the Trash says
			for n := 1; n <= 40 && gone == 0; n++ {
				cleanUp(t, l)
				if b, err := l.Book(nil, id); err != nil {
					gone = n
					if late := l.now().Sub(until); late < 0 || late > 2*day {
						t.Errorf("deleted for good on %s, and until then the Trash said %s", l.now(), until)
					}
				} else {
					if over := l.Expired(&b.Row); over != (n > 30) {
						t.Fatalf("on day %d it is too late to restore the book: %v", n, over)
					}
					if until, err = model.ParseTime(l.RestorableUntil(&b.Row)); err != nil {
						t.Fatal(err)
					}
				}
				clock.advance(day)
			}
			if gone <= 31 || gone > 33 {
				t.Errorf("deleted for good on day %d", gone)
			}
		})
	}
}

// TestCleanUpRecords: records of what happened are kept for 30 days, and
// questions until they are answered.
func TestCleanUpRecords(t *testing.T) {
	l, clock := newTestLib(t)
	book := ingest(t, l, epubBook("The Quiet Harbor", uidA, prose(1, 5, nil)), "harbor.epub", OutcomePublished).BookID
	ask := func(seed uint64, name string) *IngestResult {
		t.Helper()
		return ingest(t, l, epubBook("The Quiet Harbor", uidA, prose(seed, 5, nil)), name, OutcomeNeedsInput)
	}
	dismissed, waiting := ask(71, "dismissed.epub"), ask(72, "waiting.epub")
	if _, err := l.ResolveIntake(dismissed.IntakeID, "dismiss"); err != nil {
		t.Fatal(err)
	}
	store.Event(l.S.DB, "", "", "test", "an old event")
	addDevice(t, l, "paired")
	addDevice(t, l, "unpaired")
	addDevice(t, l, "never used")
	deliver(t, l, "unpaired", book)
	old := l.now().Format(time.RFC3339)
	run := func(q string, args ...any) {
		t.Helper()
		if _, err := l.S.DB.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	run(`UPDATE events SET at = ?`, old)
	// No Kobo has called for a long time, and one was unpaired just now.
	quiet := l.now().AddDate(0, 0, -100).Format(time.RFC3339)
	run(`UPDATE devices SET created_at = ?1, bound_at = ?1, last_contact_at = ?1, last_sync_at = ?1`, quiet)
	unpair := func() {
		t.Helper()
		if err := EndPairings(l.S.DB, `device_id = ?1`, "unpaired", l.now().Format(time.RFC3339)); err != nil {
			t.Fatal(err)
		}
	}
	unpair()
	run(`UPDATE devices SET bound_at = NULL, last_contact_at = NULL, last_sync_at = NULL, bind_deadline = ? WHERE device_id = 'never used'`, old)
	run(`INSERT INTO kv(key, value) VALUES ('pending_pair:never used', '1')`)
	for _, device := range []string{"paired", "unpaired"} {
		run(`INSERT INTO reading_states(device_id, book_id, received_seq, received_at, raw_json) VALUES (?, ?, 1, ?, '{}')`, device, book, old)
	}
	for i, c := range []struct {
		device string
		acked  bool
	}{{"paired", true}, {"paired", false}, {"paired", true}, {"unpaired", true}} {
		run(`INSERT INTO sync_batches(batch_id, device_id, session_id, seq, envelopes_json, created_at, acked_at) VALUES (?, ?, 's', ?, '[]', ?, CASE WHEN ? THEN ? END)`,
			fmt.Sprint("batch", i), c.device, i+1, old, c.acked, old)
	}
	count := func(table string) (n int) {
		t.Helper()
		if err := l.S.DB.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	state := func() string {
		return fmt.Sprintf("events %d, intake %d, devices %d, ledger %d, places %d, batches %d, kv %d", count("events"), count("intake"), count("devices"),
			count("device_books"), count("reading_states"), count("sync_batches"), count("kv WHERE key LIKE '%pair:%'"))
	}
	full := state()
	for _, d := range []time.Duration{29 * 24 * time.Hour, 24*time.Hour - time.Minute} {
		clock.advance(d)
		cleanUp(t, l)
		if got := state(); got != full {
			t.Errorf("deleted too early: %s, want %s", got, full)
		}
	}
	clock.advance(2 * time.Minute)
	unpair() // it was over already
	run(`INSERT INTO events(at, kind, detail) VALUES (?, 'test', 'a new event')`, l.now().Format(time.RFC3339))
	cleanUp(t, l)
	clock.advance(24 * time.Hour)
	cleanUp(t, l)
	// Left are the new event, the question, the paired Kobo, and of its
	// syncs the one it has not confirmed and the last one.
	if got, want := state(), "events 1, intake 1, devices 1, ledger 0, places 1, batches 2, kv 0"; got != want {
		t.Errorf("left: %s, want %s", got, want)
	}
	if rows, err := l.Intake(10); err != nil || len(rows) != 1 || rows[0].ID != waiting.IntakeID {
		t.Fatalf("questions left: %+v %v", rows, err)
	}
	if res, err := l.ResolveIntake(waiting.IntakeID, "new"); err != nil || res.Outcome != OutcomePublished {
		t.Errorf("answering the question that was left: %+v %v", res, err)
	}
	checkFiles(t, l, "after the clean-up", book)
	if n := len(storedFiles(l)); n != len(blobsOf(t, l)) {
		t.Errorf("%d stored files for %d that are needed", n, len(blobsOf(t, l)))
	}
}

// TestCleanUpPairings: of pairings, only those go that are over and that no Kobo
// may come back to, with what was known about them.
func TestCleanUpPairings(t *testing.T) {
	// When something was, in days after the start; 0 is never. A pairing that
	// was made can be used for a week.
	type pairing struct {
		name                     string
		serial, id               string
		made, called, sync, over int
		key                      string
		books                    int // of which it has a record
		goes                     int // the day of the clean-up that deletes it
	}
	const start, stays = 100, 0
	for what, pairings := range map[string][]pairing{
		"a Kobo that is away":            {{name: "in use", serial: "1", id: "a", made: 1, called: 1, sync: 1, books: 1, goes: stays}},
		"a Kobo that was unpaired":       {{name: "over", serial: "1", id: "a", made: 1, called: 1, sync: 1, over: 100, books: 1, goes: 131}},
		"one that was set up by hand":    {{name: "over", id: "a", made: 1, called: 1, sync: 1, over: 100, books: 1, goes: 131}},
		"one that has called, not more":  {{name: "called", id: "a", made: 1, called: 1, goes: stays}},
		"a line that nobody typed in":    {{name: "shown", made: 100, key: "manual_pair:", goes: 138}},
		"a line of an older version":     {{name: "shown", made: 100, goes: 138}},
		"not finished in the browser":    {{name: "begun", serial: "1", made: 100, key: "pending_pair:", goes: 138}},
		"paired, and then never used":    {{name: "unused", serial: "1", made: 100, goes: 138}},
		"never used, but with a choice":  {{name: "unused", serial: "1", made: 100, books: 1, goes: stays}},
		"paired twice, and never used":   {{name: "first", serial: "1", made: 99, over: 100, goes: 138}, {name: "unused", serial: "1", made: 100, goes: 138}},
		"never used, and both are over":  {{name: "first", serial: "1", made: 99, over: 100, goes: 141}, {name: "unused", serial: "1", made: 100, over: 110, goes: 141}},
		"paired again, and used since":   {{name: "before", serial: "1", id: "a", made: 1, called: 1, sync: 1, over: 100, goes: 131}, {name: "now", serial: "1", id: "a", made: 100, called: 100, sync: 101, books: 1, goes: stays}},
		"paired again, but no answer":    {{name: "before", serial: "1", id: "a", made: 1, called: 1, sync: 1, over: 100, goes: stays}, {name: "now", serial: "1", id: "a", made: 100, called: 100, sync: 100, books: 1, goes: stays}},
		"paired again, not used since":   {{name: "before", serial: "1", id: "a", made: 1, called: 1, sync: 1, over: 100, goes: stays}, {name: "now", serial: "1", made: 100, books: 1, goes: stays}},
		"paired again, called since":     {{name: "before", serial: "1", id: "a", made: 1, called: 1, sync: 1, over: 100, goes: stays}, {name: "now", serial: "1", id: "a", made: 100, called: 100, books: 1, goes: stays}},
		"by hand again, called since":    {{name: "before", id: "a", made: 1, called: 1, sync: 1, over: 100, goes: stays}, {name: "now", id: "a", made: 100, called: 100, books: 1, goes: stays}},
		"by hand, then in the browser":   {{name: "before", id: "a", made: 1, called: 1, sync: 1, over: 100, books: 1, goes: stays}, {name: "now", serial: "1", made: 100, goes: stays}},
		"an empty library, paired again": {{name: "before", serial: "1", id: "a", made: 1, called: 1, sync: 1, over: 100, goes: stays}, {name: "now", serial: "1", made: 100, goes: stays}},
		"another Kobo is not used yet":   {{name: "over", serial: "1", id: "a", made: 1, called: 1, sync: 1, over: 100, books: 1, goes: 131}, {name: "another", serial: "2", made: 100, goes: 138}},
		"another Kobo has called":        {{name: "over", id: "a", made: 1, called: 1, sync: 1, over: 100, books: 1, goes: 131}, {name: "another", id: "b", made: 100, called: 100, goes: stays}},
		"over, and a line shown since":   {{name: "over", id: "a", made: 1, called: 1, sync: 1, over: 100, books: 1, goes: 136}, {name: "shown", made: 128, key: "manual_pair:", goes: 166}},
		"paired again, then over": {{name: "before", serial: "1", id: "a", made: 1, called: 1, sync: 1, over: 100, goes: 151},
			{name: "after", serial: "1", made: 100, over: 120, books: 1, goes: 151}},
	} {
		t.Run(what, func(t *testing.T) {
			l, clock := newTestLib(t)
			begin := l.now()
			day := func(n int) any {
				if n == 0 {
					return nil
				}
				return begin.AddDate(0, 0, n-start).Format(time.RFC3339)
			}
			book := ingest(t, l, epubBook("The Quiet Harbor", uidA, prose(1, 5, nil)), "harbor.epub", OutcomePublished).BookID
			add := func(p pairing) {
				t.Helper()
				addDevice(t, l, p.name)
				_, err := l.S.DB.Exec(`UPDATE devices SET serial = ?2, kobo_device_id = NULLIF(?3, ''), created_at = ?4, bind_deadline = ?5, bound_at = ?6, last_contact_at = ?6, last_sync_at = ?7
					WHERE device_id = ?1`, p.name, p.serial, p.id, day(p.made), day(p.made+7), day(p.called), day(p.sync))
				if err == nil && p.key != "" {
					err = store.KVSet(l.S.DB, p.key+p.name, "1")
				}
				if err != nil {
					t.Fatal(err)
				}
				if p.books > 0 {
					deliver(t, l, p.name, book)
				}
				// Another Kobo has tried it, twice.
				for range 2 {
					if _, err := l.S.DB.Exec(`INSERT INTO events(at, device_id, kind) VALUES (?, ?, 'foreign_device')`, day(p.made), p.name); err != nil {
						t.Fatal(err)
					}
				}
			}
			there := func(name string) (yes bool) {
				t.Helper()
				if err := l.S.DB.QueryRow(`SELECT EXISTS (SELECT 1 FROM devices WHERE device_id = ?)`, name).Scan(&yes); err != nil {
					t.Fatal(err)
				}
				return yes
			}
			gone := map[string]int{}
			for today := start; today <= start+100; today++ {
				for _, p := range pairings {
					if p.made == today || p.made < start && today == start {
						add(p)
					}
					if p.over == today {
						if err := EndPairings(l.S.DB, `device_id = ?1`, p.name, day(today).(string)); err != nil {
							t.Fatal(err)
						}
					}
				}
				clock.advance(time.Minute)
				cleanUp(t, l)
				for _, p := range pairings {
					if p.made <= today && gone[p.name] == 0 && !there(p.name) {
						gone[p.name] = today
					}
				}
				clock.advance(24*time.Hour - time.Minute)
			}
			for _, p := range pairings {
				// A clean-up goes by the time of the one before.
				if d := gone[p.name]; d != p.goes && d != p.goes+1 || d != 0 && p.goes == 0 {
					t.Errorf("%q was deleted on day %d, want %d (0: never)", p.name, d, p.goes)
				}
				// As long as it is there, it is known that another Kobo tried it.
				var tried int
				if err := l.S.DB.QueryRow(`SELECT COUNT(*) FROM events WHERE device_id = ?`, p.name).Scan(&tried); err != nil || tried == 1 != there(p.name) || tried > 1 {
					t.Errorf("%q: %d notes that another Kobo tried it, %v", p.name, tried, err)
				}
			}
			var left string
			if err := l.S.DB.QueryRow(`SELECT COALESCE(group_concat(what), '') FROM (SELECT key AS what FROM kv WHERE key LIKE '%pair:%'
				UNION ALL SELECT device_id FROM device_books WHERE device_id NOT IN (SELECT device_id FROM devices))`).Scan(&left); err != nil || left != "" {
				t.Errorf("left of the others: %q %v", left, err)
			}
		})
	}
}

// blobsOf lists the files that the books in the library need.
func blobsOf(t *testing.T, l *Library) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	books, err := l.Books(nil, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range books {
		revs, err := l.Revisions(b.BookID)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range revs {
			out[r.Source.SHA256], out[r.Artifact.SHA256] = true, true
			if r.Cover != nil {
				out[r.Cover.SHA256] = true
			}
			for _, sp := range r.ContentFingerprint.Spine {
				out[sp.ParagraphHashesBlob] = true
			}
		}
	}
	return out
}

// TestCleanUpWhileAdding: a book may be added again by one program (ebsync
// add) while another (the app) deletes its files. They are then stored again
// before the book is published.
func TestCleanUpWhileAdding(t *testing.T) {
	l, _ := newTestLib(t)
	file := epubBook("Come Back", uidA, prose(90, 3, nil))
	first := ingest(t, l, file, "back.epub", OutcomePublished).BookID
	if err := l.Trash(first, true); err != nil {
		t.Fatal(err)
	}
	added := make(chan *IngestResult, 1)
	err := l.tx(func(tx *sql.Tx) error { // the clean-up of the other program
		go func() {
			res, err := l.Ingest(IngestRequest{Data: file, Filename: "back.epub", ForceNew: true})
			if err != nil {
				t.Error(err)
			}
			added <- res
		}()
		// This one stores the new files, and then waits to publish.
		for before := len(storedFiles(l)); len(storedFiles(l)) == before; {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(100 * time.Millisecond)
		for _, sum := range storedFiles(l) {
			if err := l.S.Blobs.Remove(sum); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	res := <-added
	if res == nil || res.Outcome != OutcomePublished {
		t.Fatalf("%+v", res)
	}
	checkFiles(t, l, "added during a clean-up", res.BookID)
}

// TestCleanUpTriesAgain: a file that cannot be deleted now, as when it is
// open on Windows, keeps its book on the list for the next time.
func TestCleanUpTriesAgain(t *testing.T) {
	l, clock := newTestLib(t)
	var ids []string
	for i, uid := range []string{uidA, uidB} {
		id := ingest(t, l, epubBook(fmt.Sprint("Stubborn Book ", i), uid, prose(uint64(80+i), 3, nil)), "b.epub", OutcomePublished).BookID
		if err := l.Trash(id, true); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	b, err := l.Book(nil, ids[0])
	if err != nil {
		t.Fatal(err)
	}
	// A folder with something in it cannot be deleted like a file.
	p := l.S.Blobs.Path(b.Rec.Artifact.SHA256)
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(p, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	clock.advance(31 * 24 * time.Hour)
	cleanUp(t, l)
	clock.advance(24 * time.Hour)
	if err := l.CleanUp(); err == nil {
		t.Error("no word about a file that could not be deleted")
	}
	if _, err := l.Book(nil, ids[0]); err != nil {
		t.Errorf("the book whose file is left: %v", err)
	}
	if _, err := l.Book(nil, ids[1]); err == nil {
		t.Error("the other book was not deleted")
	}
	if err := os.RemoveAll(p); err != nil {
		t.Fatal(err)
	}
	cleanUp(t, l)
	if _, err := l.Book(nil, ids[0]); err == nil {
		t.Error("the book was not deleted the second time")
	}
	if left := storedFiles(l); len(left) != 0 {
		t.Errorf("%d files left", len(left))
	}
}
