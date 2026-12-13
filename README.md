# ebook_sync

Send DRM-free `.epub`, `.txt` and `.mobi` books from your computer to a Kobo Libra 2 over Wi-Fi,
and update them in place, on stock firmware. One USB session points the Kobo's sync endpoint at
your computer. After that, the Kobo's own **Sync** button brings new books, updated editions and
deletions, under stable IDs, while store purchases keep syncing as before. It can also run
online, on a home NAS or a small server: the Kobo then syncs from anywhere, with your computer
off (see [Run ebook_sync online](docs/ONLINE.md)).

**Status: not yet tested on a real Kobo.** Version 1.0.1 for Windows is on the
[Releases](https://github.com/JonathanJiWu/ebook_sync/releases) page. Everything below runs
against a simulated Kobo and a fake store (see [Verification](#verification)). The firmware
behavior it relies on is listed as open questions in section 9 of the [plan](docs/PRODUCT_PLAN.md).
Check those on a device you can afford to reset before trusting it with your library.
[Is it safe for my Kobo?](#is-it-safe-for-my-kobo) says what ebook_sync changes, how to undo it,
and how to recover a Kobo. Not affiliated with Rakuten Kobo.

## Quick start

### Windows

Download `ebook_sync-<version>-windows-x64.zip` from
[Releases](https://github.com/JonathanJiWu/ebook_sync/releases), extract it, and double-click
`ebsync.exe`. The app opens in your browser and takes you through setup: connect the Kobo by USB
and tap *Connect* on it, click **Find my Kobo** and **Pair this Kobo**, then eject the Kobo and tap
**Sync** on it. The program is not signed, so SmartScreen may ask first (*More info*, *Run
anyway*). When Windows asks about the network, allow ebsync on private networks: that is how the
Kobo reaches your computer. `README-Windows.txt` in the zip has the rest.

### Online, on a home NAS or a server

`ebsync host` runs the app and the Kobo's sync endpoint on one port, at an https address, behind
a password: you add books from any browser, and the Kobo syncs wherever it has internet. You pair
the Kobo from Chrome or Edge. On an Android phone, install the app from Chrome, and share books
to it from other apps: *Share*, then *ebook_sync*. [Run ebook_sync online](docs/ONLINE.md) has
the steps for a home NAS (with [Tailscale Funnel](https://tailscale.com/kb/1223/funnel): nothing
to open on your router), a server with a domain name, Fly.io and Railway. The container image is
`ghcr.io/jonathanjiwu/ebook_sync`, for x86-64 and ARM, from version 1.1.0.

### From source, on any system

Building needs Go 1.26. The build is pure Go (no C compiler), so it cross-compiles for macOS,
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
file (see [How to undo it](#how-to-undo-it)).

## Is it safe for my Kobo?

No one can promise that without trying it on a real Kobo, and ebook_sync has not been tried on
one yet. What can be said: it changes one line in one settings file, keeps copies of that file,
and leaves alone any file it does not fully understand. We found no report of a Kobo that stopped
starting because a tool changed this line, though calibre-web, Komga, Kavita, BookLore and
Calibre-Web-Automated all change it. The known ways to make a Kobo unusable are a bad firmware
file, a bad firmware update and, rarely, a bad book.

### What changes on the Kobo

- **Over USB, one line.** `api_endpoint` in the `[OneStoreServices]` section of
  `.kobo/Kobo/Kobo eReader.conf` changes from `https://storeapi.kobo.com` to this computer's
  address. Copies of the file go next to it (`Kobo eReader.conf.ebsync-<time>`) and into the
  data folder on the computer. To count your books, ebook_sync copies the Kobo's library database
  to the computer and reads only the copy.
- **Never written:** the Kobo's database, its firmware, and `.kobo/KoboRoot.tgz` or the other
  files the Kobo installs updates from.
- **Over Wi-Fi,** the Kobo then syncs through ebook_sync. ebook_sync answers for its own books and
  passes everything else to the Kobo store unchanged. From its answers, the Kobo itself saves
  three cover settings in the same file (`image_host`, `image_url_template`,
  `image_url_quality_template`); unpairing puts them back.
- **Firmware updates** should not pass through ebook_sync. The Kobo sends only its requests for
  `storeapi.kobo.com` to `api_endpoint`, and it checks for updates at another Kobo server. That
  comes from other people's notes and has not been confirmed on firmware 4.38.

### How ebook_sync checks its work

- **It reads the file as the Kobo does.** The Kobo's reading software is built on Qt 5.2.1, and
  ebook_sync follows the rules of Qt 5.2.1's settings reader. The tests compare it with a
  statement-by-statement port of Qt's own code, on tricky files and on 21 million generated
  ones. ebook_sync refuses a file the Kobo could read differently, or one with anything the Kobo
  never writes itself (comments, binary data, over 1 MB), and then changes nothing.
- **It checks the edit before writing it.** The new file must differ from the old one only in that
  line, and the Kobo must read every other line exactly as before.
- **Copies first, then the change.** It saves the copies (on the computer, then on the Kobo) and
  reads each one back. Then it writes the new file to a temporary file, flushes it to the disk,
  puts it in place of the old one and reads it back. If any step fails, it puts the original back.
- **Unpairing** restores the changed lines from the copy taken before the first pairing. The tests
  check that the file is then byte for byte what it was.
- **Only a set-up Kobo.** It pairs only a Kobo whose settings file and database are there.
  Firmware other than 4.x needs a second, explicit yes.
- **Syncs stay small.** At most 5 new books per Sync (a setting), and at most 100 pages of
  ebook_sync's own changes in one Sync; the rest waits for the next. Every reply states its
  length: replies without one have been reported to break a Kobo's sync. A download is exactly
  the size the Kobo was told.
- **No made-up settings.** Until the Kobo store has been reached once, ebook_sync answers the
  Kobo's start-of-sync request with an error, as if the Kobo were offline. A partial list of
  settings instead would be saved by the Kobo, and a setting left out of it has been seen to be
  erased.
- **Books are checked** before they are sent. DRM-protected files are refused. Archives,
  chapters, images and fonts have size limits, and pages have limits on elements and nesting.
  Scripts and remote content are removed, and so are control characters in titles and other
  text.

### What can still go wrong

- **It has not been tested on a real Kobo.** Everything above runs against a simulated Kobo and
  store (see [Verification](#verification)).
- **A book can crash the Kobo's reader.** That has happened with other tools and with books copied
  by hand: a Kobo Sage that kept restarting because of one book, and a Libra 2 restarted by its
  watchdog while opening a KEPUB with a huge table of contents. The checks above make this less
  likely, not impossible. See [If the Kobo is stuck](#if-the-kobo-is-stuck-or-will-not-start).
- **The Kobo syncs through this computer.** While ebook_sync is not running, Sync fails, store
  purchases included. They arrive with the next Sync that works.
- **A firmware update can set `api_endpoint` back** to the store. The Kobo then syncs with the store
  as before; pair it again.
- **After unpairing,** the Kobo's next Sync with the store sends a sync token that ebook_sync
  issued. What the store does with it is not confirmed. We found no report of trouble from
  calibre-web users, whose tokens work the same way. If store syncing misbehaves, sign out on the
  Kobo and in again; that resets the reading progress of sideloaded books.
- **Don't sign out or factory reset to fix a sync problem.** Look at Activity in the app, or unpair.
  A reset erases books, sideloaded files and annotations not yet synced.

### How to undo it

- **In the app:** connect the Kobo by USB, click **Find my Kobo**, then **Unpair**. On the command
  line: `ebsync unpair`.
- **By hand, without ebook_sync:** connect the Kobo by USB and open `.kobo/Kobo/Kobo eReader.conf`
  in a plain text editor such as Notepad (`.kobo` is a hidden folder). Under
  `[OneStoreServices]`, change the `api_endpoint=` line to
  `api_endpoint=https://storeapi.kobo.com`, save, and eject the Kobo. The cover settings come back
  at its next Sync with the store. Don't use a word processor: it can damage the file, and the
  Kobo may then start over with default settings. Copying a `Kobo eReader.conf.ebsync-<time>` backup
  over the file also works, but it undoes any other setting changed since pairing.

### If the Kobo is stuck or will not start

Kobo's own steps for the Libra 2:

1. **Restart it.** Charge it for at least an hour. Hold the power button for at least 10 seconds,
   until it turns off, then press it for about 2 seconds.
2. **If one book makes it crash** and it still reaches the Home screen, remove that book from My
   Books (press and hold the book). ebook_sync does not send a book removed on the Kobo again.
3. **Factory reset from Settings:** More → Settings → Device information → Factory reset (under
   Advanced) → Reset now.
4. **If it will not start:** charge it for at least an hour. If its light is flashing, hold the
   power button for at least 10 seconds until the light goes off. Then hold a page-turn button and
   press and hold the power button until the screen flashes (about 30 seconds), and set the Kobo
   up again.

A reset (3 or 4) erases all books (store purchases can be downloaded again), sideloaded files,
annotations not yet synced, the sign-in and all settings. ebook_sync keeps every book you added:
after setting the Kobo up again, pair it again and tap Sync.

Sources. Kobo help: [restart](https://help.kobo.com/hc/en-us/articles/360017605134-Fix-common-Kobo-eReader-problems),
[factory reset](https://help.kobo.com/hc/en-us/articles/360017605114-Reset-your-Kobo-eReader),
[Libra 2 that will not start](https://help.kobo.com/hc/en-us/articles/360017765853),
[updates](https://help.kobo.com/hc/en-us/articles/360017478234-Update-your-Kobo-eReader).
Code: [Qt 5.2.1's settings reader](https://github.com/qt/qtbase/blob/v5.2.1/src/corelib/io/qsettings.cpp),
[the Qt version of Kobo add-ons](https://github.com/pgaskin/NickelTC),
[calibre-web's Kobo setup](https://github.com/janeczku/calibre-web/wiki/Kobo-Integration).
Reports and notes, not confirmed by Kobo: [Kobo sync API notes](https://code.bas.es/arne/books/src/branch/main/docs/kobo-api.md)
(lengths, settings saved from Initialization, endpoint reset by updates),
[the image settings](https://github.com/janeczku/calibre-web/issues/1470),
[a Sage crash loop](https://www.mobileread.com/forums/showthread.php?p=4468853),
[a Libra 2 watchdog restart](https://www.mobileread.com/forums/showthread.php?p=4170815),
[a damaged settings file](https://www.mobileread.com/forums/showthread.php?p=4595786),
[signing out](https://github.com/janeczku/calibre-web/issues/3492).

## What it does

- **Formats.** EPUB 2/3, TXT (encoding detection, reflow of hard-wrapped lines, chapter
  detection) and MOBI 6 are converted to KEPUB, with an EPUB option per book for the Adobe
  renderer. Fixed-layout books stay EPUB. KF8-only MOBI/AZW3 needs
  [libmobi](https://github.com/bfabiszewski/libmobi)'s `mobitool` (set `mobitool` in the config).
- **Safety.** DRM-protected files are rejected with a message (Adobe, encrypted content, DRM
  MOBI); font obfuscation is allowed. Zip limits (size, entry count, compression ratio, path
  traversal), XML parsing without external entities, and a sanitizer that removes scripts, event
  handlers and remote resources.
- **Identity and updates.** A book keeps one ID across editions: by its identifier, then content
  fingerprints, then title and author. A changed edition becomes a new revision of the same Kobo
  entry rather than a duplicate. Updates that change the chapter you are reading are held (by
  default) until you choose to send them. Every revision is kept; **rollback** republishes an
  earlier one. Ambiguous matches ask you: update this book, or add a separate one?
- **Sync.** The hub answers the Kobo's sync API itself and forwards everything else to the Kobo
  store with the Kobo's own credentials. Changes go out in small acknowledged batches, so a lost
  response or an interrupted download is repaired on the next Sync and nothing is announced twice.
  Reading status from the Kobo is mirrored, which is how the hub knows what you are reading.
- **Delete.** Deleting on the computer removes the book from the Kobo at the next Sync, and it can
  be restored for 30 days. Removing it on the Kobo is respected: it is not sent again unless you
  choose "Send again".

## Commands

| Command | What it does |
|---|---|
| `ebsync` | What double-clicking runs: `serve --open`, or, if the hub is already running, open its app |
| `ebsync serve [--folder DIR] [--port N] [--ui-port N] [--no-watch] [--open] [-v]` | Run the Kobo endpoint, the app and the folder watcher |
| `ebsync host [--public-url URL] [--listen ADDR] [-v]` | Run online: the app, behind `EBSYNC_PASSWORD`, and the Kobo endpoint on one port, at `EBSYNC_PUBLIC_URL` ([docs/ONLINE.md](docs/ONLINE.md)) |
| `ebsync pair [--volume DIR] [--ip ADDR] [--force]` / `unpair [--volume DIR]` | Point a USB-connected Kobo at this computer, or restore it |
| `ebsync add FILE...` / `resolve INTAKE_ID new\|update\|dismiss\|encoding:NAME` | Add books; answer a question about one |
| `ebsync list` / `show BOOK` | The library; one book's revisions and delivery status per Kobo |
| `ebsync rm [--yes] BOOK` / `restore BOOK` / `rollback BOOK REV` | Trash, restore, republish an earlier revision |
| `ebsync convert FILE [-o OUT] [--epub]` | Convert one file without adding it |
| `ebsync devices` / `doctor` | Paired Kobos; a check of ports, addresses, the store and connected Kobos |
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
| `blobs/sha256/` | Content-addressed sources, artifacts and covers; never modified in place |
| `config.json` | Settings, below |
| `ui-secret` | The app's sign-in secret (mode 0600) |
| `ebsync.log` | The hub's log; a hub that starts when it is over 4 MB starts it afresh |
| `backups/<serial>/` | The Kobo's conf before each pairing, and a copy of its database |

`config.json` (written with defaults on first run):

| Key | Default | Meaning |
|---|---|---|
| `kobo_folder` | `~/Books/Kobo` | Folder watched for new and changed books |
| `gateway_port` | `28765` | Port the Kobo connects to (all interfaces) |
| `ui_port` | `28766` | Port of the app (127.0.0.1 only) |
| `upstream` | `https://storeapi.kobo.com` | The Kobo store, for everything that is not a hub book |
| `new_book_cap` | `5` | New books per Sync |
| `social_enabled` | `true` | `IsSocialEnabled` in entitlements (plan [H8]) |
| `mobitool` | `""` | Path to libmobi's `mobitool` for KF8-only files |
| `watch_folder`, `welcome_book` | `true` | Watch `kobo_folder`; add the welcome book when pairing |

## Security notes

- **The Kobo endpoint is plain HTTP on your local network** (the Kobo is not given a certificate
  in this phase). Its URL carries a 256-bit token. The hub stores only the token's SHA-256 and
  binds it to the first Kobo that uses it (`X-Kobo-Deviceid`, within 7 days of pairing). Pairing
  again revokes the old token. Use it on a network you trust; HTTPS is a later phase (AT-30).
- **Store traffic** is forwarded to the store unchanged. The hub does not store or log the Kobo's
  store credentials. Hub book IDs are removed from analytics and collection requests before they
  are forwarded, so the store does not learn about your own books.
- **The app** listens on 127.0.0.1 only, and only answers requests whose `Host` is a loopback name
  (against DNS rebinding). It needs the sign-in cookie (HttpOnly, SameSite=Strict); changes need
  an `X-EBS` header and a same-origin `Origin` (against CSRF). It is served with a strict
  Content-Security-Policy and writes book-supplied text with `textContent` only.
- **Online** (`ebsync host`), the app and the Kobo endpoint share one https address, and the app
  needs a password of 12 characters or more, with a limit on wrong guesses.
  [Security](docs/ONLINE.md#security) in the online guide has the details.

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
| `internal/store`, `jcs`, `model` | SQLite and blob storage; canonical JSON; the record types of the [schemas](docs/schemas/) |
| `internal/pairing`, `watch`, `web` | Pairing (over USB, or planned for the browser); the folder watcher; the app, local or online behind a password (installable on a phone, with a share target) |
| `internal/desktop` | Opening the app in the browser and folders in the file manager |
| `internal/kobosim`, `testbooks`, `schematest` | Test support: a simulated Kobo and store (and the `kobosim` command), generated books (`mkfixtures`), schema validation |
| `e2e/`, `build/windows/`, `scripts/` | Browser tests; the Windows icon, manifest and version template; the release build and its Windows smoke test, and the app's icons (`app-icons.js`) |
| `Dockerfile`, `deploy/`, `fly.toml` | The container image for running online, and how to run it: on a NAS with Tailscale Funnel, with Caddy, on Fly.io |

## Verification

```sh
go test ./...                        # unit, simulated-device and end-to-end tests
go test -race ./...                  # the same under the race detector
go test ./internal/pipeline/ -run '^$' -fuzz FuzzEPUBChapter -fuzztime 10m -fuzzminimizetime 50x
go test ./internal/pipeline/ -run '^$' -fuzz FuzzAnalyze -fuzztime 10m -fuzzminimizetime 50x
go test ./internal/pairing/ -run '^$' -fuzz FuzzSetKeys -fuzztime 10m
```

The simulated Kobo (`internal/kobosim`) behaves the way the plan assumes Nickel does: it upserts
entitlements by ID, drops a downloaded copy when the download URL changes, and removes books
marked `IsRemoved`. It is also as strict as Nickel is reported to be: it refuses a reply without a
`Content-Length`, and a download whose length is not the size it was told. A test passing
therefore shows that the hub keeps its side of the protocol consistent. It does not show that a
real Kobo behaves this way; that is what the plan's Phase 0 is for. Records and manifests are
validated against the JSON Schemas in the tests. When the MVP was committed, the fuzz targets ran
for 1–2 minutes each without a failure.

The settings-file editor (`internal/pairing`) is checked against `qt521_test.go`, a
statement-by-statement port of how Qt 5.2.1's `QSettings`, which the Kobo uses, reads an INI file.
`TestQtReading` runs both on files that are easy to read wrong. `FuzzSetKeys` checks, on generated
files, that ebook_sync reads every file it accepts as Qt does, and that an edit it would write
changes on the Kobo only the keys it means to. It ran for 15 minutes (21 million files) without a
failure after the last change to the editor. The tests in `cmd/ebsync` run the program itself: the
library commands, pairing, a start as by double-clicking, a second start, and a port in use.

**Browser tests.** `e2e/ui.test.js` builds `ebsync`, starts it the way double-clicking does, and
drives the app in Chromium while `kobosim` plays the Kobo and a stand-in plays the store: setup
and pairing over USB, a first Sync while the store is unreachable, the first Sync, adding books
(file chooser, drag and drop, the watched folder), batches, editing, held updates, questions about
a book, delete and restore, a book removed on the Kobo, settings, light, dark and narrow windows, a
hub that stops and comes back, a second start, and unpairing, after which the Kobo's settings file
must be byte for byte what it was. `e2e/online.test.js` does the same for `ebsync host`: the
password, pairing from the browser (with the browser's private file system standing in for the
Kobo's drive), a Sync through the public address, adding a book, installing the app (Chrome's own
check) and sharing books to it (posted as Android posts them, including while signed out and with
no service worker), the check of the address, unpairing, and a phone-sized window. They need
Node 22:

```sh
cd e2e && npm install && npx playwright install chromium && npm test
```

**CI** (`.github/workflows/ci.yml`) runs `go vet` and the tests on Linux, Windows and macOS, the
race detector on Linux, and the browser tests on Linux and Windows. It builds the container
image and starts it as a host would, and builds the Windows release zip and runs it on Windows
with `scripts/smoke-windows.ps1`. The tests also pass on 64-bit and 32-bit ARM, run under
emulation (`GOARCH=arm64 go test ./...` with QEMU), though CI does not run them there.

**Releases.** `scripts/release-windows.sh VERSION` builds `dist/ebook_sync-VERSION-windows-x64.zip`
(the program with the icon, version information and manifest from `build/windows/`, the Windows
README and the license) and `dist/SHA256SUMS.txt`. VERSION looks like `1.2.3`, or `1.2.3-rc.1`
for a pre-release. It needs MinGW's `windres`, and the build is reproducible: the same commit,
`v` tag, Go version and VERSION give the same zip. The tag counts because Go writes the module
version into the program from git: `v1.2.3` on a commit tagged `v1.2.3`, and otherwise a
pseudo-version made from the commit's time and hash. So a zip built before its tag was pushed,
or in a clone without tags, differs from the released one. To check a release, build it after
`git checkout vVERSION`. To publish a release, write its notes in
`docs/releases/vVERSION.md` and push the tag `vVERSION`: CI runs every test, builds the zip, runs
it on Windows, pushes the container image for x86-64, arm64 and arm/v7 to
`ghcr.io/<owner>/ebook_sync` (tagged `VERSION`, and `latest` unless it is a pre-release), and then
publishes the GitHub release with the zip. A release published by hand on github.com for a new
tag `vVERSION` works too: CI adds the zip to it once the tests pass. After the first image is
pushed, check on the package's page (under *Packages* on the owner's profile) that its
visibility is public, so that a NAS can pull it without signing in. Release
tags must start with `v`. CI fails on any other tag, such as `1.0`, and on a `v` tag whose VERSION
the script refuses, such as `v1.0`, with an error that says how to fix it: edit the release on
github.com and change its tag to `vVERSION`.

| Plan acceptance test | Covered by | How far |
|---|---|---|
| AT-01 Onboarding | `hub.TestPairSyncUnpair`, `pairing.TestPairAndUnpair`, `e2e/ui.test.js` | Simulated: one `api_endpoint`, backups on both sides, first Sync delivers the welcome book; the app's setup steps in a browser |
| AT-02 Endpoint persistence | none | Needs hardware |
| AT-03 First EPUB | `gateway.TestFirstSync`, `pipeline.TestEPUBPipeline` | Simulated; timings and the kepub renderer need hardware |
| AT-04 TXT in Windows-1252 | `pipeline.TestTXT` | Partial: decoding, headings, reflow |
| AT-05 TXT in GB18030 | none | Not tested |
| AT-06 MOBI | `pipeline.TestMOBI` | Partial: MOBI 6 with images and a filepos table of contents; KF8 not tested |
| AT-07 DRM | `epub.TestRejections`, `pipeline.TestMOBI` | Synthetic DRM files; no real protected files |
| AT-08 Batch | `gateway.TestNewBookCap` | Simulated |
| AT-09 Update unopened (U2) | `gateway.TestUpdateUnopenedBook` | Simulated |
| AT-10/11 Update mid-read | `gateway.TestHoldWhileReading`, `library.TestDeliveryPolicies` | Simulated hold logic; annotations and position need hardware |
| AT-12 Interrupted download | `gateway.TestInterruptedDownload` | Simulated |
| AT-13 Lost responses | `gateway.TestLostResponses` | Simulated |
| AT-14 Delete from computer | `gateway.TestDeleteAndRestore` | Simulated; whether the file leaves the Kobo's storage is [H13] |
| AT-15 Remove on the Kobo | `gateway.TestRemoveOnKobo`, `gateway.TestDeleteAnswers200` | Simulated |
| AT-16 Hub offline | `gateway.TestHubOffline`, `gateway.TestStoreOutageAndAuthExpiry`, `gateway.TestFirstSyncNeedsTheStore` | Simulated |
| AT-17 Firewall | none | Not implemented |
| AT-18 Malformed corpus | `epub.TestRejections`, `epub.TestXXEIgnored`, `epub.TestSanitize`, fuzz targets | Partial: no 200-file corpus yet |
| AT-19 Battery | none | Needs hardware |
| AT-20 Crash safety | none | By design (SQLite transactions, atomic blob writes), not tested |
| AT-24 Rollback | `library.TestEditRollbackTrash`, `web.TestUploadAndActions` | Simulated |
| AT-25 Device reset | `gateway.TestDeviceReset` | Simulated |
| AT-26 IP drift | `web.TestPairingEndpoints` | Partial: the app warns when this computer's address changes and offers pairing again over USB |

## Known limitations and differences from the plan

- A local web app, opened by double-clicking the program, instead of the desktop app in the plan:
  no installer, tray icon or start at sign-in (README-Windows.txt explains a Startup shortcut),
  and the Windows program is not code-signed. Pairing does not eject the Kobo for you.
- Each sync response carries either one hub batch or one page from the store, never both. The
  plan (section 5.6, step 3) merges them into one response.
- Device HMAC keys are kept in the SQLite database, not the OS keychain (plan section 7.3), and
  the pairing token cannot be shown again: pair again to get a new one.
- Titles that differ only in a number ("Book 1", "Book 2") are never offered as possible
  duplicates.
- Oversized XHTML files are not split; external links are kept; sort titles use the
  "Title, The" form; sync responses are not gzip-compressed.
- The download formats sent for fixed-layout books ([H8]) are a best guess. Kobo collections that
  include hub books may not keep them ([H]).
- A Kobo's first Sync needs the Kobo store: until the hub has its settings list once, it answers
  the Kobo's Initialization with 503 rather than make one up ([H14]). After that, hub books sync
  while the store is down.
- A corrupt artifact is detected and quarantined, but not rebuilt automatically.
- Trashed books cannot be restored after 30 days, but their files are not deleted: blob garbage
  collection is not implemented.
- Online, pairing from the browser needs Chrome or Edge (other browsers show the line to type
  in), and a library cannot yet be moved into a volume on Fly.io or Railway.
- Sharing books to the installed app works on Android, not on an iPhone or iPad (iOS does not
  let web apps receive shares), and is not yet tested on a real phone: the tests post the books
  as Android's Share menu does.
- Not implemented yet: endpoint-reset alerts (AT-27), firewall checks (AT-17), keeping a Kobo
  syncing when this computer's address changes (the app only warns; AT-26), trusted-network
  detection, merging and splitting books, watching `~/Downloads`, and the
  Phase 2 and 3 features (automatic re-download, quick-send, highlight export). Running online
  (`ebsync host`) stands in for the plan's HTTPS endpoint and relay.

## Documents

| Document | What it covers |
|---|---|
| [`docs/ONLINE.md`](docs/ONLINE.md) | Running ebook_sync online: on a home NAS with Tailscale Funnel, with a domain name and Caddy, on Fly.io or Railway; pairing from the browser, using it on a phone, the address check, security, moving from the Windows app |
| [`docs/PRODUCT_PLAN.md`](docs/PRODUCT_PLAN.md) | Product and software plan: scope, UX, architecture, format pipeline, update protocol, failure modes, security, milestones and hardware acceptance tests, and the firmware questions to answer first |
| [`docs/releases/`](docs/releases/) | Release notes, one file per version tag, which CI publishes with the release |
| [`docs/schemas/`](docs/schemas/) | JSON Schemas (2020-12) for the library manifest and the book revision record; `check_schemas.py` validates the examples (needs `pip install "jsonschema>=4.18"`) |
