# ebook_sync for developers

How to build ebook_sync, use it from the command line, and how it is made and tested. To use the
app, start with the [README](../README.md). [Is ebook_sync safe for my Kobo?](SAFETY.md) has the
details of what it changes on a Kobo and how to undo it.

Everything here runs against a simulated Kobo and a fake store (see [Verification](#verification)).
The firmware behavior it relies on is listed as open questions in section 9 of the
[plan](PRODUCT_PLAN.md). Check those on a device you can afford to reset before trusting it with
your library.

## Build from source

Building needs the Go version that [go.mod](../go.mod) names, or a newer one; Go 1.21 and later
fetch it by themselves. The build is pure Go (no C compiler), so it cross-compiles for macOS,
Windows and Linux.

```sh
go build -o ebsync ./cmd/ebsync
./ebsync        # starts the hub and opens the app, which takes you through setup
```

Or use the command line:

1. **Pair once over USB.** Connect the Kobo, tap *Connect* on it, then run:

   ```sh
   ./ebsync pair            # or: ./ebsync pair --volume /media/you/KOBOeReader --ip 192.168.1.20
   ```

   This takes a read-only snapshot of the Kobo's library, backs up `.kobo/Kobo/Kobo eReader.conf`
   (on the Kobo and on the computer), and changes one line: `api_endpoint` in
   `[OneStoreServices]`. Only firmware 4.x is accepted without `--force`. Pairing also adds a
   one-page welcome book that tests the whole path.

2. **Run the hub** and eject the Kobo:

   ```sh
   ./ebsync serve
   ```

   It prints a sign-in link for the app (`http://127.0.0.1:28766/?k=…`) and the address the Kobo
   uses. To check that the Kobo can reach your computer, open `http://<that address>:28765/` in
   the Kobo's web browser; it should say "ebook_sync can see this device".

3. **Add books.** Drop files in the app, put them in the Kobo folder (default `~/Books/Kobo`), or
   run `./ebsync add FILE...`. Then tap **Sync** on the Kobo. New books arrive five per Sync, so
   a large batch takes a few taps.

To undo pairing, connect the Kobo again and run `./ebsync unpair`. This restores the settings from
the backup taken before the first pairing. If the backups were deleted, it sets `api_endpoint`
back to `https://storeapi.kobo.com`, the stock value. You can also do that by hand in the conf
file (see [How to undo it](SAFETY.md#how-to-undo-it)).

To run it online, on a home NAS or a server, see [Run ebook_sync online](ONLINE.md): `ebsync host`
runs the app and the Kobo's sync endpoint on one port, at an https address, behind a password.
The container image is `ghcr.io/jonathanjiwu/ebook_sync`, for x86-64 and ARM, from version 1.1.0.

## What it does

- **Formats.** EPUB 2/3, TXT (encoding detection that asks when it is not sure, reflow of
  hard-wrapped lines, verse, English and Chinese chapter headings) and Kindle books are converted
  to KEPUB, with an EPUB option per book for the Adobe renderer. Fixed-layout books stay EPUB.
  A chapter whose letters are UTF-8 is read as UTF-8, whatever it says about itself. Only for
  the others does the encoding that it names count.
  Kindle books are MOBI 6 or KF8 (AZW3) inside, whatever the file's name says. Of a file that
  holds both, the KF8 half is used. Their own list of contents is used. If it leaves out most of
  the headings, they are added to it, and one that is missing or damaged is made of them. KFX,
  Topaz, PalmDOC and Print Replica files (a PDF inside) are named and refused.
- **Safety.** DRM-protected files are rejected with a message (Adobe, encrypted content, DRM
  MOBI and KFX); font obfuscation is allowed. Zip limits (size, entry count, compression ratio, path
  traversal), XML parsing without external entities, and a sanitizer that removes scripts, event
  handlers and remote resources.
- **Identity and updates.** A book keeps one ID across editions: by its identifier, then content
  fingerprints, then title and author. A changed edition becomes a new revision of the same Kobo
  entry rather than a duplicate. Updates that change the chapter you are reading are held (by
  default) until you choose to send them. Every revision is kept; **rollback** republishes an
  earlier one. Ambiguous matches ask you: update this book, or add a separate one?
- **Better conversions.** Each revision records the version of the converter that made its file
  (`pipeline.Version`). Raise it with every release that converts a book differently. Books in a
  library keep their files, so that a new version of ebook_sync never sends a whole library again;
  the app offers *Convert again* for each book that an earlier version converted, and sends the new
  file as an update.
- **Sync.** The hub answers the Kobo's sync API itself and forwards everything else to the Kobo
  store with the Kobo's own credentials. Changes go out in small acknowledged batches, so a lost
  response or an interrupted download is repaired on the next Sync and nothing is announced twice.
  Reading status from the Kobo is mirrored, which is how the hub knows what you are reading.
- **Delete.** Deleting on the computer removes the book from the Kobo at the next Sync. It can be
  restored for 30 days; then its files and details are deleted for good. Removing it on the Kobo
  is respected: it is not sent again unless you choose "Send again".

## Commands

| Command | What it does |
|---|---|
| `ebsync` | What double-clicking runs: `serve --open`, or, if the hub is already running, open its app |
| `ebsync serve [--folder DIR] [--port N] [--ui-port N] [--no-watch] [--open] [-v]` | Run the Kobo endpoint, the app and the folder watcher |
| `ebsync host [--public-url URL] [--listen ADDR] [-v]` | Run online: the app, behind `EBSYNC_PASSWORD`, and the Kobo endpoint on one port, at `EBSYNC_PUBLIC_URL` ([ONLINE.md](ONLINE.md)) |
| `ebsync pair [--volume DIR] [--ip ADDR] [--force]` / `unpair [--volume DIR]` | Point a USB-connected Kobo at this computer, or restore it |
| `ebsync add FILE...` / `resolve INTAKE_ID new\|update\|dismiss\|encoding:NAME` | Add books; answer a question about one |
| `ebsync list` / `show BOOK` | The library; one book's revisions and delivery status per Kobo |
| `ebsync rm [--yes] BOOK` / `restore BOOK` / `rollback BOOK REV` | Trash, restore, republish an earlier revision |
| `ebsync convert FILE [-o OUT] [--epub] [--encoding NAME]` | Convert one file without adding it. The new book goes next to the old one; a file that is already there is replaced only when `-o` names it |
| `ebsync devices` / `doctor` | Paired Kobos; a check of ports, addresses, the store and connected Kobos |
| `ebsync recover` | Put the newest daily copy of a damaged library's database in its place ([below](#backups-and-a-damaged-library)) |
| `ebsync version` / `help` | The version; the list of commands |

`BOOK` is a book ID or a unique prefix of one. `--data DIR` (or `EBSYNC_DATA`) selects the data
directory. `EBSYNC_ADDRESS` (IPv4 addresses separated by commas) replaces the addresses the hub
detects for this computer, for networks where it picks the wrong one. With `EBSYNC_NO_BROWSER=1`
it does not open the browser or the file manager, and shows the link or the folder instead.

## Data and configuration

The data directory is `~/.local/share/ebook_sync` on Linux (`$XDG_DATA_HOME` if set),
`~/Library/Application Support/ebook_sync` on macOS, and `%LOCALAPPDATA%\ebook_sync` on Windows.
It holds:

| Path | Contents |
|---|---|
| `library.db` | SQLite (WAL): books, revisions, devices, sync ledger, reading states, events |
| `library.lock` | Empty, and locked while a hub serves the library (`store.Lock`). A second hub waits half a minute for it, then gives up; `ebsync recover` does not wait. The other commands work beside a running hub |
| `blobs/sha256/` | Content-addressed sources, artifacts and covers; never modified in place |
| `library-copies/` | A copy of `library.db` from each of the last seven days ebook_sync ran ([below](#backups-and-a-damaged-library)) |
| `library-damaged-<time>/` | A damaged `library.db` that a copy replaced; it can be deleted |
| `config.json` | Settings, below |
| `ui-secret` | The app's sign-in secret (mode 0600) |
| `ebsync.log`, `ebsync.log.1` | The hub's log, and the one before: it starts afresh after 15 days or 4 MB. Online, the log goes to the console instead |
| `backups/<serial>/` | The Kobo's conf before each pairing. Up to 1.1.0 also a copy of its database, `KoboReader-<time>.sqlite`, which nothing uses: it can be deleted |

While it runs, the hub looks after this folder, at its start and once a day (`hub/care.go`). It
copies the database, and deletes for good what is over: books whose 30 days in the Trash have
passed, with their files, titles and history; events, sync batches and records of added files
older than 30 days; pairings that ended 30 days ago, or that could no longer be used by then and
never were; and files that were left half-written. A pairing that ended stays longer if a newer one
may be of the same Kobo and no Sync with that has had an answer yet: the old one knows what is on
the Kobo. The last event about a second Kobo that used a pairing stays with that pairing: unpairing
asks for it. The clean-up goes by the time of the one on the day before, so that a clock that is
wrong on one day deletes nothing early. Of a deleted book only the ID stays, so that a Kobo that was
away for months still removes it. Its details are also in the daily copies until those are replaced.

### Backups, and a damaged library

Back up the whole data directory. It is safe to copy while ebook_sync runs: `library.db` may then
be copied half-changed, but the copies in `library-copies/` and the files in `blobs/` never change
once they are written.

The hub checks the database each time it opens it (`PRAGMA integrity_check`), and does not start
with a damaged one, or with none when there are copies of it. The newest copy that is whole then
takes its place (one with a date still to come counts as the oldest: the clock was wrong that day):

- double-clicked on Windows, ebook_sync asks first;
- from a command line, run `ebsync recover` (with `--data DIR` if you use it);
- a server (`ebsync host`) does it by itself, and says so in Activity.

What changed after that copy is lost: at most a day, if ebook_sync ran the day before. Books in
the Kobo folder are added again by themselves; the others have to be added again. A library gives
the same file the same book ID (`library.newBookID`), so a Kobo that has such a book keeps it. Only
one that had been updated from a newer file since may then be on the Kobo twice. A Kobo that was
paired later has to be paired again. The damaged database is kept in `library-damaged-<time>/`.
`ebsync recover` changes nothing while the library is whole, or in use by a hub.

The hub also checks a book's file each time a Kobo or a browser downloads it. A file that is
damaged or missing is made again from the book's original, and the download goes on. If this
version of ebook_sync makes a different file from it than the one before did, the download fails
once, and the Kobo gets the new file as an update at the next Sync. If the original is damaged too,
Activity says so: adding the book again repairs both. Damaged files stay in `blobs/tmp/` for 30
days.

The app warns when less than 100 MB are left on the disk with the library. A full disk loses
nothing: what cannot be saved is refused with that reason, books in the library can still be
downloaded, and a Sync that has something new to send fails until there is room.

### The Kobo folder

The hub watches `kobo_folder` and its subfolders (`internal/watch`), and also looks through them
every minute. It adds a new or changed file once that has been the same for two seconds. The folder
can be a link to another one; links to folders inside it are not followed.

- **A file that cannot be added** is listed in the app, with the reason, until it is fixed,
  removed or hidden with *OK*. The Kobo's other formats (PDF, CBZ, CBR) are listed too. When the
  converter's version has changed, such files are tried once more: it may read them now.
- **A file that cannot be read or saved now**, because another program still writes it or the disk
  is full, is tried again: after 5 seconds, then with pauses that double, up to an hour.
- **If the program dies while it adds a file**, it tries that file once more at the next start. After
  the second time it leaves the file alone, so that no file can keep it from starting.
- **Deleting a file** does not delete its book: the app asks. It does not ask when the file was
  moved or renamed inside the folder, or when a copy of it is still there.
- **If the folder cannot be opened**, because its drive or network folder is not there, the app says
  so. No book counts as removed then, and the hub tries again every minute.

### Settings

`config.json` (written with defaults on first run):

| Key | Default | Meaning |
|---|---|---|
| `kobo_folder` | `~/Books/Kobo` | Folder watched for new and changed books |
| `gateway_port` | `28765` | Port the Kobo connects to (all interfaces) |
| `ui_port` | `28766` | Port of the app (127.0.0.1 only) |
| `upstream` | `https://storeapi.kobo.com` | The Kobo store, for everything that is not a hub book |
| `new_book_cap` | `5` | New books per Sync |
| `social_enabled` | `true` | `IsSocialEnabled` in entitlements (plan [H8]) |
| `watch_folder`, `welcome_book` | `true` | Watch `kobo_folder`; add the welcome book when pairing |

## Security notes

- **The Kobo endpoint is plain HTTP on your local network** (the Kobo is not given a certificate
  in this phase). Its URL carries a 256-bit token. The hub stores only the token's SHA-256 and
  binds it to the first Kobo that uses it (`X-Kobo-Deviceid`, within 7 days of pairing). Pairing
  again revokes the old token, at the latest when the Kobo calls with the new one; the new pairing
  takes over what the old one knew about the Kobo (`library.TakeOver`). It is the same Kobo if the
  serial number is the same or, where a setting that was typed in by hand leaves that unknown, the
  `X-Kobo-Deviceid`. Someone who records the network's traffic can read the token, the books, and
  the Kobo's sign-in to the store, which passes through the hub (plan section 7.2, T2). So use it
  on a network you trust ([SAFETY.md](SAFETY.md#what-can-still-go-wrong) tells users); HTTPS is a
  later phase (AT-30). `ebsync host` has https.
- **Store traffic** is forwarded to the store unchanged. The hub does not store or log the Kobo's
  store credentials. Hub book IDs are removed from analytics and collection requests before they
  are forwarded, so the store does not learn about your own books from these. Highlights and notes
  do not pass through the hub: the Kobo sends them to `reading_services_host`, which stays at
  Kobo's own server ([SAFETY.md](SAFETY.md#what-can-still-go-wrong); plan T8 and [H12]).
- **The app** listens on 127.0.0.1 only, and only answers requests whose `Host` is a loopback name
  (against DNS rebinding). It needs the sign-in cookie (HttpOnly, SameSite=Strict); changes need
  an `X-EBS` header and a same-origin `Origin` (against CSRF). It is served with a strict
  Content-Security-Policy and writes book-supplied text with `textContent` only.
- **Online** (`ebsync host`), the app and the Kobo endpoint share one https address, and the app
  needs a password of 12 characters or more, with a limit on wrong guesses.
  [Security](ONLINE.md#security) in the online guide has the details.
- **The log of requests** (`ebsync serve -v`, `ebsync host -v`) names the path, but neither the
  Kobo's token nor what follows a `?`.

## Architecture

```
Kobo (stock firmware) ──HTTP, LAN──▶ gateway :28765 ──HTTPS──▶ Kobo store (everything else)
                                        │  sync batches, downloads, covers, reading state
                                        ▼
browser ──127.0.0.1:28766──▶ web ──▶ library ◀── watch (Kobo folder)
                                        │  identity, revisions, policies, ledger
                                        ▼
                           pipeline ──▶ store (SQLite + content-addressed blobs)
              epub · txt · mobi · cover · imaging
```

| Package | Role |
|---|---|
| `cmd/ebsync` | The program: the app launcher (no command) and the command-line tool |
| `internal/hub` | Configuration, data directory, servers, pairing workflow |
| `internal/gateway` | The Kobo sync API: initialization, sync tokens and batches, downloads, covers, state, store passthrough |
| `internal/library` | Ingest and identity resolution, revisions, delivery policies, rollback, trash, per-device ledger |
| `internal/pipeline` | Sniffing, the safety gate and DRM check, metadata, covers, building the artifact |
| `internal/epub`, `txt`, `mobi` | EPUB reading, sanitizing, KEPUB conversion and diffs; TXT and MOBI conversion |
| `internal/cover`, `imaging` | Cover normalization and generation, resizing |
| `internal/store`, `jcs`, `model` | SQLite and blob storage; canonical JSON; the record types of the [schemas](schemas/) |
| `internal/pairing`, `watch`, `web` | Pairing (over USB, or planned for the browser); the folder watcher; the app, local or online behind a password (installable on a phone, with a share target) |
| `internal/desktop` | Opening the app in the browser and folders in the file manager |
| `internal/kobosim`, `testbooks`, `schematest` | Test support: a simulated Kobo and store (and the `kobosim` command), generated books (`mkfixtures`), schema validation |
| `third_party/kepubify-html` | A copy of kepubify's HTML parser with limits, so that a crafted chapter cannot stop the program ([why and what](../third_party/kepubify-html/README.md)) |
| `e2e/`, `build/windows/`, `scripts/` | Browser tests; the Windows icon, manifest and version template; the release build, the version main is to be released as (`release-version.sh`) and the release's Windows smoke test, the app's icons (`app-icons.js`) and the README's screenshots (`readme-shots.js`, into `docs/images/`) |
| `Dockerfile`, `deploy/`, `fly.toml` | The container image for running online, and how to run it: on a NAS with Tailscale Funnel, with Caddy, on Fly.io |

## Verification

```sh
go test ./...                  # unit, simulated-device and end-to-end tests
go test -race ./...            # the same under the race detector
GOARCH=386 go test ./...       # the same as a 32-bit program, on an x86-64 computer
```

The simulated Kobo (`internal/kobosim`) behaves the way the plan assumes Nickel does: it upserts
entitlements by ID, drops a downloaded copy when the download URL changes, and removes books
marked `IsRemoved`. It is also as strict as Nickel is reported to be: it refuses a reply without a
`Content-Length`, and a download whose length is not the size it was told. A test passing
therefore shows that the hub keeps its side of the protocol consistent. It does not show that a
real Kobo behaves this way; that is what the plan's Phase 0 is for. Records and manifests are
validated against the JSON Schemas in the tests.

**Hostile and damaged files.** A book comes from anywhere, and ebook_sync reads each file in the
Kobo folder by itself. So every reader has tests with files made to break it (`TestHostile…` in
`epub`, `mobi`, `txt` and `pipeline`): bombs, loops, wrong sizes, deep nesting, a million of
everything. They check that a file is converted or refused with a reason, in little time and
memory (`testbooks.Within`, `testbooks.PeakMB`). Should a reader fail all the same, only that book
is refused (`pipeline.guarded`), and a file that ends the program is left alone at the third start
([the Kobo folder](#the-kobo-folder)).

Fuzzing looks for what nobody thought of. CI does not do it: after changing a reader, run its
target for ten minutes or more.

```sh
fuzz() { go test "./internal/$1/" -run '^$' -fuzz "^$2\$" -fuzztime "${3:-10m}" -fuzzminimizetime 5x; }
fuzz epub FuzzSanitizeDoc        # the cleaning of a chapter
fuzz pipeline FuzzEPUBChapter    # a whole book around a chapter
fuzz pipeline FuzzAnalyze        # any file
fuzz mobi FuzzConvert            # Kindle files
fuzz mobi FuzzPages              # the pages of a KF8 (AZW3) book
fuzz txt FuzzConvert             # text files
fuzz imaging FuzzTidy            # pictures
fuzz pairing FuzzSetKeys         # the Kobo's settings file
```

An input that fails is kept in `testdata/fuzz`. Make it a case of the tests, next to the others of
its kind, and delete the file. A run that ends with "context deadline exceeded" and no such file
was only cut off by its end.

**Valid EPUBs.** Books made from text and Kindle files become EPUB 3. EPUBCheck, the checker of the
W3C, finds nothing wrong with those made from text files and hardly anything with those from KF8
files. After changing how a book is written (`epub.Generate`) or a reader, look again at a few:

```sh
ebsync convert --epub -o book.epub book.txt && epubcheck book.epub
```

Two kinds of complaints are meant to stay: old markup such as `align` and `font` in books from
older Kindle files, which is how those books were written, and the `properties` of an EPUB 2 book's
cover, by which a Kobo finds it.

The settings-file editor (`internal/pairing`) is checked against `qt521_test.go`, a
statement-by-statement port of how Qt 5.2.1's `QSettings`, which the Kobo uses, reads an INI file.
`TestQtReading` runs both on files that are easy to read wrong. `FuzzSetKeys` checks, on generated
files, that ebook_sync reads every file it accepts as Qt does, and that an edit it would write
changes on the Kobo only the keys it means to. It ran for 15 minutes (21 million files) without a
failure after the last change to the editor.

The tests in `cmd/ebsync` run the program itself: the library commands, pairing, a start as by
double-clicking, a second start, a port in use, and the recovery of a damaged library.
`TestKilled` kills it again and again while it adds books and a Kobo syncs. `TestUpgrade` opens a
library that 1.1.0 made: keep it passing, and add a library of each version that changes the
database (`internal/store`).

**Browser tests.** `e2e/ui.test.js` builds `ebsync`, starts it the way double-clicking does, and
drives the app in Chromium while `kobosim` plays the Kobo and a stand-in plays the store: setup
and pairing over USB, a first Sync while the store is unreachable, the first Sync, adding books
(file chooser, drag and drop, the watched folder), files that cannot be added, batches, editing,
converting again, held updates, questions about a book, delete and restore, a book removed on the
Kobo, settings, many changes at once, the keyboard alone, light, dark and narrow windows, a hub
that stops and comes back, a second start, and unpairing, after which the Kobo's settings file
must be byte for byte what it was. `e2e/online.test.js` does the same for `ebsync host`: the
password, pairing from the browser (with the browser's private file system standing in for the
Kobo's drive), a Sync through the public address, adding a book, installing the app (Chrome's own
check) and sharing books to it (posted as Android posts them, including while signed out and with
no service worker), the check of the address, unpairing, and a phone-sized window.

Both look at each page they reach for barriers (`e2e/accessible.js`): axe-core's rules for WCAG
2.2, A and AA, in light and in dark, and what those leave out: the contrast of fields, that the
focus is always visible, and that nothing is cut in a window 320 pixels wide or with wide text
spacing. How the app sounds in a screen reader takes a person; nobody has tried yet. They need
Node 22:

```sh
cd e2e && npm ci && npx playwright install chromium && npm test
```

They use Chromium only. Before 1.2.0 the main steps, and the same look for barriers, were also gone
through in Firefox 162 and in WebKitGTK 2.52 (the engine of Safari, on Linux), at home and online.
Do that again after larger changes to the page. Safari itself, and phones, are still to be tried.

`scripts/readme-shots.js` takes the README's screenshots the same way, with the sample books the
tests use. Run it from the repository root after changing how the app looks:
`node scripts/readme-shots.js`.

**CI** (`.github/workflows/ci.yml`) runs `go vet` and the tests on Linux, Windows and macOS (on an
ARM processor), the race detector and a 32-bit build on Linux, and the browser tests on Linux and
Windows. It builds the container image and starts it as a host would, and builds the Windows
release zip and runs it on Windows with `scripts/smoke-windows.ps1`. CI does not test on ARM Linux,
the processor of many home servers. Before 1.2.0, all Go tests passed there on an emulated 64-bit and
32-bit processor (`GOARCH=arm64 go test ./...` with QEMU), once the time limits for hostile books were
raised tenfold (`testbooks.Within`): the emulation is that slow.

**Known vulnerabilities** (`.github/workflows/vulnerabilities.yml`) asks every Monday, and when a
version in `go.mod` changes, whether ebook_sync uses code with a published security hole. If it
fails, update Go (the `go` line in `go.mod`) or the library. GitHub switches such weekly runs off
when a public repository has had no activity for 60 days, so look at the workflow's page before a
release: it can start a run, and switch the weekly ones on again.

**Licenses of what is inside.** `THIRD-PARTY-NOTICES.txt` has the licenses of the components that
are part of the program; it goes into the Windows zip and the container image. `TestNotices` fails
when it does not match `go.mod` any more. After updating a component, write it anew with
`go test ./cmd/ebsync -run TestNotices -update`, and look at what changed.

**Releases.** `scripts/release-windows.sh VERSION` builds `dist/ebook_sync-VERSION-windows-x64.zip`
(the program with the icon, version information and manifest from `build/windows/`, the Windows
README and the licenses) and `dist/SHA256SUMS.txt`. VERSION looks like `1.2.3`, or `1.2.3-rc.1`
for a pre-release. It needs MinGW's `windres`, and the build is reproducible: the same commit,
`v` tag, Go version and VERSION give the same zip. The tag counts because Go writes the module
version into the program from git: `v1.2.3` on a commit tagged `v1.2.3`, and otherwise a
pseudo-version made from the commit's time and hash. So a zip built before its tag was pushed,
or in a clone without tags, differs from the released one. To check a release, build it after
`git checkout vVERSION`.

To publish a release, write its notes in `docs/releases/vVERSION.md` and merge them into main.
That is all. Notes under another name, such as `draft-VERSION.md`, publish nothing: rename the file
when the version is to come out. On main, CI takes the newest version that has notes and no tag yet
(`scripts/release-version.sh`), runs every test, builds the zip as the tag `vVERSION` would,
runs it on Windows, pushes the container image for x86-64, arm64 and arm/v7 to
`ghcr.io/<owner>/ebook_sync` (tagged `VERSION`, and `latest` unless it is a pre-release), and
then publishes the GitHub release with the zip and the notes, which tags the tested commit. If
anything fails, nothing is released, and the next push to main tries again. The CI of a branch
or pull request that brings new notes says which version merging it releases. Pushing the tag
`vVERSION` yourself, or publishing a release by hand on github.com for a new tag `vVERSION`,
works too: CI adds the zip to it once the tests pass.

A NAS downloads the image without signing in, so CI checks that it can, and warns if not. The
first image, of 1.1.0, came out public. GitHub's documentation says new packages are private,
and only the package's page on github.com can change that: *Packages* on the owner's profile,
then the package, *Package settings*, *Change visibility*, *Public*.

Release tags must start with `v`. CI fails on any other tag, such as `1.0`, and on a `v` tag
whose VERSION the script refuses, such as `v1.0`, with an error that says how to fix it: edit
the release on github.com and change its tag to `vVERSION`.

What only a real Kobo can show is listed, step by step, in [KOBO_TEST.md](KOBO_TEST.md).

| Plan acceptance test | Covered by | How far |
|---|---|---|
| AT-01 Onboarding | `hub.TestPairSyncUnpair`, `pairing.TestPairAndUnpair`, `e2e/ui.test.js` | Simulated: one `api_endpoint`, backups on both sides, first Sync delivers the welcome book; the app's setup steps in a browser |
| AT-02 Endpoint persistence | none | Needs hardware |
| AT-03 First EPUB | `gateway.TestFirstSync`, `pipeline.TestEPUBPipeline` | Simulated; timings and the kepub renderer need hardware |
| AT-04 TXT in Windows-1252 | `txt.TestWesternBook`, `pipeline.TestTXT` | Covered, except on a Kobo |
| AT-05 TXT in GB18030 | `txt.TestChineseBook` | Covered, except on a Kobo |
| AT-06 MOBI | `pipeline.TestMOBI`, `pipeline.TestKF8`, `mobi.TestHybrid`, `mobi.TestLinks`, `mobi.TestContents`, `mobi.TestKF8Links` | Covered, except on a Kobo. Ten KF8 books from Project Gutenberg, compared by hand with their EPUB editions, have the same text, contents and links |
| AT-07 DRM | `epub.TestCopyProtection`, `epub.TestRejections`, `pipeline.TestMOBI` | Synthetic DRM files; no real protected files |
| AT-08 Batch | `gateway.TestNewBookCap` | Simulated |
| AT-09 Update unopened (U2) | `gateway.TestUpdateUnopenedBook` | Simulated |
| AT-10/11 Update mid-read | `gateway.TestHoldWhileReading`, `library.TestDeliveryPolicies` | Simulated hold logic; annotations and position need hardware |
| AT-12 Interrupted download | `gateway.TestInterruptedDownload` | Simulated |
| AT-13 Lost responses | `gateway.TestLostResponses`, `gateway.TestLostUpdate`, `gateway.TestLostConfirmation` | Simulated |
| AT-14 Delete from computer | `gateway.TestDeleteAndRestore` | Simulated; whether the file leaves the Kobo's storage is [H13] |
| AT-15 Remove on the Kobo | `gateway.TestRemoveOnKobo`, `gateway.TestDeleteAnswers200` | Simulated |
| AT-16 Hub offline | `gateway.TestHubOffline`, `gateway.TestStoreOutageAndAuthExpiry`, `gateway.TestFirstSyncNeedsTheStore` | Simulated |
| AT-17 Firewall | none | Not implemented |
| AT-18 Malformed corpus | `epub.TestRejections`, `epub.TestXXEIgnored`, `epub.TestSanitize`, `epub.TestXHTML`, fuzz targets | Partial: no 200-file corpus yet |
| AT-19 Battery | none | Needs hardware |
| AT-20 Crash safety | `main.TestKilled`, `store.TestSavedForGood` | The real program is killed while it adds books and while a simulated Kobo syncs, on simulated slow disks too (30 to 60 ms for each time it waits for the disk). A power cut right after a book was added was tried by hand on ext4, XFS and btrfs disks: nothing was lost in 18 tries |
| AT-24 Rollback | `library.TestEditRollbackTrash`, `web.TestUploadAndActions` | Simulated |
| AT-25 Device reset | `gateway.TestDeviceReset` | Simulated |
| AT-26 IP drift | `web.TestPairingEndpoints`, `hub.TestPairAgain` | Partial: the app warns when this computer's address changes and offers pairing again over USB, which changes nothing else on the Kobo |

## Known limitations and differences from the plan

- A local web app, opened by double-clicking the program, instead of the desktop app in the plan:
  no installer, tray icon or start at sign-in (README-Windows.txt explains a Startup shortcut),
  and the Windows program is not code-signed. Pairing does not eject the Kobo for you.
- Each sync response carries either one hub batch or one page from the store, never both. The
  plan (section 5.6, step 3) merges them into one response.
- When the Kobo downloads a book, or tells the place in it, that is taken as proof that a new book
  has arrived, though the Kobo did not confirm it. The plan (section 5.6) takes it as proof of an
  update, too. But the person may go on with the version from before, and the update would never
  come. So an update counts once the Kobo has confirmed it, or has all of the new file.
- A Sync can break off after a page has reached the Kobo and before the Kobo has confirmed it. A new
  book on that page, if it is deleted or taken off in the app before the next Sync, stays on the
  Kobo until it is removed there.
- Device HMAC keys are kept in the SQLite database, not the OS keychain (plan section 7.3), and
  the pairing token cannot be shown again: pair again to get a new one.
- KF8 files are read by ebook_sync itself (`internal/mobi`), not by libmobi in a process of its
  own (plan section 4.8). A crash in it is caught like one anywhere in the pipeline.
- On Windows computers whose processor has AMX (new servers), Go cannot catch every use of a nil
  pointer: the program can end instead (https://go.dev/issue/81238). The pipeline makes sure of
  the room that Go needs there (`withRoom` in `internal/pipeline`); the rest of the program does
  not. No such fault is known in either.
- Some limits are not those of the plan (section 4.3): a Kindle file may have 300 MB instead of
  100, a description 8,000 characters instead of 4,000, and a chapter 250,000 elements instead of
  50,000. The text and drawings of a book may have 128 MB together. A server with little memory
  takes less ([ONLINE.md](ONLINE.md#on-flyio)).
- A server with 512 MB of memory can still run out of it: on a progressive JPEG of some 40
  megapixels, or when two books near its limit are added at once. It starts again, and only what
  was being added is missing.
- In a text file, headings such as "Chapter 1" count as chapters however short these are; the
  plan's test for plausible chapters (section 4.7) is only made for numbers on their own lines.
- In a Chinese text file with fewer than 20 characters on a line, the lines are not joined to
  paragraphs, and page numbers become headings.
- A text file's language is not detected (section 4.7): the book says English, and the app has no
  field for it. Project Gutenberg's license stays where the file has it.
- Kindle dictionaries and periodicals are converted like books; the plan refuses them (section
  4.8). A dictionary has its text, but no lookup.
- A picture that a chapter shows with `<object>` instead of `<img>` is left out. None of the books
  used for testing has one.
- The cover that is drawn for a book without one (section 4.10) names no series, and shows only
  Latin, Greek and Cyrillic letters, which are those of the built-in fonts. Of a title in another
  script it shows nothing.
- A drawing whose elements all have a prefix (`<svg:svg>`) can lose its proportions, because
  kepubify's parser writes `viewBox` in small letters there.
- A Kobo may hide the highlights in a chapter that does not begin its page: its entry in the list
  of contents needs a `#place` then (`leadsTo` in `internal/epub/contents.go`). Splitting such
  pages would help; [H12] and step 15 of [KOBO_TEST.md](KOBO_TEST.md) come first. The same goes for
  the rare book whose chapters are outside the folder of its package document.
- Titles that differ only in a number ("Book 1", "Book 2") are never offered as possible
  duplicates.
- Oversized XHTML files are not split; external links are kept; sort titles use the
  "Title, The" form; sync responses are not gzip-compressed.
- After a Kobo was paired again, the books whose files it has are not announced once more, so that
  none arrives twice. If such a file is removed on the Kobo later, but not the book, the Kobo needs
  the file's new address to download it again. The book's details have it
  (`GET /v1/library/{id}/metadata`), and a Kobo Libra Colour was seen asking for them right before
  a download. Whether a Libra 2 does so too is open: step 17 of [KOBO_TEST.md](KOBO_TEST.md) tries
  it, and says what to do if not.
- The download formats sent for fixed-layout books ([H8]) are a best guess. Kobo collections that
  include hub books may not keep them ([H]).
- A Kobo's first Sync needs the Kobo store: until the hub has its settings list once, it answers
  the Kobo's Initialization with 503 rather than make one up ([H14]). After that, hub books sync
  while the store is down.
- Every version of a book in the library is kept, with its files. (The plan keeps the last 5, or
  90 days of them.)
- An update held back while you read goes out after 21 days without reading, not after 14
  (section 5.4, CR3).
- No version is withdrawn by itself (section 5.4) when its downloads keep breaking off. The app
  says so, and an earlier version can be restored by hand.
- Requests with a wrong token are refused, but neither counted nor slowed down (section 7.2, T5
  and T6): a token has 256 bits. Wrong passwords for the online app are.
- Online, pairing from the browser needs Chrome or Edge (other browsers show the line to type
  in), and a library cannot yet be moved into a volume on Fly.io or Railway.
- Sharing books to the installed app works on Android, not on an iPhone or iPad (iOS does not
  let web apps receive shares), and is not yet tested on a real phone: the tests post the books
  as Android's Share menu does.
- Not implemented yet: endpoint-reset alerts (AT-27), firewall checks (AT-17), a log of the
  requests and fields that ebook_sync does not know, as a sign that Kobo changed its sync (`-v`
  logs every request), a switch that only passes on what the Kobo asks the store (unpair instead),
  keeping a Kobo syncing when this computer's address changes (the app only warns; AT-26),
  trusted-network detection, merging and splitting books, watching `~/Downloads`, and the Phase 2
  and 3 features (automatic re-download, quick-send, highlight export). Running online (`ebsync
  host`) stands in for the plan's HTTPS endpoint and relay.

## Documents

| Document | What it covers |
|---|---|
| [`README.md`](../README.md) | What ebook_sync is, and how to set it up and use it |
| [`SECURITY.md`](../SECURITY.md) | How to report a security problem, and what is already known |
| [`docs/SAFETY.md`](SAFETY.md) | What ebook_sync changes on a Kobo, how it checks its work, what can still go wrong, how to undo it, and how to recover a Kobo |
| [`docs/KOBO_TEST.md`](KOBO_TEST.md) | The first tries with a real Kobo: what to do, what should happen, and what to write down |
| [`docs/ONLINE.md`](ONLINE.md) | Running ebook_sync online: on a home NAS with Tailscale Funnel, with a domain name and Caddy, on Fly.io or Railway; pairing from the browser, using it on a phone, the address check, security, moving from the Windows app |
| [`docs/PRODUCT_PLAN.md`](PRODUCT_PLAN.md) | Product and software plan: scope, UX, architecture, format pipeline, update protocol, failure modes, security, milestones and hardware acceptance tests, and the firmware questions to answer first |
| [`docs/releases/`](releases/) | Release notes, one file per version tag, which CI publishes with the release. Those of a version that is not out yet are called `draft-VERSION.md` |
| [`docs/schemas/`](schemas/) | JSON Schemas (2020-12) for the library manifest and the book revision record; `check_schemas.py` validates the examples (needs `pip install "jsonschema>=4.18"`) |
