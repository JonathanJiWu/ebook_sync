# ebook_sync — Product & Software Plan

**Wi-Fi sync and safe over-the-air updates for DRM-free `.epub`, `.txt` and `.mobi` books, from a laptop to a Kobo Libra 2 on stock firmware**

| | |
|---|---|
| **Status** | Draft 1.0, for engineering, design and QA review |
| **Date** | 2026-12-08 |
| **Product** | ebook_sync (working name): a laptop app whose background service, "the hub", feeds a Kobo Libra 2 over Wi-Fi |
| **Target device** | Kobo Libra 2 (model N418), stock Nickel firmware, 4.38.x line |
| **Laptops** | macOS 13+, Windows 10/11 (x64 and ARM64); Linux x86_64 best-effort |
| **Machine-readable artifacts** | [`docs/schemas/`](schemas/) (JSON Schema 2020-12), [`docs/schemas/examples/`](schemas/examples/) and a checker, [`check_schemas.py`](schemas/check_schemas.py) |

**Conventions.** `D#` decision · `P#` platform fact · `A#` assumption · `R#` risk · `C#` constraint · `U#` update mechanism · `CR#` conflict rule · `F#` failure mode · `T#` threat · `AT-##` acceptance test · **[H#]** firmware behavior that must be verified on a real Libra 2 before the code that depends on it is written. All [H#] items are collected in §9, which closes the document. A "hub book" is a book ebook_sync delivers. A "store book" is a Kobo-store entitlement: a purchase, a Kobo Plus title or a library loan.

---

## 0. Executive summary

ebook_sync makes a folder on the laptop the source of truth for the Kobo's personal (non-store) library. The user drops `.epub`, `.txt` or `.mobi` files onto the app or into the folder. The hub validates them, rejects DRM, converts everything to KEPUB, and serves the results to the Kobo **by emulating the Kobo store's sync service on the local network**. The Kobo picks books up when the user taps **Sync**, the same way it receives purchases.

Sync-delivered books are keyed by an ID the hub controls, not by a file path. That is what makes safe updates possible: a book can be replaced with a new version without the identity drift that breaks reading position, highlights and `KoboReader.sqlite` rows for sideloaded files.

Setup costs one USB connection, used to point the Kobo's sync endpoint at the laptop. After that, adding, updating and removing books happen over Wi-Fi. In the MVP an updated book needs one tap on the Kobo to download; Phase 2 tries to remove that tap.

### 0.1 Decisions

| ID | Decision | Why |
|---|---|---|
| D1 | **MVP architecture is Option B, Kobo Sync API emulation**, served by the hub on the home LAN. Option A (browser pull) and Option C (NickelMenu/KOReader) ship in Phase 3 as secondary paths. | It's the only stock-firmware design with a book identity that isn't a file path, and it also brings structured metadata, deletions, a reading-state channel and the Kobo's own Sync button as the trigger (§3.7). |
| D2 | **The trigger is Nickel's own sync**: the Sync icon on the Home screen, or Nickel's automatic syncs. The hub only answers requests. Nothing is installed or running on the Kobo. | Stock Nickel has no daemon or folder watcher, so nothing can push to it. |
| D3 | **One USB session at setup**, fully automated by the app, to set `api_endpoint`. USB is needed again only after a factory reset, a firmware update that resets the endpoint, or a laptop IP change without a DHCP reservation. | Stock firmware has no over-the-air way to change the sync endpoint. |
| D4 | **The device format is KEPUB** (via kepubify) for every reflowable book, including TXT and MOBI after they are normalized to EPUB 3. Plain EPUB (Adobe renderer) is used only for fixed-layout books, failed conversions or a per-book user override. **A `.epub` is never renamed to `.kepub.epub` without being converted.** | The kepub renderer gives faster page turns, highlights across page breaks, margin-note indicators and reading stats. A renamed but unconverted file gets that renderer without kobo spans, so locations and highlights misbehave. |
| D5 | **DRM is detected and rejected at intake.** No circumvention, and no hints about circumvention. Font obfuscation is not DRM and passes through untouched. | Legal and product integrity. The Kobo couldn't open those files from us anyway. |
| D6 | **Identity is `book_id`, a UUIDv4 minted at first ingest.** It is reused for every Kobo identity field (`Id`, `EntitlementId`, `RevisionId`, `CrossRevisionId`, `WorkId`) and never changes. | Nickel keys entitlements by `Id`. Community packet captures show that a changed `RevisionId` is ignored or creates a duplicate book (P7). |
| D7 | **Versioning is a monotonic `rev`**, plus SHA-256 hashes of the source file and the device artifact, per-chapter text fingerprints, and `metadata_rev` (a hash of RFC 8785-canonical metadata). | Tells content, metadata, cosmetic and pipeline-only changes apart, and drives push policy and highlight-risk analysis. |
| D8 | **The MVP update is a `ChangedEntitlement` with unchanged IDs and a new immutable per-revision download URL.** The Kobo drops its copy, and the user taps the book once to fetch the new revision. Phase 2 trials a two-phase entitlement flip that triggers an automatic re-download; it becomes the default only if AT-21 passes. | Matches reported Nickel behavior without risking duplicate books. |
| D9 | **Updates that touch the reader's current chapter at or before their position are deferred**; everything else is applied. A rollback is a roll-forward: the old artifact is republished under a new `rev`. | The MVP update clears the device copy, and doing that to the page someone is reading is the worst outcome. |
| D10 | **The MVP transport is HTTP on a trusted LAN, with a 256-bit device token in the endpoint path. Kobo-store passthrough ("Hybrid") is always on.** HTTPS via a stable hostname and a blind relay come in Phase 3. | Stock Nickel can't be taught to trust a self-signed certificate, and store purchases must keep syncing. |
| D11 | **Sync is state-based reconciliation with explicitly acknowledged batches**, ordered only by hub-issued integers. No clock takes part in an ordering decision. | Lost responses, Wi-Fi drops and clock skew all become harmless retries. |
| D12 | **The stack is one Go binary** (hub and pipeline, with kepubify linked as a library) inside a Wails desktop shell, with libmobi in a sandboxed subprocess, SQLite (WAL) and a content-addressed blob store. | A static binary per OS, memory-safe parsers, and license-compatible components (MIT linked, LGPL out of process). |

### 0.2 Platform facts this plan depends on

| # | Fact | Basis and confidence |
|---|---|---|
| P1 | Libra 2 (N418): 7″ E Ink Carta 1200, 1264×1680 at 300 ppi, 32 GB, USB-C, Bluetooth; about 1,500 mAh battery and 512 MB RAM. | Kobo product page. Battery and RAM come from third-party spec sheets; confirm in the lab. |
| P2 | The Libra 2 is on the 4.38.x firmware line (latest reported build 4.38.23684, April 2026). Newer models moved to 4.45/4.46 and, in the EU, to a 6.0 line whose beta broke some devices. | Firmware trackers and community reports, at the time of writing. |
| P3 | Sideloaded books are keyed by path in `.kobo/KoboReader.sqlite` (`ContentID = file:///mnt/onboard/<path>`). Renaming or moving a file creates a new book row and orphans its progress and annotations. | Long-standing Nickel behavior that calibre's Kobo driver relies on. |
| P4 | Books delivered through Kobo sync are keyed by the entitlement `Id` and stored under `.kobo/kepub/`, with no user-visible path. | calibre's Kobo driver; calibre-web and Komga deployments. [H3] |
| P5 | `.kepub.epub` files and `Format: "KEPUB"` downloads open in the WebKit "kepub" renderer; `.epub` files open in the Adobe RMSDK renderer. | Kobo behavior. |
| P6 | The sync endpoint is `api_endpoint` in section `[OneStoreServices]` of `.kobo/Kobo/Kobo eReader.conf`. On stock firmware it can only be edited over USB. Some newer devices have been reported to restore the file or the key after edits or firmware updates. | calibre-web, Komga and Calibre-Web-Automated docs; community reports. [H1] [H2] |
| P7 | A `ChangedEntitlement` for a downloaded book clears the device copy, but Nickel doesn't download it again by itself. Changing `RevisionId` is either ignored or produces a duplicate book. A `NewEntitlement` whose `Accessibility` changed does trigger a download. | calibre-web issue #3133 and PR #3394, shisho #747 and other community fixes. Not yet verified on a Libra 2. [H3] [H4] |
| P8 | Nickel automatically downloads only the first ~5 new books of a sync. | Reported in calibre-web PR #3394. [H6] |
| P9 | Download URLs must sit under the `api_endpoint` path; `Content-Length` must equal the advertised `Size`; `BookEntitlement.ActivePeriod` is required; `DELETE /v1/library/{id}` must return 200 for unknown IDs. | Protocol notes from a self-hosted server that targets a Libra Colour on 4.45. [H7] [H8] |
| P10 | Some `/v1/initialization` resources are written back into the conf file (`image_*`, `reading_services_host`), and leaving out a key the device reads has been seen to wipe it. `reading_services_host` is host-only. | Same notes. [H14] |
| P11 | NickelMenu needs firmware 4.6+, is fully tested on 4.20–4.31, persists across firmware updates, is not compatible with 5.x, and removes itself after a fatal error. | NickelMenu project page. |
| P12 | Stock Nickel has no background service that watches a folder, and Wi-Fi turns off when the device sleeps or sits idle. | Kobo behavior. [H15] |
| P13 | The Libra 2 has no official Dropbox or Google Drive integration; community setups need NickelMenu or a firmware patch. | Kobo help pages; community reports. |

Sources:
[Kobo Libra 2 product page](https://us.kobobooks.com/products/kobo-libra-2) ·
[Libra 2 spec table](https://comparisontabl.es/e-readers/kobo-libra-2) ·
[Libra 2 4.38 update (2026)](https://blog.the-ebook-reader.com/2026/03/30/software-update-for-kobo-libra-2-improves-kobo-remote-stability/) ·
[4.45 for newer models](https://blog.the-ebook-reader.com/2026/02/26/software-update-4-45-released-for-latest-kobo-ereaders/) ·
[Kobo 6.0 beta problems](https://www.notebookcheck.net/Kobo-6-0-beta-update-renders-certain-e-readers-unusable.1409928.0.html) ·
[NickelMenu](https://pgaskin.net/NickelMenu/) ·
[calibre-web Kobo integration](https://github.com/janeczku/calibre-web/wiki/Kobo-Integration) ·
[calibre-web #3133](https://github.com/janeczku/calibre-web/issues/3133) ·
[calibre-web PR #3394](https://github.com/janeczku/calibre-web/pull/3394) ·
[shisho PR #747](https://github.com/shishobooks/shisho/pull/747) ·
[stable-RevisionId fix](https://github.com/xdoubleu/tools.xdoubleu.com/pull/1847) ·
[Komga Kobo guide](https://komga.org/docs/guides/kobo) ·
[Calibre-Web-Automated Kobo wiki](https://github.com/crocodilestick/Calibre-Web-Automated/wiki/Kobo-Integration-&-Sync) ·
[Kobo protocol notes (arne/books)](https://code.bas.es/arne/books/src/branch/main/docs/kobo-api.md) ·
[Kobo annotations spike](https://code.bas.es/arne/books/pulls/24) ·
[Kobo browser download quirks: calibre-web #2990](https://github.com/janeczku/calibre-web/issues/2990), [COPS #71](https://github.com/mikespub-org/seblucas-cops/issues/71) ·
[Kobo help: Dropbox](https://help.kobo.com/hc/en-us/articles/360033830114)

### 0.3 Top risks

| Risk | Likelihood | Impact | Mitigation |
|---|---|---|---|
| R1 Kobo changes the sync protocol on the client or server side, or the Libra 2 moves to the 5.x/6.x firmware line | Medium | High | Log unknown endpoints and fields as drift signals; contract tests that replay Phase 0 captures; a "pure proxy" kill switch that stops serving hub books but keeps the store working; Option C as the contingency on 4.x |
| R2 The endpoint edit doesn't stick on signed-in 4.38.x devices [H1] | Low–Medium | High | Phase 0 go/no-go before any production code; pivot rule in §3.7 |
| R3 Automatic re-download of updates proves impossible [H4] | Medium | Medium | The MVP already budgets one tap per update |
| R4 Networks that block device-to-device traffic (campus, hotel, guest Wi-Fi) | Medium | Medium | Diagnosis in onboarding; Phase 3 relay; Phase 3 headless hub on a home network |
| R5 The laptop is asleep or away when the Kobo syncs | High | Low | Clear messaging; stay-awake while deliveries are pending; Phase 3 headless hub |
| R6 HTTP on the LAN exposes the device token and, in Hybrid mode, the Kobo account bearer token to a LAN attacker | Low | Medium | Hub listens only on trusted networks; documented risk; Phase 3 HTTPS |
| R7 A malformed book crashes or drains the Kobo | Medium | High | Strict normalization, complexity budgets, a fuzzed corpus as a release gate, Adobe-renderer fallback, one-click withdrawal |

### 0.4 Where each brief requirement is answered

| Requirement | Section |
|---|---|
| Firmware-version caveats for device mods | §3.9 |
| KEPUB vs EPUB, pass-through vs convert vs rename; DRM rejection | §4.4, §4.5 |
| Exact sync trigger | D2, §2.6, §3.3, §5.6 |
| Intermittent Wi-Fi, resumable transfers, battery | §5.6, §5.8, §6.2 (F8), §6.3 |
| Canonical identity · version detection · safe replacement · conflicts and rollback | §5.1 · §5.2 · §5.3 · §5.4 |
| JSON schemas: library manifest, book revision record | §5.11, §5.12 |
| Hardware questions to settle before coding | §9 |

---

## 1. Product Scope & Non-Goals

### 1.1 Target user

The primary user owns a Kobo Libra 2 on stock firmware and reads on it daily. They get DRM-free books outside the Kobo store: from indie and publisher DRM-free stores, bundles, Standard Ebooks and Project Gutenberg, author newsletters, web serials and fan translations, self-made EPUBs, and older DRM-free MOBI files. They manage files on a laptop.

| Persona | Behavior | What they need from us |
|---|---|---|
| Collector | Adds 2–10 books a month; doesn't use Calibre; rarely has a cable at hand | Drag, drop, tap Sync, read, with good typography |
| Serial reader | Follows a serial that is re-issued weekly as one growing EPUB or TXT, so replaces the same book constantly | Updates that keep their place and highlights, and never a duplicate book |
| Tinkerer | Knows Calibre and maybe KOReader; values local-only software | Predictable, inspectable behavior, and an advanced path later |

Jobs to be done:

- **J1** Put a downloaded book on the Kobo without a cable.
- **J2** Replace a book with a newer version without losing place or highlights.
- **J3** Know for certain that it arrived.
- **J4** Remove books from the Kobo from the laptop.

### 1.2 Core loop

```
 Laptop                                        Kobo
 drop file ──▶ checked, DRM-screened,    ──▶   tap Sync ──▶ book appears and downloads ──▶ read
               converted to KEPUB              (or Nickel's automatic sync)
               "Ready for Kobo"
 new version? drop it ──▶ recognized as an update ──▶ impact check: is my place safe?
               ──▶ tap Sync ──▶ tap the book (MVP only) ──▶ continue at the same place
```

### 1.3 Success metrics (targets for general availability)

| Metric | Target |
|---|---|
| Onboarding completion (started → "Paired ✓") | ≥ 85% |
| Drop → "Ready" for an EPUB up to 10 MB on a mid-range 2021+ laptop | p95 ≤ 20 s |
| Tap Sync → book openable (up to 10 MB, same LAN) | p95 ≤ 60 s |
| Duplicate books created by any update | 0 in the acceptance suite; < 0.1% of updates in the field |
| Reading position kept after updates that don't touch the current chapter | ≥ 99% |
| USB reconnections after onboarding | Median 0; at most 1 per user per 6 months |
| DRM-protected files that reach the device | 0 |

Field metrics come only from opt-in, content-free telemetry: counts and timings, never titles.

### 1.4 Scope by phase

| Capability | MVP | Phase 2 | Phase 3 |
|---|---|---|---|
| Ingest EPUB, TXT and MOBI; convert to KEPUB | ✓ | | |
| DRM detection and rejection | ✓ | | |
| Kobo sync emulation with store passthrough (Hybrid) | ✓ | | |
| One-USB onboarding wizard (macOS, Windows; Linux beta) | ✓ | | |
| Add, update (one tap on the Kobo), remove, roll back | ✓ | | |
| Arrival tracking and a reading-progress mirror (display only) | ✓ | | |
| Mid-read deferral from impact analysis | Chapter level | Paragraph level | |
| Automatic re-download of updates (no tap) | | ✓ if [H4] | |
| Anchor preservation: internal-path pinning, sticky pipeline | | ✓ | |
| Laptop IP drift and endpoint-reset handling, stay-awake | Detection only | ✓ | |
| Local-only mode (no traffic to Kobo's servers) | | ✓ if [H19] | |
| Several Kobos per hub | | ✓ | |
| Kobo collections from laptop subfolders | | | ✓ |
| HTTPS via a stable name; blind relay for isolated networks | | | ✓ |
| Headless hub (NAS, Raspberry Pi, Docker) | | | ✓ |
| Browser quick-send (no USB, no Kobo account) | | | ✓ |
| Advanced mode: NickelMenu agent or KOReader plugin (4.x only) | | | ✓ |
| Highlight export | | | ✓ if [H12] |

### 1.5 Non-goals

- **DRM circumvention** of any kind, including tools, links and instructions. DRM-protected files are rejected with a neutral explanation.
- **Acquiring books.** No store, catalog search, piracy indexes, torrent or shadow-library integrations, and no sharing a library with other people: one user, their own devices.
- **Replacing Calibre.** No bulk metadata editing suite, plugin system, news recipes, conversions to formats other than EPUB/KEPUB, or drivers for other e-readers in the MVP.
- **Other formats in the MVP:** PDF, CBZ/CBR, AZW3/KFX and audiobooks.
- **Modifying the Kobo in the default path:** no NickelMenu, kobopatch or root access, and no writes to `KoboReader.sqlite`.
- **Editing annotations or syncing them both ways.** Read-only export is a Phase 3 candidate.
- **Working without a Kobo account**, or replacing the Kobo store or account.
- **Phone apps**, and **official support for other Kobo models** in the MVP. Other models may work and are labeled "untested".

### 1.6 Assumptions

| ID | Assumption | If it's false |
|---|---|---|
| A1 | The Kobo is signed in to a (free) Kobo account, so Nickel's Sync exists | The user signs in first. We never suggest signing out, which removes books from the device |
| A2 | The laptop and the Kobo share a network that allows device-to-device traffic | Onboarding diagnoses it; Phase 3 relay or headless hub |
| A3 | The laptop is awake, with the app running, when the Kobo syncs | The sync fails harmlessly and catches up next time; the stay-awake helper narrows the gap |
| A4 | One USB connection at setup is acceptable | Phase 3 browser quick-send, which can't update or delete |
| A5 | The Libra 2 runs firmware 4.38.x; 5.x and 6.x are untested | Onboarding blocks 5.x/6.x until §9 has been re-run on them |

---

## 2. UX Flow (Laptop → Kobo)

### 2.1 Mental model

*"Your Kobo folder lives on your laptop. Your Kobo pulls it when you tap Sync."*

The app has three surfaces: a menu-bar or tray item ("Kobo last synced 4 min ago · 2 waiting"), a library window, and notifications. The hub starts at login as a background agent, because the Kobo can sync at any time.

### 2.2 Onboarding: exactly one USB connection, about 8 minutes

**Is a USB step needed? Yes, once.** On stock firmware, the only way to make the Kobo talk to the laptop is to change `api_endpoint` in `.kobo/Kobo/Kobo eReader.conf`, and that file is writable only over USB. Everything after that is Wi-Fi.

| # | User does | App does | If it goes wrong |
|---|---|---|---|
| 1 | Installs the signed app; accepts or changes the Kobo folder (default `~/Books/Kobo`) | Starts the hub at login. Binds TCP 28765 on the LAN interface; if that port is taken, picks a free one, which is then fixed for this pairing. Requests firewall and local-network permission with a one-line reason. Marks the current network as Trusted, fingerprinted by subnet and gateway MAC address, so no location permission is needed to read the Wi-Fi name | Permission denied → explained; the wizard continues and step 6 diagnoses the result |
| 2 | Checks on the Kobo that it is signed in to a Kobo account and on the same Wi-Fi | Shows where to look, with pictures | Not signed in → sign in first. Never sign out: signing out removes books from the device |
| 3 | Plugs in USB and taps **Connect** on the Kobo | Detects the `KOBOeReader` volume; reads `.kobo/version` (serial, firmware, model) | Not a Libra 2 → "untested" warning. Firmware 5.x/6.x → blocked until verified |
| 4 | — | Copies `KoboReader.sqlite` read-only (it is never written) and records a baseline: the number of store and sideloaded books, used by AT-01 and support | Database locked or corrupt → continue without a baseline |
| 5 | Clicks **Pair** | Backs up the conf file on the device (`Kobo eReader.conf.ebsync-<timestamp>`) and on the laptop. Sets `[OneStoreServices] api_endpoint=http://<LAN IPv4>:28765/kobo/<device-token>`, leaving every other byte untouched. Reads the file back to verify, flushes it and ejects the volume | Write fails → restore the backup. Several candidate addresses (VPN, Ethernet plus Wi-Fi) → the user picks the interface on the Kobo's network |
| 6 | Waits for the Home screen and taps **Sync** | Waits for `GET /v1/initialization` carrying the token, then binds the device on first use and shows **Paired ✓**. Recommends a DHCP reservation for the laptop, with help for common routers | No contact within 3 minutes → guided diagnosis: same network? Windows "Public" network profile? VPN blocking the LAN? Guest or isolated Wi-Fi? Offers a reachability test: open `http://<ip>:28765/` in the Kobo's web browser, which shows a static page with no side effects. If the endpoint was reverted [H1], the app checks the file again over USB |
| 7 | — | Delivers a generated one-page "Welcome to ebook_sync" KEPUB as an end-to-end test of download and rendering | Download fails → interrupted-transfer diagnosis (§6) |

The wizard explains Hybrid mode in one sentence: *"While your Kobo is paired with this app, your Kobo store purchases keep syncing through it. The app never stores your Kobo sign-in."*

### 2.3 Add a book

**Ways in:** drag onto the window, the Dock or taskbar icon, or the tray icon; copy into the Kobo folder (subfolders allowed); "Open with ebook_sync"; or, opt-in, watching `~/Downloads` for new `.epub` and `.mobi` files. `.txt` is excluded from Downloads watching because most text files there aren't books. A file counts as complete once its size has been stable for 2 seconds and it has no partial-download suffix (`.crdownload`, `.part`, `.download`).

**Status per book:** `Importing → Checking → Converting → Ready for Kobo → On Kobo ✓ → Opened on Kobo`. The full state model is in §2.5.

**Inline outcomes:**

- **Needs input**: for example, "We think this .txt is Windows-1252 (87% sure)", with a preview in the three most likely encodings; or a missing title or author.
- **Rejected**: DRM, not actually an ebook, damaged beyond repair, or over a size limit. Each comes with a one-line reason and a "Details" disclosure.
- **Duplicate**: same content as a book already in the library. Nothing new is created.

**On the Kobo** the user taps **Sync**, and new books appear in My Books with covers. Nickel automatically downloads only the first ~5 new books of a sync [H6], so the hub holds the rest back and the laptop says "3 more will arrive at your next Sync". Each further Sync brings the next batch, so every book that appears on the Kobo is already downloaded.

### 2.4 Replace, edit, remove, roll back

**Replace.** Dropping a newer file triggers identity resolution (§5.1). A confident match goes straight to the impact sheet; an uncertain one asks first: "Update *The Lantern Road*, or add it as a separate book?" The impact sheet:

```
Update "The Lantern Road"          rev 3 → rev 4
  What changed   2 chapters added (23–24), 1 edited (22, from paragraph 38), +7% text
  On your Kobo   Reading · chapter 19 · 61%
  Your place     ✓ Safe: chapter 19 is unchanged
  Highlights     Any in chapter 22 after paragraph 38 may shift
  On the Kobo    After Sync, tap the book once to download the new version
  [ Update now ]   [ Update when I finish ]   [ Keep as separate book ]   [ Cancel ]
```

If the reader's current chapter changed at or before their position, the default button becomes **Update when I finish** (rule CR3, §5.4). After publishing, the status reads "Update ready: after Sync, tap the book on your Kobo". On the Kobo, after a Sync, the book shows as not downloaded [H3]. One tap fetches the new revision, which opens at the saved place. The laptop then shows "Updated on Kobo ✓ (rev 4)".

**Edit metadata** (title, authors, series, cover, description, tags) in the book's detail pane. A metadata-only change doesn't rebuild the artifact. Whether Nickel accepts new metadata without dropping its downloaded copy is [H5]. Until that is known, metadata changes to books already on the Kobo wait and ride along with the next content update, or go out right away through "Push now", which warns that the Kobo will need a re-download tap.

**Remove.** **Remove from Kobo** keeps the book in the library. **Delete** moves it to the app's Trash for 30 days. Deleting a file from the Kobo folder doesn't remove the book from the Kobo by itself; it raises "1 book was removed from your Kobo folder. Also remove it from your Kobo?". Deletions that look accidental never propagate silently: files that iCloud or OneDrive evicted to save space (placeholder or dataless files) still count as present, and removing more than 3 files at once always asks.

**Roll back.** The Versions tab lists every revision with its date, kind and size. **Restore this version** republishes the old artifact as a new revision (rev 5 carries the bytes of rev 2) and follows the normal update rules.

**Switch renderer** (per book, advanced): "Use Adobe renderer (EPUB)". This warns that the reading position resets to the start of the current chapter, because kepub and Adobe locations aren't interchangeable.

### 2.5 Verify arrival

Delivery states, per book and per device:

```
READY ──Sync──▶ ANNOUNCED ──batch acked──▶ ACKED ──bytes flowing──▶ DOWNLOADING
  │                                                                      │ all bytes served
  ├──▶ HELD (new-book cap · mid-read deferral · user hold)               ▼
  │                                        OPENED ◀──state PUT seen── ON_KOBO ✓
  │
  ├─ update:   ON_KOBO(rev n) → UPDATE_PENDING(rev n+1) → ANNOUNCED → COPY_CLEARED
  │            → DOWNLOADING → ON_KOBO(rev n+1)
  ├─ removal:  any → REMOVAL_PENDING → ANNOUNCED(IsRemoved) → ACKED → REMOVED
  ├─ on Kobo:  DELETE /v1/library/{id} → REMOVED_ON_KOBO (never resent automatically)
  └─ broken:   DOWNLOADING → connection closed early → INTERRUPTED (retried at the next tap or Sync)
```

The device panel shows the model, the serial number (masked), firmware, last contact, last successful sync, the address in use, books pending, and a timeline per book: "Announced 10:42 · Downloaded 2.1 MB at 10:43 · Opened 21:10, 12%". A notification fires when a book the user is watching reaches ON_KOBO.

On the Kobo, verification is visual: the book is in My Books with the right cover and title. The welcome book from onboarding stays as a known-good reference.

### 2.6 Everything the user ever does on the Kobo

| Action | When |
|---|---|
| Tap **Sync** (Home screen, top bar) | To receive anything. Nickel also syncs on its own at times [H15] |
| Tap a book that shows as not downloaded | After an MVP update; for books past the new-book cap if hold-back is turned off |
| Remove a book from My Books | Respected: the hub won't send it again |
| Open a test page in the web browser | Only during network diagnosis |

### 2.7 Error messages (examples)

| Situation | Message |
|---|---|
| DRM | "This book is copy-protected (Adobe DRM), so it can't be sent. If you bought it from Kobo, it's already in your Kobo library." |
| No contact for 7 days with deliveries pending | "Your Kobo hasn't synced with this laptop since Dec 1. If it installed a software update, it may have forgotten this laptop. Reconnect it by USB once; it takes about a minute." |
| Laptop IP address changed | "Your laptop's network address changed (192.168.1.23 → .41), so your Kobo can't find it. To fix this for good, reserve the address in your router, or reconnect the Kobo by USB." |
| Isolated network | "This Wi-Fi blocks devices from talking to each other, which is common on campus, hotel and guest networks. Sync from your home network instead." |

---

## 3. Architecture Options

### 3.1 Constraints every option must respect

- **C1 No push.** Nickel has no daemon. Content arrives only when Nickel syncs, when the user downloads it in the browser, or when a user-launched mod runs. "Sync over the air" therefore means the laptop stages and the device pulls.
- **C2 Identity on the device.** Sideloaded books are identified by path (P3), synced books by entitlement `Id` (P4). Any design that delivers loose files must freeze each book's path forever.
- **C3 Sideloaded metadata is read at import.** Replacing a sideloaded file in place keeps its database row, and Nickel may keep showing the old title, author and cover [H23]. Calibre works around this by writing the database over USB, which isn't available over Wi-Fi on stock firmware.
- **C4 The renderer is chosen** by file extension for sideloaded files and by the download `Format` for synced books.
- **C5 Wi-Fi is off unless Nickel needs it,** and a sleeping Kobo drops any transfer in progress.
- **C6 Mods are tied to firmware versions** (P11), and Kobo's newer firmware lines (P2) have broken them before.
- **C7 USB is the only way to change configuration** on stock firmware.

### 3.2 Option A: browser pull with a short pairing code

**How it works.** The hub serves a minimal, script-free HTML catalog on the LAN. Once, the user enables the Kobo's web browser (a Beta feature), types `http://<laptop-ip>:28765`, and enters a 6-character pairing code shown on the laptop, which sets a session cookie. The page lists pending books with large Download links; the browser saves each file and Nickel imports it.

**Strengths.** No USB, no mods and no Kobo account. It works on any firmware that has the browser.

**Weaknesses.**
- Every book is a manual download. Nothing happens on Sync.
- The browser chooses the file name and location. Community reports say files land in the device root under a browser-chosen name that ignores `Content-Disposition` and mishandles UTF-8, and that kepubs must be served from URLs ending in `.epub` [H20]. We can't control the path, so path identity (C2) drifts: an update becomes a second book, and progress and highlights stay with the old one.
- No deletions, no reading-state channel, and no metadata beyond what Nickel parses.
- Typing an IP address on e-ink; an old WebKit; cookies that may be lost.

**Verdict.** Good as a no-setup "quick send" in Phase 3. It can't meet the update requirement.

### 3.3 Option B: Kobo Sync API emulation

**How it works.** One USB edit points `api_endpoint` at the hub. On every sync, Nickel calls the hub's `/v1/initialization` and `/v1/library/sync`. The hub forwards store traffic to `storeapi.kobo.com`, merges its own entitlements into the responses, and the device then downloads covers and books from the hub. This is the reverse-engineered contract that calibre-web, Komga, Calibre-Web-Automated and other self-hosted servers have used since 2019. The main flows are well trodden, but none of it is documented by Kobo.

**Strengths.**
- Stock firmware, nothing installed, and the trigger is the Kobo's own Sync.
- **Identity is solved on the device.** The book is keyed by our `book_id`, never a path, so file names can't drift.
- Structured metadata (title, authors, series, description, cover) arrives as JSON instead of being parsed by Nickel.
- Deletion (`IsRemoved`) and device-side removal (`DELETE`) are both supported.
- Reading state flows to the hub (`PUT /v1/library/{id}/state`), which confirms arrival and feeds the conflict rules.
- Nickel requests covers at exactly the size it needs.
- It normally survives firmware updates, because the conf file lives on the user partition; see [H2].

**Weaknesses.**
- One USB step, and a Kobo account is required (A1).
- The API is undocumented and Kobo can change it (R1). In Hybrid mode, store traffic passes through the hub.
- The laptop must be awake and reachable (A2, A3) at a fixed endpoint address (IP drift, F12).
- Only EPUB and KEPUB can be delivered. That's fine, since TXT and MOBI are normalized anyway.
- Updates need one tap in the MVP (P7).
- HTTP on the LAN in the MVP (D10).

**Verdict.** Chosen for the MVP.

### 3.4 Option C: LAN companion with NickelMenu or KOReader

**C-1, NickelMenu agent.** One USB session installs NickelMenu (`KoboRoot.tgz`) and a small static ARMv7 binary in `.adds/ebook_sync/`. A menu item, "Sync books", uses `cmd_spawn` to run the agent. The agent turns on Wi-Fi (via `nickel_wifi`), finds the hub (it can do its own mDNS), fetches the manifest (§5.11), downloads changed files with HTTP Range resume into a temporary file in the destination directory, verifies SHA-256, renames the file atomically over its frozen path, and chains `nickel_misc:rescan_books`. Because we ship the device code, it can pin the hub's self-signed certificate (real TLS on the LAN) and read `KoboReader.sqlite` read-only to report progress.

**C-2, KOReader plugin.** A Lua plugin pulls the manifest into KOReader's library and uses KOReader's own progress sync. Books are read in KOReader instead of Nickel.

**Strengths.** Any format, no Kobo account, mDNS discovery and LAN TLS, atomic in-place updates on stable paths, and full control.

**Weaknesses.**
- Mods: a USB install, warranty worries, and firmware dependence. NickelMenu isn't compatible with 5.x, and KOReader launchers need reinstalling after some updates. If the Libra 2 moves to a newer firmware line, users are stranded.
- Path identity is preserved, but Nickel's cached metadata for an existing path may not refresh (C3), and the only way to remove a book is to delete the file and rescan.
- We'd maintain device binaries and a Lua plugin, and support "my menu item disappeared".
- KOReader replaces the reading app, which many users don't want.

**Verdict.** Phase 3 "Advanced mode" for 4.x users who want no Kobo account or want LAN TLS. Also the contingency if Phase 0 fails [H1].

### 3.5 Considered and rejected: Kobo's cloud-drive integrations

Kobo's Dropbox and Google Drive features aren't stock on the Libra 2 (P13). They would also route every book through a third-party cloud and deliver path-keyed files with the same update problem as Option A.

### 3.6 Comparison

| Criterion | A: Browser pull | **B: Sync emulation (chosen)** | C-1: NickelMenu agent | C-2: KOReader |
|---|---|---|---|---|
| Device modification | None | None (one config line) | NickelMenu and a binary | NickelMenu or KFMon, KOReader, plugin |
| USB | Never | Once | Once, and again after mod breakage | Once, and again after launcher breakage |
| Kobo account | Not needed | Required | Not needed | Not needed |
| Trigger | Per-book browser download | Kobo **Sync** | Menu item | KOReader menu or Wi-Fi event |
| Device-side identity | Browser-chosen path (drifts) | Entitlement `Id` that we control | Frozen path | Frozen path |
| In-place update keeping progress | ✗ | ✓ (one tap in MVP) | ✓ | ✓ (KOReader positions) |
| Deletion from the laptop | ✗ | ✓ | ✓ (delete file and rescan) | ✓ |
| Reading state back to the laptop | ✗ | ✓ | ✓ (read the database) | ✓ |
| Metadata control | Nickel's parse | Full (JSON) | Nickel's parse at first import (C3) | Full |
| Formats on the device | EPUB, KEPUB, TXT, MOBI | EPUB, KEPUB | Any | Any |
| TLS on the LAN | No | No (Phase 3, via a public name) | Yes (pinned) | Yes (pinned) |
| Firmware fragility | Low | Medium (protocol) | High (5.x incompatible) | High |
| Coexists with the Kobo store | Yes | Yes (proxied) | Yes | Separate app |
| Engineering effort | S | M–L | L | M |
| Support burden | Medium | Low–Medium | High | High |

### 3.7 Decision: Option B for the MVP

B is the only stock-firmware design that satisfies all four update requirements (identity, version detection, safe replacement, conflicts) without writing to the device database, because the device itself keys each book by an ID we control. It also gives us deletions and a reading-state channel.

We accept one USB step, a required Kobo account, an undocumented protocol that can change (mitigations under R1), a laptop that must be awake, one tap per update until [H4] is resolved, and HTTP on trusted LANs until Phase 3.

**Pivot rule.** If Phase 0 shows that the endpoint can't be set reliably on signed-in 4.38.x devices ([H1] fails), the MVP becomes C-1 for 4.x devices, with A as the no-mod fallback. The pipeline, identity model, manifest and revision records are shared by all three options, so most of the work carries over.

### 3.8 System architecture

```
┌─────────────────────────────── Laptop (macOS / Windows / Linux) ────────────────────────────────┐
│ Desktop shell (Wails + system webview): library window · tray · drag and drop · notifications   │
│        │ localhost API (127.0.0.1 only, per-launch secret, Origin/Host checks)                  │
│ ┌──────▼───────────────────────── hub (Go, starts at login) ────────────────────────────────┐   │
│ │ Library service · identity resolver · revision manager · policy engine (holds)            │   │
│ │ Ingest pipeline: sniff → safety gate → DRM check → normalize → kepubify → lint →          │   │
│ │                  package → publish   (2 workers; MOBI through the sandbox below)          │   │
│ │ Storage: SQLite (WAL) · content-addressed blobs (SHA-256) · staging · backups             │   │
│ │ Kobo gateway (LAN listener :28765, path /kobo/<token>/...)                                │   │
│ │   init/auth proxy · sync engine (batches, acks) · downloads · covers · state mirror       │   │
│ │   └─ store proxy (HTTPS → storeapi.kobo.com) with routing and filtering by hub book ID    │   │
│ │ USB onboarding (volume detection, conf editor, eject) · network monitor (trusted          │   │
│ │ networks, IP drift) · diagnostics · stay-awake helper                                     │   │
│ └────────────┬──────────────────────────────────────────────────────────────────────────────┘   │
│              └─ sandboxed subprocess: mobitool/libmobi (resource limits, no network)            │
└──────────────────────────────────────┬──────────────────────────────────────────────────────────┘
          HTTP on a trusted LAN (MVP)  │  HTTPS via stable name or blind relay (Phase 3)
                  ┌────────────────────▼───────────────────┐    direct HTTPS, unchanged:
                  │ Kobo Libra 2 · stock Nickel 4.38.x     │──▶ store book downloads, store cover
                  │ api_endpoint → hub                     │    CDN, reading services [H12]
                  └────────────────────────────────────────┘
```

| Concern | Choice | Notes |
|---|---|---|
| Hub and pipeline | Go, one static binary per OS and architecture | Memory-safe parsing; easy cross-compilation; `net/http` |
| KEPUB conversion | kepubify, linked as a Go library (MIT) | The de facto standard for Kobo span insertion |
| MOBI | libmobi's `mobitool` (LGPL-3.0) as a subprocess | Keeps C parsing out of process and LGPL obligations simple |
| Database | SQLite in WAL mode, pure-Go driver | Single user; `integrity_check` at startup; nightly backup |
| Blob store | Content-addressed files, `blobs/sha256/ab/cd/<hash>` | Immutable; garbage-collected by reference |
| HTML, XML, CSS | `golang.org/x/net/html`; `encoding/xml` with DTDs refused; a CSS tokenizer | Parse, allowlist, re-serialize |
| Images | Go `image` and `golang.org/x/image` decoders, with a pixel cap checked before decoding | Everything is re-encoded |
| Text encodings | `golang.org/x/text/encoding` plus a statistical detector | §4.7 |
| Desktop shell | Wails (Go plus the system webview), TypeScript UI | Native drag and drop, tray, notifications |
| File watching | fsnotify (FSEvents, ReadDirectoryChangesW, inotify) | Debounced and stability-checked |
| Packaging | Notarized macOS universal app; signed Windows installer; AppImage and .deb | Signed auto-update feed |

App data lives in `~/Library/Application Support/ebook_sync/` (macOS), `%LOCALAPPDATA%\ebook_sync\` (Windows) and `$XDG_DATA_HOME/ebook_sync/` (Linux).

### 3.9 Firmware-version caveats for device mods

| Component | Lives in | Firmware dependency | After a Kobo firmware update | Our use |
|---|---|---|---|---|
| Endpoint override | `.kobo/Kobo/Kobo eReader.conf` (user partition) | Works on 4.x after years of community use; newer models and firmware reportedly restore the file or reset the key | Usually kept; resets reported on newer devices [H2]. The hub detects the silence (F13) | **Default path** |
| NickelMenu | A library on the root filesystem, installed from `KoboRoot.tgz`; config in `.adds/nm/` | Firmware 4.6+; fully tested on 4.20–4.31; **not compatible with 5.x** | Persists, per the project; verify on 4.38.x [H23]. A failsafe removes it after a fatal error | Phase 3 Advanced only |
| KOReader | `.adds/koreader/` (user partition), launched through NickelMenu or KFMon | The launcher depends on NickelMenu or KFMon; KFMon needs reinstalling after firmware updates (KOReader wiki) | App files survive; the launcher may not | Phase 3 Advanced only |
| kobopatch | Patched Nickel binaries | Built per firmware version; the Libra 2 is on the 4.38 line; no 5.x support | Must be re-applied | **Not used** |
| ebook_sync device agent (C-1) | `.adds/ebook_sync/` | Static ARMv7 binary; needs NickelMenu to launch | Survives, but can't be launched if NickelMenu is gone | Phase 3 |

Policy: the default path installs nothing on the Kobo. Advanced paths are offered only on firmware builds in a tested allowlist. The app records the firmware version it last saw (from USB, and from request headers if Nickel sends it [H8]) so that a firmware update gets noticed.

---

## 4. Ingestion & Format Pipeline

### 4.1 Stages

| # | Stage (`pipeline.steps[].step`) | What it does | Details |
|---|---|---|---|
| 0 | Intake | Waits until the file is complete, then copies the original into the blob store and hashes it | §4.2 |
| 1 | `sniff` | Decides the format from magic bytes | §4.2 |
| 2 | `safety_gate` | Size, ZIP and XML limits, enforced while streaming | §4.3 |
| 3 | `drm_check` | Rejects protected files before any content is decoded | §4.4 |
| 4 | `mobi_extract` (MOBI) or `txt_structure` (TXT), then `epub_normalize` (every book) | MOBI: libmobi → EPUB 3. TXT: decode, find the structure, build EPUB 3. Then EPUB repair and normalization | §4.6–§4.8 |
| 5 | `metadata_normalize` | Merges and cleans metadata | §4.9 |
| 6 | `cover_normalize` | Selects or generates the cover and re-encodes it | §4.10 |
| 7 | `kepubify` | Adds kobo spans; `skipped` for EPUB pass-through | §4.5 |
| 8 | `lint` | Complexity budgets; re-checks sanitization | §4.3, §7.5 |
| 9 | `package` | Writes a deterministic ZIP | §4.11 |
| 10 | `publish` | Atomic: blob store plus one database transaction | §5.3 |

Stages 1–10 are pure functions of their input bytes and `pipeline.version`. Each records a step entry in the revision record and can fail the job with a coded finding such as `ZIP-003`. Jobs are persisted, so a crash either resumes or fails cleanly, and nothing becomes visible to a device until publish.

### 4.2 Intake and sniffing

- The original file is copied into the blob store immediately (immutable and hashed), so editing or deleting the user's copy can't corrupt a job.
- The format comes from magic bytes, never from the extension:
  - **EPUB:** a ZIP whose first entry is `mimetype` containing `application/epub+zip`. A ZIP that lacks it is repaired only if `META-INF/container.xml` exists.
  - **MOBI:** a Palm database with type and creator `BOOK`/`MOBI` at offset 60. Topaz (`TPZ`) and KFX containers are out of scope. A DRM-free KF8 (AZW3-structure) book that arrives as `.mobi` is accepted through the MOBI path.
  - **TXT:** no binary magic, at most 0.1% NUL or control bytes after decoding, and decodable with confidence (§4.7).
  - Anything else (PDF, CBZ, DOCX, a renamed AZW3) → "not supported yet", naming the detected type.

### 4.3 Safety gate and size limits

| Check | Limit | On violation |
|---|---|---|
| Source size | EPUB ≤ 300 MB, MOBI ≤ 100 MB, TXT ≤ 50 MB | Reject |
| ZIP entries | ≤ 10,000 | Reject |
| Total uncompressed size | ≤ 1 GiB, enforced while streaming | Reject |
| Compression ratio | > 100:1 on any entry larger than 1 MiB uncompressed | Reject (zip bomb) |
| Entry names | No `..`, absolute paths, drive letters, backslashes, NUL, names over 255 bytes, or case-insensitive collisions | Reject; collisions are renamed in repair mode |
| ZIP features | No encrypted entries or symlinks; nested archives are kept as opaque files and never expanded | Reject or drop |
| XML | DTDs refused; no external entities; no entity expansion; depth ≤ 256 | Reject the document |
| XHTML per file | Split above 2 MB at block boundaries; warn above 512 KB | Split |
| DOM | ≤ 50,000 nodes per file; depth ≤ 256 | Reject the file, which fails the book |
| Images | ≤ 40 MP, checked from the header *before* decoding. Longest side above 3,200 px is downscaled; the originals stay in the blob store | Downscale |
| Fonts | ≤ 10 MB each and ≤ 30 per book; must parse as TrueType or OpenType | Drop the font, warn |
| Output artifact | Warn above 50 MB and suggest image optimization; hard cap 200 MB | Reject |
| Cover | Fits 1264×1680; baseline JPEG, quality 85; ≤ 1 MB | Re-encode |
| Description | ≤ 4,000 characters of sanitized HTML | Truncate |
| CPU and memory | ≤ 120 s of CPU per book; `mobitool` ≤ 60 s and 512 MB resident | Fail the job |

### 4.4 DRM detection and rejection

| Format | Signal | Verdict |
|---|---|---|
| EPUB | `META-INF/rights.xml` | Adobe ADEPT → reject |
| EPUB | `META-INF/encryption.xml` with `EncryptedData` covering content documents or images with a non-obfuscation algorithm (for example `xmlenc#aes128-cbc`) | DRM → reject |
| EPUB | `META-INF/license.lcpl` | Readium LCP → reject |
| EPUB | `META-INF/sinf.xml` | Apple FairPlay → reject |
| KEPUB | Encrypted entries in a Kobo-store kepub, for example one copied off a device | Kobo DRM → reject ("already in your Kobo library") |
| EPUB | `encryption.xml` listing only fonts, with `http://www.idpf.org/2008/embedding` or `http://ns.adobe.com/pdf/enc#RC` | Font obfuscation, not DRM → accept unchanged |
| MOBI | Encryption type ≠ 0 at offset 12 of record 0 (PalmDOC header) | Mobipocket/Kindle DRM → reject |
| MOBI | `TPZ` magic | Topaz → reject as unsupported |

Detection runs before any content is decoded. A rejected file never produces a revision and is never sent. Messages are neutral, never mention removal tools, and point to legitimate options: the Kobo library for Kobo purchases, Adobe Digital Editions for Adobe-protected library loans. Nothing is ever decrypted or de-obfuscated. Whether the kepub renderer handles obfuscated fonts is [H18]; if it doesn't, those books are delivered as plain EPUB for the Adobe renderer rather than modified.

### 4.5 KEPUB or EPUB: convert, pass through, or rename

| Input | Default output | Renderer | Exceptions |
|---|---|---|---|
| Reflowable EPUB 2 or 3, DRM-free | KEPUB via kepubify | kepub (WebKit) | Conversion or lint failure → sanitized EPUB pass-through; per-book override |
| Fixed-layout EPUB (`rendition:layout=pre-paginated`) | Sanitized EPUB pass-through | Adobe | KEPUB only if [H18] shows fixed-layout kepubs render correctly |
| EPUB with obfuscated fonts | KEPUB if [H18] passes, otherwise EPUB | — | Fonts are never de-obfuscated |
| An existing DRM-free `.kepub.epub` | Treated as EPUB: existing kobo spans are stripped and regenerated by our pinned kepubify | kepub | Keeps span numbering under our control (§5.3) |
| MOBI, KF8 or hybrid | KF8 part → EPUB 3 → KEPUB | kepub | Conversion failure → reject with a reason. Raw MOBI is never delivered over sync |
| MOBI 6 (legacy) | Text and HTML → XHTML → EPUB 3 → KEPUB | kepub | Same |
| TXT | EPUB 3 → KEPUB | kepub | Raw TXT only in the Phase 3 advanced paths, on request |

**Rename rule.** Over sync, the renderer follows `DownloadUrls[].Format` (`KEPUB` or `EPUB3`) and there is no file name at all. In the Phase 3 sideload paths a file is named `.kepub.epub` only if it went through kepubify. Renaming alone selects the WebKit renderer without kobo spans, which degrades locations, highlights and statistics, so it is never done.

**Why convert.** The kepub renderer is the one Kobo invests in: faster page turns, highlights across page breaks, margin-note indicators and per-chapter time estimates. Conversion wraps sentence-level segments in `<span class="koboSpan" id="kobo.P.S">` and adds the wrapper `div`s Nickel expects. It doesn't alter the text.

### 4.6 EPUB normalization

Applied before kepubify. Every fix is recorded as a finding in the revision record.

1. Repackage the container: `mimetype` first and stored uncompressed, and a valid `container.xml`.
2. Parse the OPF. Repair a missing `unique-identifier`, a missing `dcterms:modified` (EPUB 3) and missing manifest entries for spine items. Drop manifest items whose files don't exist, and navigation references that point nowhere.
3. Parse every XHTML document with an HTML5 parser and re-serialize it as well-formed UTF-8 XHTML. This fixes stray `&nbsp;`, unclosed tags and wrong encodings.
4. Generate a navigation document if one is missing, from the NCX or from headings. Keep the NCX for EPUB 2 compatibility.
5. Remove scripting and remote content (§7.5): `<script>`, event handlers, `javascript:` URLs, forms, iframes, objects and embeds, `<meta http-equiv="refresh">`, and every remote URL in HTML, CSS and SVG.
6. Enforce the budgets in §4.3: split oversized XHTML files at block boundaries, deterministically, so the same input always splits at the same points; downscale oversized images.
7. Embed identity: add a second `dc:identifier`, `urn:ebook-sync:book:<book_id>`, with id `ebsync-book-id`. The publisher's `unique-identifier` is never changed; when a book has none, `unique-identifier` points at this element. The scheme is deliberately not `urn:uuid:`, because Adobe font obfuscation derives its key from the first `urn:uuid:` identifier, and a second one could break deobfuscation of embedded fonts.

### 4.7 TXT → EPUB 3

**Encoding.**
1. A byte-order mark (UTF-8, UTF-16, UTF-32) wins.
2. Otherwise, strict UTF-8 validation.
3. Otherwise, statistical detection over the first 256 KB, limited to candidates plausible for the system locale and the user's languages: Windows-1252 and ISO-8859-x, Windows-1251 and KOI8-R, Shift_JIS and EUC-JP, GB18030, Big5, EUC-KR.
4. If confidence is below 0.8, ask, showing a sample paragraph decoded with the top three candidates. The choice is remembered per source folder.

**Normalization.** Unicode NFC; CRLF and CR become LF; NUL and C0 control characters other than tab and newline are removed; a form feed becomes a section break; trailing whitespace is trimmed; lines longer than 100 KB are split.

**Paragraphs and line breaks.**
- Hard-wrapped text separated by blank lines (at least 60% of non-blank lines are 55–90 characters long) → lines inside each paragraph are joined. Hyphens at wrap points are kept as they are, because removing them corrupts compound words.
- Paragraphs marked by indentation (lines starting with 2+ spaces or a tab, no blank lines) → a new paragraph at each indented line.
- One paragraph per line, with no wrapping detected → kept as is.
- Verse (many short lines with high length variance) → line breaks kept as `<br/>` inside stanzas.
- The import detail says which heuristic was applied ("Joined wrapped lines"), and "Keep original line breaks" creates a new revision with one click.

**Chapter splitting.** The first rule set that gives a plausible result wins.
1. **Heading lines**: trimmed, at most 80 characters, surrounded by blank lines or at the start of the text, and matching (case-insensitively) `^(chapter|chap\.|part|book|section|prologue|epilogue|interlude|afterword|appendix)\b`, `^[IVXLCDM]{1,8}\.?$`, `^\d{1,4}\.?$` or `^第[0-9〇一二三四五六七八九十百千]+[章回节節卷]`, or all-caps lines of at most 6 words. Plausible means at least 3 headings, numbering that mostly increases, a median chapter of at least 1,500 characters, and no chapter over 40% of the book.
2. **Separator lines** (`***`, `* * *`, `---`, `###`) become scene breaks (`<hr class="scene"/>`), not chapters.
3. **Otherwise**, fixed-size sections of about 40,000 characters, cut at paragraph boundaries and labeled "Part 1" to "Part n".

Chapters longer than 300 KB of text are split across several XHTML files under one table-of-contents entry.

**Project Gutenberg files.** The header and license, around the `*** START OF` and `*** END OF` markers, are detected. The license moves to the back matter rather than being deleted, and title and author are read from the header.

**Metadata.** Read from a header block (`Title:`, `Author:`), otherwise from the file name (`Author - Title.txt`, `Title (Series #2) - Author.txt`), otherwise from the first non-empty line; the user confirms when confidence is low. The language is detected from the text when not given. Right-to-left scripts get `dir="rtl"` and `page-progression-direction="rtl"`.

**Output.** One XHTML file per chapter, `nav.xhtml` and `toc.ncx`, a small stylesheet (paragraph indent, scene breaks), a generated title page and a generated typographic cover (§4.10). `dcterms:modified` is set to the book's first-ingest time, so rebuilding the same input gives identical bytes.

### 4.8 MOBI → EPUB 3

- **Variants:** MOBI 6 (legacy PalmDOC or HUFF/CDIC), KF8 (AZW3 structure inside a .mobi) and hybrid files that contain both. The KF8 part is preferred.
- **Isolation:** libmobi runs as `mobitool` in a sandboxed subprocess with no network, a private temporary directory and CPU and memory limits. Its EPUB output then goes through the full EPUB path (§4.6), so nothing libmobi produces is trusted.
- **KF8** converts to EPUB 3 directly. **MOBI 6:** extract the HTML, rewrite `filepos` links to IDs, split at `<mbp:pagebreak/>`, map `<font size>` and legacy alignment attributes to CSS classes, and build the table of contents from the NCX index or from headings.
- **Metadata from EXTH records:** 100 author, 101 publisher, 103 description, 104 ISBN, 105 subject, 106 publishing date, 113 ASIN, 503 updated title, 524 language. The cover comes from EXTH 201.
- **Rejected as unsupported:** dictionaries, periodicals and Print Replica files.
- **Optional:** if Calibre is installed, an advanced setting uses `ebook-convert` instead. Its output still goes through §4.6.

### 4.9 Metadata normalization

**Precedence:** user edits > embedded metadata (OPF, EXTH, TXT header) > parsed file name > defaults ("Unknown Author"; the file stem as title).

- Unicode NFC, whitespace collapsed, control characters stripped. Capitalization is never changed.
- **Authors** are split on `&`, ` and ` and `;`, but not on commas, because "Last, First" is common. "Last, First" becomes the name "First Last" with `file_as` "Last, First". At most 32.
- **`sort_title`** moves leading articles for the book's language ("The", "A", "An"; "Le", "La", "Les"; "Der", "Die", "Das"; and so on).
- **Series** comes from EPUB 3 `belongs-to-collection` with `group-position`, calibre's `calibre:series` and `calibre:series_index`, EXTH, or the file name. The index is a decimal; 1.5 is allowed.
- **Language** is a BCP 47 tag; `und` triggers detection from the text.
- **Description** is reduced to allowlisted HTML (`p`, `br`, `i`, `em`, `b`, `strong`, `ul`, `ol`, `li`), at most 4,000 characters.
- **Identifiers:** ISBN-10 is converted to ISBN-13 after checksum validation; invalid ISBNs are dropped with a finding.
- **`metadata_sha256`** is the SHA-256 of the RFC 8785 canonical JSON of the metadata object (schema in §5.11).

### 4.10 Cover normalization

- **Selection order:** EPUB 3 `properties="cover-image"` → EPUB 2 `<meta name="cover">` → guide `type="cover"` → the first image of the first spine item when that document has little or no text → MOBI EXTH 201 → generate one.
- **Generation:** a deterministic typographic cover (title, author, series) at 1264×1680.
- **Processing:** pixel cap checked from the header; decode; drop metadata and EXIF; convert to sRGB; fit within 1264×1680 without upscaling; baseline JPEG at quality 85, at most 1 MB.
- The cover inside the artifact and the cover served to Nickel's library view are the same bytes. `CoverImageId` changes whenever the cover hash changes, so Nickel fetches it again. The hub renders each size Nickel requests once, on demand, and caches it.

### 4.11 Determinism and pipeline versioning

- **Same input plus same `pipeline.version` gives a byte-identical artifact:** ZIP entries sorted after `mimetype`, fixed timestamps, a fixed compression level, deterministic IDs and split points. CI builds the golden corpus twice and compares hashes.
- **`pipeline.version`** (semver) and **`span_algo`** (the kepubify version) are recorded in every revision.
- **A pipeline upgrade never re-delivers books by itself.** An existing book is rebuilt only when its content changes, and then with the span algorithm of the revision the device holds (the "sticky pipeline"). The exception is a fix a release marks as critical, such as a renderer crash, which ships as an explicit, user-visible update.

---

## 5. OTA Update Protocol

§5.1–§5.4 answer the four questions the brief poses about updating books over the air: canonical identity, version detection, safe replacement, and conflict and rollback rules. §5.5–§5.13 specify the protocol and data that implement them.

### 5.1 Canonical book identity

**`book_id`** is a UUIDv4 minted the first time a new work is ingested. It is stored in the database and embedded in the artifact as a secondary `dc:identifier`. It is never derived from a file name, path, title or hash, so renaming, moving or retitling can't change it.

**Kobo mapping**, fixed for the life of the book:

| Kobo field | Value |
|---|---|
| `BookEntitlement.Id`, `BookMetadata.EntitlementId` | `book_id` |
| `RevisionId`, `CrossRevisionId`, `WorkId` | `book_id`, never changed (P7) |
| `CoverImageId` | A UUIDv5, in the hub's namespace, of `cover:<book_id>:<cover SHA-256>`. It is UUID-shaped like store image IDs and changes with every new cover |
| Download URL | `.../dl/<book_id>/<content_rev>/<first 16 hex chars of the artifact SHA-256>.kepub.epub`, new for every content revision |

**Identity resolution** when a file arrives (the first match wins):

| # | Signal | Result |
|---|---|---|
| 1 | The source SHA-256 equals a known source | Duplicate: nothing happens (idempotent ingest) |
| 2 | The text fingerprint equals a live book's current fingerprint | Duplicate (same text, different packaging): nothing happens; noted |
| 3 | Same path in the Kobo folder, contents changed | Update candidate |
| 4 | An embedded identifier matches a live book (`ebsync-book-id`, EPUB `unique-identifier`, ISBN, calibre UUID, MOBI ASIN) | Update candidate |
| 5 | Normalized title and primary author (and series index) match with similarity ≥ 0.9 | Ask the user |
| 6 | Nothing matches | New book with a new `book_id` |

Update candidates from rows 3 and 4 are confirmed automatically only if their text similarity with the current revision is at least 0.3 (MinHash over 5-word shingles). Below that, which suggests a reused identifier or a different book saved under the same name, the user is asked. Users can **merge** two books, making the loser a `merged_duplicate` tombstone that points at the survivor, or **split** a wrong update off into a new `book_id`.

**Identity on the device.** In the sync path there is no device file name that could drift. In the Phase 3 sideload paths, the device path is frozen at first delivery as `/mnt/onboard/ebook_sync/<first 8 chars of book_id>-<slug at first delivery>.kepub.epub` and never renamed, even if the title changes.

### 5.2 Version detection

| Field | Definition | Used for |
|---|---|---|
| `source.sha256` | SHA-256 of the dropped file's bytes | Deduplication, provenance |
| `artifact.sha256` | SHA-256 of the exact bytes the Kobo downloads | Delivery decisions, ETag, download URL, integrity |
| `content_fingerprint` | Per spine item: SHA-256 of the normalized text (markup removed, NFC, whitespace collapsed) and an ordered list of per-paragraph hashes | Telling text changes from markup-only changes; anchor safety (§5.3) |
| `metadata_sha256`, `metadata_rev` | Hash of the canonical metadata; `metadata_rev` increments when the hash or the cover changes | Metadata updates without a content re-download |
| `rev`, `content_rev` | Monotonic per book: `rev` for any change, `content_rev` for artifact changes | Ordering, URLs, history |
| `pipeline.version`, `span_algo` | Converter versions | Sticky pipeline; deciding what not to push |

How a new revision is pushed:

| Change | Artifact rebuilt? | Sent to the Kobo as |
|---|---|---|
| Text changed | Yes | Content update, under rules CR1–CR3 |
| Markup or CSS only, same text | Yes | Content update with `anchor_risk: none`, low priority |
| Metadata or cover only | No | Metadata update [H5] |
| Pipeline upgrade only | Not for devices | Nothing, unless flagged critical |
| Renderer switch | Yes | Content update with a position warning |
| Rollback | Reuses an old artifact | Content update |

### 5.3 Safe replacement strategy

**On the hub: atomic publish.**
1. Build in `staging/<job-id>/`, validate, `fsync`.
2. Hash the artifact and move it into the blob store under its hash (a rename on the same volume, which is atomic).
3. In one SQLite transaction: insert the revision with `state=published`, advance `books.current_rev`, and append a row to `changes`. The commit is the publish point.
4. A crash before the commit leaves the old state, plus a staged file that is swept at startup; a crash after it leaves the new state. Download handlers read only committed revisions.
5. Old artifacts stay downloadable until no unacknowledged batch or in-flight download references them, plus 24 hours. Revisions are kept for at least the last 5 or 90 days, whichever keeps more.

**On the Kobo: the update ladder.**

| Rung | Mechanism | Expected device behavior | Status |
|---|---|---|---|
| U0 | Change `Id` or `RevisionId` | A duplicate book, or the change is ignored; progress and annotations stranded | **Never used** |
| U1 | Two-phase flip: batch k sends a `ChangedEntitlement` with `Accessibility: "Preview"`; batch k+1, in the same session, sends a `NewEntitlement` with `Accessibility: "Full"` and the new URL | Automatic re-download, subject to the new-book cap; same `Id`, so the book row should survive | Phase 2 experiment behind a flag [H4] |
| **U2** | A `ChangedEntitlement` with unchanged IDs and a new `DownloadUrls[0]` (`Url`, `Size`) | The device clears its copy; the user taps to download the new revision; same `Id` | **MVP default** [H3] |
| U3 | Sideload paths (Phase 3): write `<path>.ebsync-tmp` in the same directory, `fsync`, verify SHA-256, `rename()` over the frozen path, then `nickel_misc:rescan_books` | Same path, so same ContentID, and Nickel keeps the row | Phase 3 advanced [H23] |

**What survives an update** (expected; AT-09, AT-10 and AT-21 must confirm each claim before it appears in the UI):

| Mechanism | Book row / ContentID | Reading position | Highlights and notes | Bookmarks (dog-ears) | Duplicate risk |
|---|---|---|---|---|---|
| U2 or U1 | Same `book_id` | Kept [H3]; exact if its kobo span still exists, otherwise the nearest point Nickel can resolve | Rows kept [H3]. Anchors stay valid before each chapter's first changed paragraph; after it they may shift or be orphaned [H10] | Same as highlights | None |
| U0 (forbidden) | New | Lost | Orphaned | Lost | High |
| U3, same path | Same path | Kept | Kept, with the same anchor caveat | Kept | None |
| Sideload rename or move | New path | Lost | Orphaned | Lost | High |
| Option A browser re-download | New, browser-chosen path | Lost | Orphaned | Lost | High |

**Anchor-preservation engineering.**
1. **Stable spans.** kepubify numbers spans per XHTML file in document order, so every span before the first changed paragraph of a file is identical across revisions, and unchanged files are byte-identical.
2. **Internal path pinning (Phase 2).** Before kepubify runs, the new spine is aligned with the previous revision (by identical path, otherwise by text similarity ≥ 0.6 in order), and the new internal files and IDs are renamed to the previous paths, with every reference rewritten (OPF, nav, NCX, links). Chapter identities inside Nickel then stay put even when a publisher renames its files [H11].
3. **Sticky pipeline.** Updates are rebuilt with the `span_algo` of the revision the device holds.
4. **Impact analysis.** For each changed file, `first_changed_paragraph` marks the anchor-safety boundary. Comparing it with the mirrored reading location (`Location.Source` plus span) tells whether the reader's place is safe. The hub can't see highlight locations over this protocol (unless [H12] makes them visible), so the impact sheet reports highlight risk per chapter, not per highlight.

### 5.4 Conflict and rollback rules

Reading state comes from the hub's mirror of the device's `PUT /v1/library/{id}/state`: status (ReadyToRead, Reading or Finished), location (file plus kobo span) and progress. "Reading" means status Reading with a state update in the last 21 days.

| Rule | Situation | Behavior |
|---|---|---|
| CR1 | Not on the Kobo, not started, or finished | Deliver the update now |
| CR2 | Reading, and the reader's chapter is unchanged or changed only after their position | Deliver, and tell the user their place is safe |
| CR3 | Reading, and the reader's chapter changed at or before their position, or the location is unknown | **Hold** (`hold_reading`). The user picks Update now, When I finish or Cancel. The hold releases automatically when the status becomes Finished, or after 14 days without reading activity |
| CR4 | Several revisions are published before the Kobo syncs | Coalesce: only the latest is announced, and intermediate revisions never reach the device |
| CR5 | A new revision is published while the Kobo is downloading the previous one | The previous URL stays valid (it's immutable), so that download finishes consistently, and the next sync announces the new revision |
| CR6 | The user removed the book on the Kobo while an update was pending | The device's intent wins: the state becomes REMOVED_ON_KOBO, the update isn't sent, and the laptop offers "Send again?" |
| CR7 | A laptop delete of a book whose status is Reading | Asks for an extra confirmation, then announces the removal |
| CR8 | Reading state from the device vs the hub's mirror | The device is authoritative for its own progress. In the MVP the hub never sends reading state to the device. From Phase 2 it may, but only for explicit user actions (mark finished or unread) or to restore positions after a device reset, and never a state older than the last one received from that device |
| CR9 | An embedded identifier matches but text similarity is below 0.3 | Ask; never update automatically |
| CR10 | A renderer switch on a book whose status is Reading | Handled like CR3, with a warning that the position will be lost |

**Rollback.**
- **User-initiated:** "Restore this version" creates rev n+1, whose artifact is the chosen old artifact (`change_kinds: ["rollback"]`, `rollback_of_rev` set), delivered under CR1–CR3. Revision numbers never go backwards, and the device only ever sees a newer download URL.
- **Automatic withdrawal:** if a published revision later proves unsafe (a new lint rule catches it, the user reports that it won't open, or 3 downloads of the same revision are interrupted within 24 hours), it is marked `withdrawn` and the previous good revision is republished as a rollback revision. The user is told why.
- A revision that fails before publishing is never published (state `failed`).

### 5.5 Sync contract: the Kobo endpoints the hub implements

The base URL is `http://<laptop-ip>:28765/kobo/<device-token>`. A "hub ID" is a path or body that refers to a `book_id` the hub owns. In Hybrid mode, everything not listed here is forwarded to `https://storeapi.kobo.com` unchanged.

| Method and path | For hub books | For everything else |
|---|---|---|
| `GET /v1/initialization` | Takes Kobo's `Resources` (or the last cached copy if Kobo is unreachable) and overrides only `image_host`, `image_url_template` and `image_url_quality_template` to point at the hub. Never drops a key (P10) [H14]. If Kobo has never been reachable there is no copy, and the hub answers 503, as if the device were offline, rather than a partial list | Proxied |
| `POST /v1/auth/device`, `POST /v1/auth/refresh` | — | Proxied; tokens are never stored or logged |
| `GET /v1/library/sync` | Merges Kobo's page with one hub batch (§5.6) under a combined sync token, with `x-kobo-sync: continue` while either side has more | The store part is proxied |
| `GET /v1/library/{id}/metadata` | `BookMetadata` of the current revision | Proxied |
| `GET /v1/library/{id}/state` | The mirrored state, or a default ReadyToRead state | Proxied |
| `PUT /v1/library/{id}/state` | Stored in the mirror (an identical payload is a no-op); answers 200 with a Kobo-shaped result | Proxied |
| `DELETE /v1/library/{id}` | Marks REMOVED_ON_KOBO; 200. Unknown IDs also get 200 | Proxied |
| `GET /dl/{book_id}/{content_rev}/{hash16}.kepub.epub` | The immutable artifact (§5.8) | — |
| `GET /img/{image_id}/{w}/{h}/{quality}/{greyscale}/image.jpg` | A resized cover, for IDs that are a hub book's current `CoverImageId` | Redirect (302) to Kobo's cover CDN [H7] |
| `POST /v1/analytics/...` | Events that refer to hub IDs are dropped | The rest is proxied |
| `.../v1/library/tags...` (collections) | Hub IDs are stripped from forwarded items; Phase 3 maps folders to collections | Proxied |
| Catalog lookups for hub IDs (`/v1/products/{id}...` and similar) | 404, answered locally and never forwarded | Proxied |
| `GET /` (no token) | A static "ebook_sync can see this device" page with no side effects and no version information | — |

**Request hygiene.** Sync endpoints accept only Kobo-style requests (Nickel's User-Agent and device headers), so a desktop browser that visits the URL can't trigger a sync; other servers have reported that this corrupts sync state. Hop-by-hop headers are stripped. Authorization headers are forwarded only to Kobo, over HTTPS. Unknown paths and unknown JSON fields are logged, names only, as protocol-drift signals.

**Timeouts.** Kobo upstream: 5 s to connect, 15 s in total. If the upstream fails, the hub still returns its own batch, keeps the store part of the token unchanged so store changes arrive next time, and serves the cached `Resources`.

### 5.6 Sync algorithm: reconciliation with acknowledged batches

The hub doesn't replay a change log to the device. It compares what the device **should** have (the device manifest) with what it **does** have (the device ledger, which only acknowledgments update) and sends the difference in small batches.

The ledger keeps, per device and book: `state`, `delivered_content_rev`, `delivered_metadata_rev`, `pending_batch`, `acked_at`, `bytes_served`, `downloaded_at` and `removed_reason`.

**Sync token** (`x-kobo-synctoken`, opaque to Nickel):

```
ebs1.<base64url(JSON)>.<base64url(HMAC-SHA256(device_key, JSON))>
JSON = {"v": 1, "dev": "<device_id>", "sess": "<session_id>", "batch": "<batch_id> or null",
        "new_in_sess": <int>, "store": "<Kobo's raw sync token> or null"}
```

**For each `GET /v1/library/sync`:**
1. **Verify the token.** A bad HMAC or unknown version means the device is treated as knowing nothing about hub books (a full reconcile). A token that isn't ours at all, as on the first sync after pairing, is Kobo's raw token and becomes the store part.
2. **Acknowledge.** If `batch` names an unacknowledged batch we sent, apply it to the ledger: ANNOUNCED becomes ACKED, and removals become REMOVED. A device presenting the token from response *n* proves it received and processed response *n*. If it presents an older token instead, the newer batch was lost; that batch is discarded unacknowledged, and its contents are recomputed.
3. **Store part.** Forward the request with the store token, and take Kobo's envelopes, its new token and its `continue` flag.
4. **Compute the next hub batch** as the difference between manifest and ledger, without held books, ordered as removals, then content updates, then metadata updates, then new books, oldest change first. At most **5 hub envelopes** per batch, and new books also stop when `new_in_sess` reaches the cap (default 5) [H6].
5. **Respond** with the store envelopes, the hub envelopes and a new token (new `batch`, same `sess`). Add `x-kobo-sync: continue` if the store has more, if the hub has more within the cap, **or if the hub batch wasn't empty**. That last condition makes the device come straight back with a token that acknowledges the batch, so acknowledgments arrive within the session rather than at the next sync. The final page is empty and has no `continue` [H6].
6. **The session ends** with a response that has no `continue`. The next request starts a new session, and `new_in_sess` returns to 0.

**Implicit acknowledgment.** A download or a state PUT for a book proves the device has its entitlement, so the ledger advances even if the token acknowledgment was lost.

**Device reset detection.** A request without any token while the ledger isn't empty means the device was reset or signed out. The ledger is cleared, and everything is delivered again, subject to the new-book cap.

```mermaid
sequenceDiagram
    autonumber
    participant U as User (laptop)
    participant H as Hub
    participant K as Kobo (Nickel)
    participant S as Kobo store
    U->>H: Drop a new version of The Lantern Road
    H->>H: Match book_id, build rev 4, publish atomically, CR2 says the place is safe
    K->>H: GET /v1/initialization (user tapped Sync)
    H->>S: Forward
    S-->>H: Resources
    H-->>K: Resources with cover templates pointing at the hub
    K->>H: GET /v1/library/sync with token T0
    H->>S: GET /v1/library/sync with the store part of T0
    S-->>H: Store envelopes and new store token
    H-->>K: Store envelopes, ChangedEntitlement with new Url and Size, token T1, continue
    K->>H: GET /v1/library/sync with token T1, which acknowledges the batch
    H-->>K: Empty page, token T2, no continue
    Note over K: U2 - Nickel clears its copy and the book shows as not downloaded
    U->>K: Tap the book
    K->>H: GET /dl/book_id/3/hash16.kepub.epub
    H-->>K: 200 with ETag, Content-Length equal to Size
    K->>H: PUT /v1/library/book_id/state after the book reopens
    H-->>U: Updated on Kobo (rev 4), place kept
```

### 5.7 Entitlement mapping

Field names follow the shape calibre-web and other servers have used successfully for years. Phase 0 captures confirm the minimal set Nickel accepts on 4.38.x [H8].

Below is the envelope for *The Lantern Road* at rev 4 (content_rev 3) as a device receives it the first time; the values match the examples in §5.11 and §5.12. A device that already holds content_rev 2 receives the same body as a `ChangedEntitlement` (the U2 update).

```json
{
  "NewEntitlement": {
    "BookEntitlement": {
      "Accessibility": "Full",
      "ActivePeriod": {"From": "2026-12-08T17:42:11Z"},
      "Created": "2026-11-02T20:15:03Z",
      "CrossRevisionId": "3f0c9b1e-7d2a-4c55-9a51-2b8f6a0d4e17",
      "Id": "3f0c9b1e-7d2a-4c55-9a51-2b8f6a0d4e17",
      "IsHiddenFromArchive": false,
      "IsLocked": false,
      "IsRemoved": false,
      "LastModified": "2026-12-08T17:42:11Z",
      "OriginCategory": "Imported",
      "RevisionId": "3f0c9b1e-7d2a-4c55-9a51-2b8f6a0d4e17",
      "Status": "Active"
    },
    "BookMetadata": {
      "Categories": ["00000000-0000-0000-0000-000000000001"],
      "ContributorRoles": [{"Name": "Imani Okafor"}],
      "Contributors": ["Imani Okafor"],
      "CoverImageId": "139efb8c-4750-58c0-8b08-3b71682da056",
      "CrossRevisionId": "3f0c9b1e-7d2a-4c55-9a51-2b8f6a0d4e17",
      "CurrentDisplayPrice": {"CurrencyCode": "USD", "TotalAmount": 0},
      "CurrentLoveDisplayPrice": {"TotalAmount": 0},
      "Description": "<p>Book two of the <i>Lanterns</i> serial. New chapters every Friday.</p>",
      "DownloadUrls": [
        {
          "Format": "KEPUB",
          "Platform": "Generic",
          "Size": 1288412,
          "Url": "http://192.168.1.23:28765/kobo/<device-token>/dl/3f0c9b1e-7d2a-4c55-9a51-2b8f6a0d4e17/3/54aae788b76b64a2.kepub.epub"
        }
      ],
      "EntitlementId": "3f0c9b1e-7d2a-4c55-9a51-2b8f6a0d4e17",
      "ExternalIds": [],
      "Genre": "00000000-0000-0000-0000-000000000001",
      "IsEligibleForKoboLove": false,
      "IsInternetArchive": false,
      "IsPreOrder": false,
      "IsSocialEnabled": true,
      "Language": "en",
      "PhoneticPronunciations": {},
      "PublicationDate": "2026-01-01T00:00:00Z",
      "Publisher": {"Imprint": "", "Name": ""},
      "RevisionId": "3f0c9b1e-7d2a-4c55-9a51-2b8f6a0d4e17",
      "Series": {"Name": "Lanterns", "Number": 2, "NumberFloat": 2.0, "Id": "<UUIDv5 of the normalized series name>"},
      "Title": "The Lantern Road",
      "WorkId": "3f0c9b1e-7d2a-4c55-9a51-2b8f6a0d4e17"
    }
  }
}
```

- **Removal:** a `ChangedEntitlement` with the same IDs and `BookEntitlement.IsRemoved: true`.
- **MVP update (U2):** a `ChangedEntitlement` with the full entitlement and metadata and the new `DownloadUrls`.
- **Phase 2 update (U1):** `Accessibility: "Preview"`, then a `NewEntitlement` with `"Full"`.
- **No `ReadingState`** object is sent with hub entitlements in the MVP (CR8).
- `IsSocialEnabled` is `true`, the value calibre-web sends and known to work on stock firmware. Whether `false` hides store-social features for hub books without side effects is an H8 experiment, so the value is a setting. `Series.Id` is a UUIDv5 of the normalized series name, so books in a series group together.

### 5.8 Downloads, hashing and partial-transfer recovery

- **URLs are immutable** per (`book_id`, `content_rev`) and include a hash prefix, so a URL can never serve different bytes.
- **Headers:** `Content-Length` equals the `Size` in the entitlement (P9); `ETag: "sha256:<hex>"`; `Accept-Ranges: bytes`; `206` for `Range` requests and for `If-Range` with the strong ETag; `Cache-Control: private, max-age=31536000, immutable`; `Content-Type: application/epub+zip`. HEAD is supported. Files are served from the blob store with `sendfile`.
- **Integrity:** the hub hashes while it serves. A blob that fails its hash is never served: the hub answers 500, quarantines the blob and rebuilds it from the source.
- **Progress tracking:** the union of byte ranges served per device, book and `content_rev`. All bytes served → ON_KOBO. A connection that closes early → INTERRUPTED, with a percentage.
- **On the device,** Nickel's own downloader handles retries. If it doesn't resume with `Range` [H7], a failed download restarts from zero at the next tap or sync. That's acceptable because typical artifacts are 0.5–5 MB, and books over 50 MB get an "optimize images" suggestion before publishing.
- **On the hub,** interrupted publishes never become visible (§5.3), and interrupted jobs resume from the last completed stage.
- **Laptop sleeping mid-download:** the connection drops, which is handled like a Wi-Fi loss.
- **Compression:** sync JSON responses are gzip-compressed when the request allows it; EPUBs aren't, because they're already compressed.

### 5.9 Idempotency

| Operation | Key | Effect of a replay |
|---|---|---|
| Ingest a file | `source.sha256` | Nothing happens ("already in your library") |
| Build a revision | `idempotency_key`, a hash of book_id, source hash, metadata hash, pipeline version and format | Returns the existing revision |
| Publish | (`book_id`, `rev`), unique, in one transaction | The second commit fails harmlessly |
| Sync request | Batch ID in the token | A repeated token re-derives the same difference; the device upserts by `Id` |
| Download | Immutable URL | The same bytes every time |
| `PUT .../state` | Device, `book_id` and payload hash | Duplicates are ignored; order follows arrival sequence |
| `DELETE /v1/library/{id}` | `book_id` | Always 200 |
| Laptop delete or restore | Tombstone row keyed by `book_id` | A repeat does nothing |

### 5.10 Deletion and tombstones

- **Laptop Delete or Remove from Kobo:** the book leaves the device manifest, reconciliation emits a `ChangedEntitlement` with `IsRemoved: true`, and on acknowledgment the ledger records REMOVED. Whether Nickel deletes the downloaded file and the book's annotation rows is [H13]. The UI says "removed from your Kobo" only after the acknowledgment.
- **Tombstone rows** record `deleted_at`, `reason`, `last_rev`, `restorable_until` (30 days after a laptop delete) and `merged_into`.
- **Restore within 30 days:** the book returns to the manifest, and the device receives it as a new entitlement with the same `book_id`. From Phase 2 the mirrored reading state comes with it (CR8).
- **Removal on the device** (`DELETE`) creates a `removed_on_device` tombstone for that device only. The book is never resent automatically.
- **Retention.** Tombstones matter only to log-based clients, which arrive with the Phase 3 advanced paths. They are compacted once every such client's cursor has passed them and they are more than 90 days old, and `tombstone_horizon_seq` tells a client that has fallen behind to fetch a full manifest. The Kobo path doesn't need tombstones for correctness, because the ledger records what each device holds.
- **Blob garbage collection:** a blob is deleted only when no live or retained revision, no tombstone inside its restore window, and no in-flight download refers to it.

### 5.11 Library manifest: JSON Schema

The manifest is the hub's desired state for one device. The Kobo gateway turns it into entitlements, and the Phase 3 advanced clients read it as JSON from `GET /api/v1/manifest?since=<seq>`. The canonical files are in [`docs/schemas/`](schemas/) and work with any JSON Schema 2020-12 validator. [`docs/schemas/check_schemas.py`](schemas/check_schemas.py) checks that both examples validate and that 17 deliberately broken copies are rejected, one per cross-field rule; run it in CI whenever a schema changes.

Key fields:

| Field | Meaning |
|---|---|
| `kind`, `since_seq`, `manifest_seq` | `full` lists every book that should be on the device; `delta` lists entries with `change_seq` in (`since_seq`, `manifest_seq`]. Sequence numbers are issued by the hub and never come from a clock |
| `entries[].entry` | `book` (live) or `tombstone` (removed or merged) |
| `book.delivery.policy` | `deliver`, or why the book is held: new-book cap, mid-read (CR3), user hold, or unsafe |
| `book.delivery.update_mode` | `manual_redownload` (MVP, U2) or `auto_redownload` (Phase 2, U1) |
| `book.download_path` | Immutable per content revision; includes the artifact hash prefix |
| `tombstone_horizon_seq` | Clients older than this must fetch a full manifest |

Shared definitions, [`docs/schemas/common.schema.json`](schemas/common.schema.json):

```json
{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$id": "https://ebook-sync.invalid/schemas/common.schema.json",
  "title": "ebook_sync shared definitions (v1)",
  "$defs": {
    "uuid": {
      "description": "Lower-case UUIDv4. Used for book_id, library_id and device_id.",
      "type": "string",
      "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$"
    },
    "uuid_any": {
      "description": "Lower-case UUID of any version (e.g. a calibre book uuid).",
      "type": "string",
      "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"
    },
    "sha256": {
      "description": "Lower-case hex SHA-256 digest.",
      "type": "string",
      "pattern": "^[0-9a-f]{64}$"
    },
    "semver": {
      "type": "string",
      "pattern": "^(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)$"
    },
    "timestamp": {
      "description": "RFC 3339 UTC timestamp taken from the HUB clock. Informational only: no ordering decision may depend on it.",
      "type": "string",
      "format": "date-time",
      "pattern": "Z$"
    },
    "person": {
      "type": "object",
      "additionalProperties": false,
      "required": ["name"],
      "properties": {
        "name": {"type": "string", "minLength": 1, "maxLength": 256},
        "file_as": {"type": "string", "minLength": 1, "maxLength": 256},
        "role": {"enum": ["author", "editor", "translator", "illustrator", "contributor"]}
      }
    },
    "metadata": {
      "description": "Normalized, user-visible metadata. metadata_sha256 is the SHA-256 of the RFC 8785 (JCS) serialization of this object.",
      "type": "object",
      "additionalProperties": false,
      "required": ["title", "authors", "language"],
      "properties": {
        "title": {"type": "string", "minLength": 1, "maxLength": 512},
        "sort_title": {"type": "string", "minLength": 1, "maxLength": 512},
        "authors": {
          "type": "array",
          "minItems": 1,
          "maxItems": 32,
          "items": {"$ref": "#/$defs/person"}
        },
        "series": {
          "oneOf": [
            {"type": "null"},
            {
              "type": "object",
              "additionalProperties": false,
              "required": ["name", "index"],
              "properties": {
                "name": {"type": "string", "minLength": 1, "maxLength": 256},
                "index": {"type": ["number", "null"], "minimum": 0, "maximum": 99999}
              }
            }
          ]
        },
        "language": {
          "description": "BCP 47 language tag.",
          "type": "string",
          "pattern": "^[a-z]{2,3}(-[A-Za-z0-9]{2,8})*$"
        },
        "publisher": {"type": ["string", "null"], "maxLength": 256},
        "published": {
          "description": "Partial ISO 8601 date (YYYY, YYYY-MM or YYYY-MM-DD).",
          "type": ["string", "null"],
          "pattern": "^[0-9]{4}(-[0-9]{2}(-[0-9]{2})?)?$"
        },
        "description_html": {
          "description": "Sanitized HTML; allowed elements: p, br, i, em, b, strong, ul, ol, li.",
          "type": ["string", "null"],
          "maxLength": 8000
        },
        "tags": {
          "type": "array",
          "maxItems": 64,
          "uniqueItems": true,
          "items": {"type": "string", "minLength": 1, "maxLength": 64}
        },
        "identifiers": {
          "type": "object",
          "additionalProperties": false,
          "properties": {
            "isbn13": {"type": "string", "pattern": "^97[89][0-9]{10}$"},
            "epub_unique_id": {"type": "string", "minLength": 1, "maxLength": 512},
            "calibre_uuid": {"$ref": "#/$defs/uuid_any"},
            "mobi_asin": {"type": "string", "pattern": "^[A-Z0-9]{10}$"}
          }
        }
      }
    },
    "cover": {
      "oneOf": [
        {"type": "null"},
        {
          "type": "object",
          "additionalProperties": false,
          "required": ["image_id", "sha256", "width", "height", "generated"],
          "properties": {
            "image_id": {
              "description": "Kobo CoverImageId: a UUIDv5, in the hub's namespace, of 'cover:' + book_id + ':' + the cover SHA-256. It is UUID-shaped like store image IDs, and changes whenever the cover bytes change, so the device refetches it.",
              "type": "string",
              "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-5[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$"
            },
            "sha256": {"$ref": "#/$defs/sha256"},
            "width": {"type": "integer", "minimum": 1, "maximum": 1264},
            "height": {"type": "integer", "minimum": 1, "maximum": 1680},
            "generated": {
              "description": "true when synthesized from title/author because the source had no usable cover.",
              "type": "boolean"
            }
          }
        }
      ]
    },
    "artifact": {
      "description": "The exact bytes a device downloads for a content revision.",
      "type": "object",
      "additionalProperties": false,
      "required": ["format", "renderer", "sha256", "size"],
      "properties": {
        "format": {"enum": ["kepub", "epub"]},
        "renderer": {"enum": ["kepub_webkit", "adobe_rmsdk"]},
        "sha256": {"$ref": "#/$defs/sha256"},
        "size": {"type": "integer", "minimum": 1, "maximum": 209715200}
      },
      "allOf": [
        {
          "if": {"properties": {"format": {"const": "kepub"}}},
          "then": {"properties": {"renderer": {"const": "kepub_webkit"}}}
        },
        {
          "if": {"properties": {"format": {"const": "epub"}}},
          "then": {"properties": {"renderer": {"const": "adobe_rmsdk"}}}
        }
      ]
    }
  }
}
```

Library manifest, [`docs/schemas/library-manifest.schema.json`](schemas/library-manifest.schema.json):

```json
{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$id": "https://ebook-sync.invalid/schemas/library-manifest.schema.json",
  "title": "ebook_sync library manifest (v1)",
  "description": "Desired state of the hub library for ONE device at hub sequence number manifest_seq. kind=full lists every book that should be on the device; kind=delta lists entries whose change_seq is in (since_seq, manifest_seq], tombstones included. The Kobo gateway derives Kobo sync envelopes from it; Phase 3 advanced clients read it from GET /api/v1/manifest.",
  "type": "object",
  "additionalProperties": false,
  "required": [
    "schema_version", "library_id", "device_id", "kind", "since_seq", "manifest_seq",
    "tombstone_horizon_seq", "generated_at", "entries", "has_more", "next_cursor"
  ],
  "properties": {
    "schema_version": {"const": "1.0"},
    "library_id": {"$ref": "common.schema.json#/$defs/uuid"},
    "device_id": {"$ref": "common.schema.json#/$defs/uuid"},
    "kind": {"enum": ["full", "delta"]},
    "since_seq": {
      "description": "Exclusive lower bound of the change_seq range covered. Always 0 for kind=full.",
      "type": "integer",
      "minimum": 0
    },
    "manifest_seq": {
      "description": "Highest change_seq reflected. Hub-issued, strictly increasing, clock-independent.",
      "type": "integer",
      "minimum": 0
    },
    "tombstone_horizon_seq": {
      "description": "Tombstones with change_seq <= this value have been compacted. A client whose since_seq is below it must request kind=full.",
      "type": "integer",
      "minimum": 0
    },
    "generated_at": {"$ref": "common.schema.json#/$defs/timestamp"},
    "entries": {
      "type": "array",
      "maxItems": 500,
      "items": {"oneOf": [{"$ref": "#/$defs/book"}, {"$ref": "#/$defs/tombstone"}]}
    },
    "has_more": {"type": "boolean"},
    "next_cursor": {"type": ["string", "null"], "pattern": "^[A-Za-z0-9_-]{16,512}$"}
  },
  "allOf": [
    {
      "if": {"properties": {"kind": {"const": "full"}}},
      "then": {"properties": {"since_seq": {"const": 0}}}
    },
    {
      "if": {"properties": {"has_more": {"const": true}}},
      "then": {"properties": {"next_cursor": {"type": "string"}}},
      "else": {"properties": {"next_cursor": {"type": "null"}}}
    }
  ],
  "$defs": {
    "book": {
      "type": "object",
      "additionalProperties": false,
      "required": [
        "entry", "book_id", "change_seq", "rev", "content_rev", "metadata_rev", "metadata",
        "metadata_sha256", "artifact", "download_path", "sideload_path", "cover", "delivery"
      ],
      "properties": {
        "entry": {"const": "book"},
        "book_id": {"$ref": "common.schema.json#/$defs/uuid"},
        "change_seq": {"type": "integer", "minimum": 1},
        "rev": {"type": "integer", "minimum": 1},
        "content_rev": {"type": "integer", "minimum": 1},
        "metadata_rev": {"type": "integer", "minimum": 1},
        "metadata": {"$ref": "common.schema.json#/$defs/metadata"},
        "metadata_sha256": {"$ref": "common.schema.json#/$defs/sha256"},
        "artifact": {"$ref": "common.schema.json#/$defs/artifact"},
        "download_path": {
          "description": "Relative to the device's endpoint base (/kobo/<token>). Immutable per (book_id, content_rev); the file name is the first 16 hex chars of artifact.sha256.",
          "type": "string",
          "pattern": "^/dl/[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}/[1-9][0-9]*/[0-9a-f]{16}\\.(kepub\\.epub|epub)$"
        },
        "sideload_path": {
          "description": "Phase 3 advanced paths only: device path under /mnt/onboard, frozen at first delivery and never renamed (path = Nickel ContentID). null for Kobo-sync delivery.",
          "type": ["string", "null"],
          "pattern": "^ebook_sync/[0-9a-f]{8}-[a-z0-9-]{1,80}\\.(kepub\\.epub|epub)$"
        },
        "cover": {"$ref": "common.schema.json#/$defs/cover"},
        "delivery": {
          "type": "object",
          "additionalProperties": false,
          "required": ["policy", "hold_reason", "update_mode", "device_content_rev", "anchor_risk"],
          "properties": {
            "policy": {
              "enum": ["deliver", "hold_new_book_cap", "hold_reading", "hold_user", "hold_unsafe"]
            },
            "hold_reason": {"type": ["string", "null"], "maxLength": 256},
            "update_mode": {
              "description": "none = device has (or will first receive) this content_rev; manual_redownload = MVP update (device drops its copy, user taps the book); auto_redownload = Phase 2 two-phase entitlement flip.",
              "enum": ["none", "manual_redownload", "auto_redownload"]
            },
            "device_content_rev": {
              "description": "content_rev the device is known to hold; null if never delivered.",
              "type": ["integer", "null"],
              "minimum": 1
            },
            "anchor_risk": {"enum": ["none", "low", "high", "unknown"]}
          },
          "allOf": [
            {
              "if": {"properties": {"policy": {"const": "deliver"}}},
              "then": {"properties": {"hold_reason": {"type": "null"}}},
              "else": {"properties": {"hold_reason": {"type": "string"}}}
            }
          ]
        }
      }
    },
    "tombstone": {
      "type": "object",
      "additionalProperties": false,
      "required": [
        "entry", "book_id", "change_seq", "deleted_at", "reason", "last_rev", "restorable_until",
        "merged_into"
      ],
      "properties": {
        "entry": {"const": "tombstone"},
        "book_id": {"$ref": "common.schema.json#/$defs/uuid"},
        "change_seq": {"type": "integer", "minimum": 1},
        "deleted_at": {"$ref": "common.schema.json#/$defs/timestamp"},
        "reason": {
          "enum": [
            "deleted_on_laptop", "removed_from_device_only", "removed_on_device",
            "merged_duplicate", "withdrawn_unsafe"
          ]
        },
        "last_rev": {"type": "integer", "minimum": 1},
        "restorable_until": {
          "oneOf": [{"type": "null"}, {"$ref": "common.schema.json#/$defs/timestamp"}]
        },
        "merged_into": {"oneOf": [{"type": "null"}, {"$ref": "common.schema.json#/$defs/uuid"}]}
      },
      "allOf": [
        {
          "if": {"properties": {"reason": {"const": "merged_duplicate"}}},
          "then": {"properties": {"merged_into": {"$ref": "common.schema.json#/$defs/uuid"}}},
          "else": {"properties": {"merged_into": {"type": "null"}}}
        }
      ]
    }
  }
}
```

<details>
<summary>Example: a delta manifest with an update, a held new book, a deletion and a merge (<code>docs/schemas/examples/library-manifest.delta.example.json</code>)</summary>

```json
{
  "schema_version": "1.0",
  "library_id": "0e1f2a3b-4c5d-4e6f-8a9b-0c1d2e3f4a5b",
  "device_id": "7d8e9f0a-1b2c-4d3e-a4f5-6a7b8c9d0e1f",
  "kind": "delta",
  "since_seq": 1287,
  "manifest_seq": 1291,
  "tombstone_horizon_seq": 1102,
  "generated_at": "2026-12-08T17:45:30Z",
  "entries": [
    {
      "entry": "tombstone",
      "book_id": "c1d2e3f4-a5b6-4c7d-8e9f-0a1b2c3d4e5f",
      "change_seq": 1288,
      "deleted_at": "2026-12-08T09:12:44Z",
      "reason": "deleted_on_laptop",
      "last_rev": 2,
      "restorable_until": "2027-01-07T09:12:44Z",
      "merged_into": null
    },
    {
      "entry": "book",
      "book_id": "3f0c9b1e-7d2a-4c55-9a51-2b8f6a0d4e17",
      "change_seq": 1289,
      "rev": 4,
      "content_rev": 3,
      "metadata_rev": 2,
      "metadata": {
        "title": "The Lantern Road",
        "sort_title": "Lantern Road, The",
        "authors": [{"name": "Imani Okafor", "file_as": "Okafor, Imani", "role": "author"}],
        "series": {"name": "Lanterns", "index": 2},
        "language": "en",
        "publisher": null,
        "published": "2026",
        "description_html": "<p>Book two of the <i>Lanterns</i> serial. New chapters every Friday.</p>",
        "tags": ["serial", "fantasy"],
        "identifiers": {"epub_unique_id": "urn:uuid:6f1e2d3c-4b5a-4968-8776-655443322110"}
      },
      "metadata_sha256": "450c27a11f8bde96e05e2a730a051ddbd4832f039bf4ce314349b19ddb6b080b",
      "artifact": {
        "format": "kepub",
        "renderer": "kepub_webkit",
        "sha256": "54aae788b76b64a28331f2e867b929186b29627405726fae2cd548be3edb599c",
        "size": 1288412
      },
      "download_path": "/dl/3f0c9b1e-7d2a-4c55-9a51-2b8f6a0d4e17/3/54aae788b76b64a2.kepub.epub",
      "sideload_path": null,
      "cover": {
        "image_id": "139efb8c-4750-58c0-8b08-3b71682da056",
        "sha256": "687e6638de65068a85e68037357502d53b7e27500e15a617c6c003b3980b21ba",
        "width": 1264,
        "height": 1680,
        "generated": false
      },
      "delivery": {
        "policy": "deliver",
        "hold_reason": null,
        "update_mode": "manual_redownload",
        "device_content_rev": 2,
        "anchor_risk": "low"
      }
    },
    {
      "entry": "book",
      "book_id": "8b2e6d40-1c3f-4a7e-b0d9-5e6f7a8b9c0d",
      "change_seq": 1290,
      "rev": 1,
      "content_rev": 1,
      "metadata_rev": 1,
      "metadata": {
        "title": "A Field Guide to Small Rivers",
        "sort_title": "Field Guide to Small Rivers, A",
        "authors": [{"name": "Tomas Lindqvist", "file_as": "Lindqvist, Tomas", "role": "author"}],
        "series": null,
        "language": "en",
        "publisher": null,
        "published": null,
        "description_html": null,
        "tags": [],
        "identifiers": {}
      },
      "metadata_sha256": "9a58dc6b9ae1eea6aeffae3873c4374d86cc75e5bf5043b701ef3173817e565f",
      "artifact": {
        "format": "kepub",
        "renderer": "kepub_webkit",
        "sha256": "27421dc4947ade0b6f168d2f46a0ff0309acf55092be3a6eb77907230302475f",
        "size": 412906
      },
      "download_path": "/dl/8b2e6d40-1c3f-4a7e-b0d9-5e6f7a8b9c0d/1/27421dc4947ade0b.kepub.epub",
      "sideload_path": null,
      "cover": {
        "image_id": "bf38ca9f-9ca3-590f-9296-3e97982dc4e9",
        "sha256": "120fae32c4f36eef93a257138d3dfa3d28b2aa90cf2692bbc7ac7e8de02d3bdf",
        "width": 1264,
        "height": 1680,
        "generated": true
      },
      "delivery": {
        "policy": "hold_new_book_cap",
        "hold_reason": "New-book cap for this sync session reached; queued for the next Sync.",
        "update_mode": "none",
        "device_content_rev": null,
        "anchor_risk": "none"
      }
    },
    {
      "entry": "tombstone",
      "book_id": "5a6b7c8d-9e0f-4a1b-9c2d-3e4f5a6b7c8d",
      "change_seq": 1291,
      "deleted_at": "2026-12-08T17:44:02Z",
      "reason": "merged_duplicate",
      "last_rev": 1,
      "restorable_until": null,
      "merged_into": "3f0c9b1e-7d2a-4c55-9a51-2b8f6a0d4e17"
    }
  ],
  "has_more": false,
  "next_cursor": null
}
```

</details>

### 5.12 Book revision record: JSON Schema

One immutable record per revision. The schema enforces the invariants the protocol relies on: rev 1 has no parent and is `initial`; only rollback revisions carry `rollback_of_rev`; metadata-only revisions reuse their parent's artifact and have no content diff; a published revision passed validation; and only DRM-free sources ever produce a revision.

[`docs/schemas/book-revision.schema.json`](schemas/book-revision.schema.json):

```json
{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$id": "https://ebook-sync.invalid/schemas/book-revision.schema.json",
  "title": "ebook_sync book revision record (v1)",
  "description": "Immutable record of one revision of one book. Written by the pipeline with state=building; becomes visible to devices only when it turns 'published' in the same SQLite transaction that advances books.current_rev. Afterwards only state and state_changed_at may change.",
  "type": "object",
  "additionalProperties": false,
  "required": [
    "schema_version", "book_id", "rev", "revision_id", "parent_rev", "content_rev", "metadata_rev",
    "created_at", "created_by", "change_kinds", "rollback_of_rev", "idempotency_key", "source",
    "metadata", "metadata_sha256", "artifact", "artifact_rebuilt", "cover", "content_fingerprint",
    "diff_from_parent", "pipeline", "validation", "push_policy", "state", "state_changed_at"
  ],
  "properties": {
    "schema_version": {"const": "1.0"},
    "book_id": {"$ref": "common.schema.json#/$defs/uuid"},
    "rev": {
      "description": "Per-book revision number; +1 for every published change of any kind; never reused or decremented.",
      "type": "integer",
      "minimum": 1
    },
    "revision_id": {
      "description": "<book_id>@<rev>. Internal only: this is NOT the Kobo RevisionId, which always equals book_id.",
      "type": "string",
      "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}@[1-9][0-9]*$"
    },
    "parent_rev": {"type": ["integer", "null"], "minimum": 1},
    "content_rev": {
      "description": "Increments only when the device artifact bytes change.",
      "type": "integer",
      "minimum": 1
    },
    "metadata_rev": {
      "description": "Increments only when metadata_sha256 or the cover changes.",
      "type": "integer",
      "minimum": 1
    },
    "created_at": {"$ref": "common.schema.json#/$defs/timestamp"},
    "created_by": {
      "enum": [
        "drop", "watch_folder", "metadata_edit", "cover_edit", "rollback", "renderer_switch",
        "pipeline_fix"
      ]
    },
    "change_kinds": {
      "type": "array",
      "minItems": 1,
      "uniqueItems": true,
      "items": {
        "enum": ["initial", "content", "metadata", "cover", "renderer", "pipeline", "rollback"]
      }
    },
    "rollback_of_rev": {"type": ["integer", "null"], "minimum": 1},
    "idempotency_key": {
      "description": "SHA-256 over (book_id, source.sha256, metadata_sha256, pipeline.version, artifact.format). Re-processing identical input yields the same key and no new revision.",
      "$ref": "common.schema.json#/$defs/sha256"
    },
    "source": {
      "type": "object",
      "additionalProperties": false,
      "required": [
        "sha256", "size", "original_filename", "origin_path_hint", "detected_format",
        "format_details", "embedded_identifiers", "drm"
      ],
      "properties": {
        "sha256": {"$ref": "common.schema.json#/$defs/sha256"},
        "size": {"type": "integer", "minimum": 1, "maximum": 314572800},
        "original_filename": {"type": "string", "minLength": 1, "maxLength": 1024},
        "origin_path_hint": {
          "description": "Last known location in the watched Kobo folder. A matching hint, never identity.",
          "type": ["string", "null"],
          "maxLength": 4096
        },
        "detected_format": {
          "description": "From magic bytes, not the file extension.",
          "enum": ["epub", "mobi", "txt"]
        },
        "format_details": {
          "type": "object",
          "additionalProperties": false,
          "properties": {
            "epub_version": {"enum": ["2.0", "3.0", "3.1", "3.2", "3.3"]},
            "fixed_layout": {"type": "boolean"},
            "mobi_variant": {"enum": ["mobi6", "kf8", "hybrid"]},
            "txt_encoding": {"type": "string", "minLength": 1, "maxLength": 32},
            "txt_encoding_confidence": {"type": "number", "minimum": 0, "maximum": 1},
            "txt_encoding_user_confirmed": {"type": "boolean"},
            "txt_chapter_strategy": {"enum": ["headings", "separators", "fixed_size"]},
            "txt_reflowed": {"type": "boolean"}
          }
        },
        "embedded_identifiers": {
          "type": "array",
          "maxItems": 16,
          "items": {
            "type": "object",
            "additionalProperties": false,
            "required": ["scheme", "value"],
            "properties": {
              "scheme": {
                "enum": [
                  "epub_unique_id", "isbn", "calibre_uuid", "mobi_asin", "ebsync_book_id", "other"
                ]
              },
              "value": {"type": "string", "minLength": 1, "maxLength": 512}
            }
          }
        },
        "drm": {
          "description": "Only DRM-free sources ever produce a revision; rejected files are logged as intake events, not revisions.",
          "enum": ["none", "font_obfuscation_only"]
        }
      }
    },
    "metadata": {"$ref": "common.schema.json#/$defs/metadata"},
    "metadata_sha256": {"$ref": "common.schema.json#/$defs/sha256"},
    "user_edits": {
      "description": "The details the user set. They keep their value when a new version of the file arrives. Absent in records written before ebook_sync 1.2.",
      "type": "array",
      "uniqueItems": true,
      "items": {
        "enum": ["title", "authors", "series", "description", "tags", "language", "cover"]
      }
    },
    "artifact": {"$ref": "common.schema.json#/$defs/artifact"},
    "artifact_rebuilt": {
      "description": "false for metadata-/cover-only revisions, which reuse the parent artifact bytes so the device copy stays valid.",
      "type": "boolean"
    },
    "cover": {"$ref": "common.schema.json#/$defs/cover"},
    "content_fingerprint": {
      "type": "object",
      "additionalProperties": false,
      "required": ["algorithm", "overall_sha256", "spine"],
      "properties": {
        "algorithm": {"const": "ebsync-text-v1"},
        "overall_sha256": {"$ref": "common.schema.json#/$defs/sha256"},
        "spine": {
          "type": "array",
          "minItems": 1,
          "maxItems": 10000,
          "items": {
            "type": "object",
            "additionalProperties": false,
            "required": ["href", "text_sha256", "chars", "paragraphs", "paragraph_hashes_blob"],
            "properties": {
              "href": {"type": "string", "minLength": 1, "maxLength": 1024},
              "text_sha256": {"$ref": "common.schema.json#/$defs/sha256"},
              "chars": {"type": "integer", "minimum": 0},
              "paragraphs": {"type": "integer", "minimum": 0},
              "paragraph_hashes_blob": {
                "description": "CAS blob holding the ordered per-paragraph hash list used for anchor-safety analysis.",
                "$ref": "common.schema.json#/$defs/sha256"
              }
            }
          }
        }
      }
    },
    "diff_from_parent": {
      "oneOf": [
        {"type": "null"},
        {
          "type": "object",
          "additionalProperties": false,
          "required": [
            "compared_to_content_rev", "text_change_ratio", "renderer_changed", "anchor_risk",
            "spine_changes"
          ],
          "properties": {
            "compared_to_content_rev": {"type": "integer", "minimum": 1},
            "text_change_ratio": {"type": "number", "minimum": 0, "maximum": 1},
            "renderer_changed": {"type": "boolean"},
            "anchor_risk": {"enum": ["none", "low", "high"]},
            "spine_changes": {
              "description": "May list only changed items; items absent from the list are unchanged.",
              "type": "array",
              "maxItems": 20000,
              "items": {
                "type": "object",
                "additionalProperties": false,
                "required": ["href", "change", "previous_href", "first_changed_paragraph"],
                "properties": {
                  "href": {"type": "string", "minLength": 1, "maxLength": 1024},
                  "change": {
                    "enum": [
                      "unchanged", "markup_only", "text_changed", "added", "removed", "path_pinned"
                    ]
                  },
                  "previous_href": {"type": ["string", "null"], "maxLength": 1024},
                  "first_changed_paragraph": {
                    "description": "0-based index of the first paragraph whose text differs. koboSpans before it are byte-identical to the compared revision. null for unchanged, markup_only, added and removed items.",
                    "type": ["integer", "null"],
                    "minimum": 0
                  }
                }
              }
            }
          }
        }
      ]
    },
    "pipeline": {
      "type": "object",
      "additionalProperties": false,
      "required": ["version", "span_algo", "steps"],
      "properties": {
        "version": {"$ref": "common.schema.json#/$defs/semver"},
        "span_algo": {
          "description": "koboSpan numbering implementation. Updates reuse the span_algo of the revision the device holds (sticky pipeline).",
          "type": "string",
          "pattern": "^kepubify/[0-9]+\\.[0-9]+\\.[0-9]+$"
        },
        "steps": {
          "type": "array",
          "minItems": 1,
          "items": {
            "type": "object",
            "additionalProperties": false,
            "required": ["step", "status", "duration_ms"],
            "properties": {
              "step": {
                "enum": [
                  "sniff", "safety_gate", "drm_check", "epub_normalize", "mobi_extract",
                  "txt_structure", "metadata_normalize", "cover_normalize", "kepubify", "lint",
                  "package", "publish"
                ]
              },
              "status": {"enum": ["ok", "warned", "skipped", "failed"]},
              "duration_ms": {"type": "integer", "minimum": 0},
              "tool_version": {"type": "string", "maxLength": 64}
            }
          }
        }
      }
    },
    "validation": {
      "type": "object",
      "additionalProperties": false,
      "required": ["status", "findings", "measured"],
      "properties": {
        "status": {"enum": ["pass", "pass_with_warnings", "fail"]},
        "findings": {
          "type": "array",
          "maxItems": 500,
          "items": {
            "type": "object",
            "additionalProperties": false,
            "required": ["code", "severity", "message", "path"],
            "properties": {
              "code": {"type": "string", "pattern": "^[A-Z]{3,5}-[0-9]{3}$"},
              "severity": {"enum": ["info", "warn", "error"]},
              "message": {"type": "string", "minLength": 1, "maxLength": 1024},
              "path": {"type": ["string", "null"], "maxLength": 1024}
            }
          }
        },
        "measured": {
          "description": "Measured complexity of the artifact; limits are enforced by the lint step (see plan section 4.3), not by this schema.",
          "type": "object",
          "additionalProperties": false,
          "required": [
            "max_xhtml_bytes", "max_dom_nodes", "max_dom_depth", "max_image_pixels",
            "total_uncompressed_bytes"
          ],
          "properties": {
            "max_xhtml_bytes": {"type": "integer", "minimum": 0},
            "max_dom_nodes": {"type": "integer", "minimum": 0},
            "max_dom_depth": {"type": "integer", "minimum": 0},
            "max_image_pixels": {"type": "integer", "minimum": 0},
            "total_uncompressed_bytes": {"type": "integer", "minimum": 0}
          }
        }
      }
    },
    "push_policy": {"enum": ["immediate", "defer_if_reading", "defer_until_finished", "manual"]},
    "state": {
      "enum": ["building", "published", "superseded", "withdrawn", "failed", "gc_eligible"]
    },
    "state_changed_at": {"$ref": "common.schema.json#/$defs/timestamp"}
  },
  "allOf": [
    {
      "if": {"properties": {"rev": {"const": 1}}},
      "then": {
        "properties": {
          "parent_rev": {"type": "null"},
          "diff_from_parent": {"type": "null"},
          "artifact_rebuilt": {"const": true},
          "change_kinds": {"contains": {"const": "initial"}}
        }
      },
      "else": {
        "properties": {
          "parent_rev": {"type": "integer"},
          "change_kinds": {"not": {"contains": {"const": "initial"}}}
        }
      }
    },
    {
      "if": {"properties": {"change_kinds": {"contains": {"const": "rollback"}}}},
      "then": {"properties": {"rollback_of_rev": {"type": "integer"}}},
      "else": {"properties": {"rollback_of_rev": {"type": "null"}}}
    },
    {
      "if": {"properties": {"artifact_rebuilt": {"const": false}}},
      "then": {
        "properties": {
          "change_kinds": {"items": {"enum": ["metadata", "cover", "rollback"]}},
          "diff_from_parent": {"type": "null"}
        }
      }
    },
    {
      "if": {"properties": {"state": {"enum": ["published", "superseded"]}}},
      "then": {
        "properties": {
          "validation": {"properties": {"status": {"enum": ["pass", "pass_with_warnings"]}}}
        }
      }
    }
  ]
}
```

<details>
<summary>Example: rev 4 of a weekly serial (two chapters added, one edited; spine trimmed to five items) (<code>docs/schemas/examples/book-revision.example.json</code>)</summary>

```json
{
  "schema_version": "1.0",
  "book_id": "3f0c9b1e-7d2a-4c55-9a51-2b8f6a0d4e17",
  "rev": 4,
  "revision_id": "3f0c9b1e-7d2a-4c55-9a51-2b8f6a0d4e17@4",
  "parent_rev": 3,
  "content_rev": 3,
  "metadata_rev": 2,
  "created_at": "2026-12-08T17:42:09Z",
  "created_by": "watch_folder",
  "change_kinds": ["content"],
  "rollback_of_rev": null,
  "idempotency_key": "d6b88c199935f508304339662689aab16380c20ba49a0c3a91dc7803994e3181",
  "source": {
    "sha256": "f0aa6026098e72b7e397dc4f32325b6cb876e563410a667208ba8760315bbf0b",
    "size": 1203344,
    "original_filename": "The Lantern Road - Imani Okafor.epub",
    "origin_path_hint": "~/Books/Kobo/Serials/The Lantern Road - Imani Okafor.epub",
    "detected_format": "epub",
    "format_details": {"epub_version": "3.0", "fixed_layout": false},
    "embedded_identifiers": [
      {"scheme": "epub_unique_id", "value": "urn:uuid:6f1e2d3c-4b5a-4968-8776-655443322110"}
    ],
    "drm": "none"
  },
  "metadata": {
    "title": "The Lantern Road",
    "sort_title": "Lantern Road, The",
    "authors": [{"name": "Imani Okafor", "file_as": "Okafor, Imani", "role": "author"}],
    "series": {"name": "Lanterns", "index": 2},
    "language": "en",
    "publisher": null,
    "published": "2026",
    "description_html": "<p>Book two of the <i>Lanterns</i> serial. New chapters every Friday.</p>",
    "tags": ["serial", "fantasy"],
    "identifiers": {"epub_unique_id": "urn:uuid:6f1e2d3c-4b5a-4968-8776-655443322110"}
  },
  "metadata_sha256": "450c27a11f8bde96e05e2a730a051ddbd4832f039bf4ce314349b19ddb6b080b",
  "artifact": {
    "format": "kepub",
    "renderer": "kepub_webkit",
    "sha256": "54aae788b76b64a28331f2e867b929186b29627405726fae2cd548be3edb599c",
    "size": 1288412
  },
  "artifact_rebuilt": true,
  "cover": {
    "image_id": "139efb8c-4750-58c0-8b08-3b71682da056",
    "sha256": "687e6638de65068a85e68037357502d53b7e27500e15a617c6c003b3980b21ba",
    "width": 1264,
    "height": 1680,
    "generated": false
  },
  "content_fingerprint": {
    "algorithm": "ebsync-text-v1",
    "overall_sha256": "bdb990b4e3d86433a96420eda1ac3fbd082f93dfee4e2fdf76c796b210e4ee73",
    "spine": [
      {
        "href": "Text/ch001.xhtml",
        "text_sha256": "b80d375301f0ab6e48a7667ba9fdf468d556f9c2fe060b57d5aae1c61a0a61ce",
        "chars": 18233,
        "paragraphs": 96,
        "paragraph_hashes_blob": "7fdc231916f8eaa90533343cde99689b1b4f77ba6a20f1a037d174daee154633"
      },
      {
        "href": "Text/ch021.xhtml",
        "text_sha256": "19342c55cf5547115d70f8b6d7ca47e54d4bf623aba0730a023808c9ee79a39e",
        "chars": 20410,
        "paragraphs": 104,
        "paragraph_hashes_blob": "40e518963972c186baa69f2b25aaf9bd008e2902f0e3ef553cb36b6efae86390"
      },
      {
        "href": "Text/ch022.xhtml",
        "text_sha256": "030fbdbd80cb87257af236ac9f24f77e27ff00c466444e94b08204b70b68b35d",
        "chars": 19876,
        "paragraphs": 101,
        "paragraph_hashes_blob": "0d56225ba9721ba7c49eaec0a1265b91be4cdc5b64b24af0c6e74c634397f403"
      },
      {
        "href": "Text/ch023.xhtml",
        "text_sha256": "533760bac4c68a52e83b1f690914c145fd530a3b5226f38167add7471db25f38",
        "chars": 21002,
        "paragraphs": 110,
        "paragraph_hashes_blob": "8c309824365f66d4ab1cc9ce7bac290a7381d00b3651dc67ed5e23b6dbbced4e"
      },
      {
        "href": "Text/ch024.xhtml",
        "text_sha256": "770a7b41d7cf1bc393786318f317b7180c92295dbaa3a34069fbd6fb708357cf",
        "chars": 17654,
        "paragraphs": 92,
        "paragraph_hashes_blob": "c7c842be0d1bbd3aaaeaca250f6f43f21ecceb88a8b76d3772ed2095909fceee"
      }
    ]
  },
  "diff_from_parent": {
    "compared_to_content_rev": 2,
    "text_change_ratio": 0.071,
    "renderer_changed": false,
    "anchor_risk": "low",
    "spine_changes": [
      {
        "href": "Text/ch022.xhtml",
        "change": "text_changed",
        "previous_href": "Text/ch022.xhtml",
        "first_changed_paragraph": 37
      },
      {
        "href": "Text/ch023.xhtml",
        "change": "added",
        "previous_href": null,
        "first_changed_paragraph": null
      },
      {
        "href": "Text/ch024.xhtml",
        "change": "added",
        "previous_href": null,
        "first_changed_paragraph": null
      }
    ]
  },
  "pipeline": {
    "version": "1.0.0",
    "span_algo": "kepubify/4.0.4",
    "steps": [
      {"step": "sniff", "status": "ok", "duration_ms": 3},
      {"step": "safety_gate", "status": "ok", "duration_ms": 41},
      {"step": "drm_check", "status": "ok", "duration_ms": 2},
      {"step": "epub_normalize", "status": "warned", "duration_ms": 188},
      {"step": "metadata_normalize", "status": "ok", "duration_ms": 6},
      {"step": "cover_normalize", "status": "ok", "duration_ms": 95},
      {"step": "kepubify", "status": "ok", "duration_ms": 412, "tool_version": "4.0.4"},
      {"step": "lint", "status": "ok", "duration_ms": 77},
      {"step": "package", "status": "ok", "duration_ms": 58},
      {"step": "publish", "status": "ok", "duration_ms": 12}
    ]
  },
  "validation": {
    "status": "pass_with_warnings",
    "findings": [
      {
        "code": "CSS-014",
        "severity": "warn",
        "message": "Removed remote @font-face source (network fetches are not allowed in device artifacts).",
        "path": "Styles/style.css"
      }
    ],
    "measured": {
      "max_xhtml_bytes": 61234,
      "max_dom_nodes": 2210,
      "max_dom_depth": 9,
      "max_image_pixels": 2123520,
      "total_uncompressed_bytes": 3482113
    }
  },
  "push_policy": "defer_if_reading",
  "state": "published",
  "state_changed_at": "2026-12-08T17:42:11Z"
}
```

</details>

### 5.13 Hub data model (SQLite)

| Table | Key columns |
|---|---|
| `books` | `book_id` PK, `current_rev`, `status` (active, trashed, merged), `merged_into`, `renderer_pref`, `push_policy_override`, `origin_path_hint` |
| `revisions` | (`book_id`, `rev`) PK, `record_json` (schema §5.12), `content_rev`, `metadata_rev`, `artifact_sha256`, `source_sha256`, `state` |
| `blobs` | `sha256` PK, `size`, `kind` (source, artifact, cover, paragraph hashes), `refcount`, `last_served_at` |
| `changes` | `change_seq` INTEGER PRIMARY KEY AUTOINCREMENT, `book_id`, `rev`, `kind` (upsert, tombstone) |
| `tombstones` | `book_id` PK, `change_seq`, `deleted_at`, `reason`, `last_rev`, `restorable_until`, `merged_into` |
| `devices` | `device_id` PK, `token_hash` (SHA-256), `hmac_key`, `serial`, `model`, `firmware`, `bound_at`, `last_contact_at`, `last_ip`, `endpoint_url`, `mode` |
| `device_books` (the ledger) | (`device_id`, `book_id`) PK, `state`, `delivered_content_rev`, `delivered_metadata_rev`, `pending_batch`, `acked_at`, `bytes_served_ranges`, `downloaded_at`, `removed_reason` |
| `sync_batches` | `batch_id` PK, `device_id`, `session_id`, `envelopes_summary_json`, `created_at`, `acked_at` |
| `reading_states` | (`device_id`, `book_id`) PK, `status`, `progress_pct`, `location_source`, `location_value`, `device_last_modified`, `received_seq`, `raw_json` |
| `jobs` | `job_id` PK, `kind`, `stage`, `payload_json`, `attempts`, `state` |
| `events` | Local audit log, rotated after 30 days |

---

## 6. Device State & Failure Modes

### 6.1 What the hub can and cannot know

**Known:** the device's serial number, model and firmware (from USB at pairing, and from request headers afterwards if Nickel sends them [H8]); last contact and IP address; which batches were acknowledged; bytes served per download; reading-state PUTs (status, location, progress); and removals made on the device.

**Not known:** free space; whether Nickel's import succeeded after a complete download (inferred from later state PUTs); highlights and notes (unless [H12]); battery level; Wi-Fi state; and whether a book is open right now.

### 6.2 Failure modes

| ID | Failure | Symptom | Detection | Mitigation and recovery |
|---|---|---|---|---|
| F1 | **Path identity drift** (sideloading): a rename or move creates a new `ContentID` and orphans progress and annotations | A duplicate book; lost place | — | The sync path has no device path. Phase 3 paths freeze paths forever |
| F2 | **Entitlement identity drift**: a changed `RevisionId` or `Id` | A duplicate book with stale progress | Ledger audit; duplicate query in AT-08 and AT-09 | IDs are constants (D6) |
| F3 | **Copy cleared but not downloaded again** (U2) | After Sync, the book shows as not downloaded | Ledger reaches COPY_CLEARED with no download | Expected in the MVP: the laptop tells the user to tap the book. Phase 2 U1 [H4] |
| F4 | **Old files left behind** in `.kobo/kepub/` after re-downloads (reported) | Storage slowly consumed | USB audit in the lab | Measure [H3]; if real, a USB "tidy up" tool in the app's maintenance menu |
| F5 | **New-book cap** (~5 automatic downloads per sync) | Some books need a tap | Ledger: ACKED with no download | Hold back the rest, so every announced book downloads; "N more at your next Sync" |
| F6 | **Re-scan and import storms** (sideload paths): many files trigger long "Importing content" runs and battery drain | A slow, draining device | — | The sync path never triggers rescans. The Phase 3 agent rescans once per batch |
| F7 | **A malformed book makes the renderer spin, crash, or crash repeatedly** (for example if Nickel retries processing the book at startup) | A warm, draining device; reboot loops | User report; no state PUTs after a download | Pipeline budgets and sanitization (§4.3, §7.5); fuzzed corpus as a release gate (AT-18); Adobe-renderer fallback; withdrawal; runbook in §6.4 |
| F8 | **Wi-Fi sleeps mid-sync or mid-download** | A partial batch or download | Missing acknowledgment; INTERRUPTED | Small batches; acknowledgment per batch; immutable URLs; Range support; retry at the next Sync; image optimization for large books |
| F9 | **Laptop asleep, offline or away** | The Kobo shows a sync error | Gap in contact | Clear messaging. Stay-awake while deliveries are pending: an OS power assertion for up to 30 minutes after a drop, on AC power only. Phase 3 headless hub |
| F10 | **Firewall blocks inbound connections** (macOS application firewall and Local Network permission; Windows "Public" profile; ufw or firewalld; third-party security suites) | No contact after pairing | Onboarding watchdog | Guided fix per OS; on Windows the installer adds a rule for the private profile only |
| F11 | **The network blocks device-to-device traffic** (client isolation, guest networks, campus or hotel Wi-Fi, separate IoT networks), or a **VPN** captures or blocks LAN traffic | No contact | Watchdog, plus the reachability page in the Kobo's browser | Explain; suggest the home network; Phase 3 relay |
| F12 | **The laptop's IP address changes** (DHCP) | The Kobo can't reach the hub | The hub compares its current LAN address with the paired endpoint | DHCP reservation at onboarding; an alert within 5 minutes; one-click USB re-pointing; Phase 3 stable name |
| F13 | **Endpoint reset** by a firmware update, a factory reset, or Nickel restoring the conf (reported on newer models) | Silence: nothing fails, so nothing is logged | No contact for 7 days while deliveries are pending; a firmware change in the last request headers | A notification and a one-minute USB re-pair |
| F14 | **Hostname assumptions**: Nickel likely has no mDNS resolver | `.local` endpoints fail | — | The endpoint is an IPv4 literal [H17]; the default path never depends on mDNS |
| F15 | **Kobo store unreachable or slow** (Hybrid) | The store part fails | Upstream errors and timeouts | Serve the hub batch; keep the store token; use cached `Resources` |
| F16 | **Clock skew**: the device clock is wrong after the battery ran flat, the laptop clock jumps with NTP, time zones change | Wrong "latest wins" decisions in a naive design | — | All ordering uses hub-issued integers (`change_seq`, batch IDs, `received_seq`), never timestamps. Device timestamps are stored and echoed, never compared across clocks. No URL expires by time. Phase 3 TLS: a wildly wrong device clock fails certificate validation, which is surfaced as such |
| F17 | **A desktop browser hits a sync endpoint** (reported to corrupt sync state in other servers) | Lost changes | Non-Kobo User-Agent | Sync endpoints refuse non-Kobo requests; `/` is a harmless page |
| F18 | **Corrupt or forged sync token** | — | HMAC failure | Full reconcile of the hub part; the store part is dropped, so Kobo performs a full store sync, which is heavier but correct |
| F19 | **Device reset or sign-out** | The device has no hub books | A request without a token while the ledger isn't empty | Clear the ledger; deliver everything again under the cap; from Phase 2, restore positions from the mirror |
| F20 | **Device storage full** | Repeatedly interrupted downloads | 3 or more interruptions | "Your Kobo may be full" hint |
| F21 | **Hub database or blob corruption** | Errors | `PRAGMA integrity_check` at startup; hash checked on serve | Nightly backups, 7 kept; artifacts rebuilt from sources |
| F22 | **Two laptops paired** | The first hub is never contacted again | Pairing rewrites the endpoint, so the old hub sees silence | One hub per Kobo; re-pairing moves it; the UI explains |
| F23 | **Protocol drift**: Kobo changes the client or the servers (for example its reported 2026 overhaul of reading-progress sync) | Sync errors or missing books | Logs of unknown endpoints and fields; an error-rate alarm | Contract tests; "pure proxy" kill switch; a hot-fix channel |

### 6.3 Battery budget

E-ink panels draw almost nothing between refreshes, so the Wi-Fi radio dominates the cost of a sync. Targets, calibrated in Phase 0 against a baseline of stock syncs:

- A Sync that delivers up to 5 books totaling up to 10 MB keeps Wi-Fi on for at most 30 s because of the hub.
- Hub latency for initialization and sync pages: p95 ≤ 300 ms, excluding the Kobo upstream. State PUTs ≤ 50 ms.
- `continue` is never set without work to do or an acknowledgment to collect, so the device can't loop.
- Sync JSON is gzip-compressed, covers are rendered once per requested size, and nothing is converted at download time (some servers convert on request).
- AT-19: 20 sync cycles cost at most 1.25× the battery of 20 stock syncs.

### 6.4 Recovery runbooks

1. **The Kobo reboot-loops after opening a hub book (F7).** On the laptop, withdraw the revision with one click; the next successful sync removes it. If Nickel never stays up long enough to sync, connect USB and let the app delete the downloaded book file (`.kobo/kepub/<book_id>`; the location is confirmed in [H3]) and mark the revision withdrawn. The last resort is Kobo's factory reset, followed by a USB re-pair.
2. **"Sync failed" every time.** The device panel shows the last contact. Run the diagnosis from §2.2 step 6, and check for IP drift (F12) and an endpoint reset (F13, by reading the conf over USB).
3. **Duplicates appeared.** They shouldn't be possible (D6). Collect the hub ledger and a USB database snapshot, remove the duplicate on the device, and file a blocker bug.
4. **Unpair and restore Kobo defaults.** Over USB, the app restores `[OneStoreServices]` from its backup, including the `image_*` keys that initialization wrote back (P10), and the hub stops serving that token.

---

## 7. Security & Privacy

### 7.1 Posture

- **Local-first.** In the MVP there is no ebook_sync account, no cloud service and no telemetry unless the user opts in. Books, metadata and reading states stay on the laptop and the Kobo.
- **Hybrid (store passthrough) is always on in the MVP.** Requests the Kobo would have sent to Kobo still reach Kobo, through the laptop. The hub never stores or logs Kobo credentials and never forwards anything that refers to a hub book.
- **Local-only mode** (Phase 2, gated on [H19]): the hub never contacts Kobo, and auth requests are answered locally, the way calibre-web works without its proxy. The store, Kobo Plus, library loans and Kobo-cloud features then stop working until the endpoint is restored and the user signs in again. The mode is offered only with that explanation.

### 7.2 Trust boundaries and threats

The four boundaries: untrusted ebook files → pipeline; the LAN → the Kobo gateway (a semi-trusted network); the laptop's browser and other apps → the localhost UI API; the hub → Kobo's servers over the internet.

| ID | Threat | Mitigation |
|---|---|---|
| T1 | A malicious ebook: zip bomb, path traversal, XXE or billion laughs, parser bugs (libmobi is C), scripts and tracking beacons, malformed fonts or images aimed at the Kobo's renderer | §7.5: limits applied before decoding, memory-safe parsers, sandboxed libmobi, parse-allowlist-re-serialize, remote references removed, fuzzing in CI |
| T2 | A LAN eavesdropper reads the device token and, in Hybrid mode, the Kobo bearer token (HTTP in the MVP) | The hub listens only on trusted networks; token rotation over USB; Phase 3 HTTPS; the risk is documented and accepted for the MVP |
| T3 | A roaming Kobo on someone else's network sends its requests, tokens included, to whatever host owns the paired IP address there | As T2. With Phase 3 HTTPS on a public name, an impostor can't present a valid certificate. In the MVP the risk is documented, and users who travel with the Kobo are told |
| T4 | A malicious website drives the localhost UI API (CSRF, DNS rebinding) | The UI API listens on 127.0.0.1 only, separately from the LAN listener; a per-launch secret; strict `Host` and `Origin` checks; no CORS |
| T5 | Other LAN devices probe the hub | Only token-scoped Kobo routes and one static page; constant-time token comparison; per-IP rate limits; no admin functions on the LAN listener |
| T6 | Token brute force | 256-bit tokens; failed attempts are rate-limited and logged |
| T7 | A tampered or replayed sync token | Per-device HMAC; a replay only re-derives the same difference |
| T8 | Hub-book data leaking to Kobo | Routing by hub ID, plus filtering of analytics and collections (§5.5). Nickel uploads highlights for hub books to Kobo's reading-services host, as others measured [H12]; the plan treats that as a privacy issue to settle in Phase 2 |
| T9 | A stolen laptop | Tokens and HMAC keys in the OS keychain (Keychain, DPAPI, libsecret); full-disk encryption recommended |
| T10 | Supply chain | Pinned dependencies, an SBOM, reproducible builds, notarized and signed binaries, a signed update feed |

### 7.3 Pairing, tokens and TTLs

- **USB pairing is the authorization**: physical access to an unlocked Kobo. The hub creates a 256-bit random device token (43 base64url characters) and writes it into the endpoint path. The database stores only its SHA-256; the token itself lives in the OS keychain so the app can rewrite the conf when re-pairing.
- **Binding TTL.** The first request carrying the token must arrive within 7 days, and it binds the device's serial number or ID (trust on first use). Later requests that carry the token from a different device are rejected and raise an alert. Tokens never bound expire after 7 days and need a USB re-pair.
- **Rotation.** "Re-pair" issues a new token over USB. "Forget this Kobo" revokes the token immediately.
- **Browser quick-send** (Phase 3, Option A): a 6-character code in Crockford Base32 (30 bits), valid for 10 minutes, usable once, at most 5 attempts per minute per client address, and locked after 10 failures. It is exchanged for a 128-bit session cookie (`HttpOnly`, `SameSite=Strict`) that lasts 30 days and can be revoked.
- **Relay pairing** (Phase 3): the hub registers a random label with the relay using a key pair generated on the laptop. The relay never holds any key that could decrypt traffic.

### 7.4 Transport security

- **MVP: HTTP on trusted networks.** Stock Nickel can't be given a private certificate authority, so HTTPS needs a publicly trusted certificate for a name that resolves to the laptop.
- **Phase 3 "Secure address":** the hub obtains a certificate for `<random-label>.<service-domain>` through ACME DNS-01, using a minimal DNS service we operate. That service stores only the label, the laptop's private IPv4 address and short-lived challenge records; the private key never leaves the laptop. The Kobo endpoint becomes `https://<label>.<domain>:28765/kobo/<token>`. This requires Nickel to trust current Let's Encrypt roots and send SNI [H16], and the router to let a public name resolve to a private address, which DNS-rebinding protection can block [H17]. Where it doesn't work, the app stays on HTTP.
- **Phase 3 "Blind relay"** for isolated networks and for syncing away from home: the relay routes TLS connections by SNI to the hub's outbound tunnel without terminating TLS, so it sees neither books nor tokens, only the label and byte counts. Opt-in; the bandwidth costs fall on the operator.
- **Hub → Kobo store:** HTTPS with the system's root certificates and full validation, without pinning, because Kobo rotates certificates.

### 7.5 Untrusted ebook sanitization

The principle is **parse, allowlist, re-serialize**. Nothing from the input reaches the device byte for byte, except images and fonts that were decoded or validated and text that was re-serialized.

| Layer | Controls |
|---|---|
| ZIP | Central-directory sanity checks; §4.3 limits applied while streaming (abort when exceeded; declared sizes are never trusted); zip-slip paths, symlinks, encrypted entries and duplicate or case-colliding names rejected |
| XML (OPF, NCX, container, SVG) | DTDs refused; no external entities; no entity expansion; depth and size limits |
| XHTML | HTML5 parse; allowlisted elements and attributes. Removed: `script`, `on*` attributes, `javascript:` URLs, `data:` URLs other than images within limits, `iframe`, `object`, `embed`, `form`, `meta refresh`, `base`, and remote `src`/`href` values (privacy beacons, and hangs when offline) |
| CSS | Tokenized and rebuilt. Dropped: `@import`, remote `url()`, `expression()`, `behavior`, `-moz-binding`, `position: fixed`, animations. Absurd sizes clamped; rule count capped |
| SVG | No `script`, `foreignObject`, animation or external references; path data and node count capped |
| Images | Pixel cap from the header before decoding; decoded in Go; re-encoded, which strips metadata and malformed chunks |
| Fonts | Tables parsed; fonts that fail are dropped; size and count caps; obfuscated fonts left untouched (§4.4) |
| MOBI | libmobi in a sandbox (CPU, memory and time limits; no network; private temporary directory; seccomp, sandbox-exec or AppContainer where available). Its output re-enters the EPUB path |
| TXT | Size cap, control-character stripping, long-line splitting |
| Fuzzing | Go's native fuzzing on every parser for each pull request; long nightly runs; a corpus of real-world broken books plus generated bombs |

### 7.6 Privacy

- **Stored locally:** original files, artifacts, metadata, reading states mirrored from the device, the device's serial number, model and firmware, and local logs (kept 30 days). Deleting a book purges its blobs after the restore window.
- **Logs** redact tokens (`/kobo/****/...`), never contain `Authorization` headers, and include titles only at debug level.
- **Telemetry** is opt-in and limited to counts and timings: no titles, file names, paths, IP addresses or serial numbers.
- **What Kobo sees in Hybrid mode:** the same traffic it always got from the Kobo, now arriving from the laptop's connection, minus anything that refers to hub books. One open issue: Nickel may upload highlights for hub books directly to Kobo's reading-services host, which doesn't go through `api_endpoint` [H12]. Phase 2 chooses between overriding `reading_services_host` (which is persisted in the conf, P10, so unpairing must restore it) and documenting the behavior.
- **No third parties** are involved in the MVP.

### 7.7 Legal and licensing

- No DRM circumvention or facilitation (DMCA §1201; EU Copyright Directive articles 6 and 7): detection and rejection only, in neutral wording.
- The product name and UI don't use Kobo trademarks. Descriptions say "works with Kobo e-readers" at most, and imply no affiliation.
- The undocumented-interface risk is accepted (R1). The hub interoperates by forwarding the device's own requests; it never acts as the user toward Kobo beyond that.
- Licenses: kepubify (MIT) is linked; libmobi (LGPL-3.0) ships as a separate executable with its source offer; Go modules are license-audited in CI.

---

## 8. Milestones & Acceptance Tests

### 8.1 Phases

Team: 2 engineers (Go and desktop), 1 designer at 50%, 1 QA engineer with a hardware lab at 50%, and the PM. Durations are in weeks from kickoff.

| Phase | Weeks | Scope | Exit criteria |
|---|---|---|---|
| **0: Hardware spike** | 1–2 | Lab setup; capture of a stock sync; a throwaway hub that serves one book; answers to the priority-0 questions in §9 (H1–H9) | Written answers with captures for H1–H9; go/no-go on Option B; input for the U2 vs U1 decision; capture fixtures saved for contract tests |
| **1: MVP** | 3–12 | **M1** (weeks 3–5): blob store, SQLite, EPUB path, DRM detection, safety gate, metadata, covers, kepubify, a CLI. **M2** (weeks 5–8): Kobo gateway (init and auth proxy, sync merge, batches and acknowledgments, downloads, covers, state mirror, delete) with contract tests built from the Phase 0 captures. **M3** (weeks 7–10): desktop app (onboarding wizard, library, status, impact sheet, deletion, rollback) and the TXT and MOBI paths. **M4** (weeks 10–12): fuzzing, malformed corpus, acceptance suite, private beta with 20–50 users | AT-01 to AT-20 pass on two Libra 2 units; no open blocker or critical bugs; in the beta, ≥ 85% onboarding completion and no reported duplicates |
| **2: Reliable OTA updates** | 13–18 | U1 automatic re-download behind a flag, made default if AT-21 passes; internal-path pinning; sticky pipeline; paragraph-level impact analysis; IP-drift and endpoint-reset handling; stay-awake; position restore after a device reset; Local-only mode if [H19] allows; several Kobos per hub; Trash UI; backup and restore | AT-21 to AT-29 pass; a clean 30-day soak |
| **3: Polish and reach** | 19–26 | Collections from folders; Secure address (HTTPS) and blind relay; headless hub (NAS, Raspberry Pi, Docker); browser quick-send (Option A); Advanced mode (C-1 NickelMenu agent, C-2 KOReader plugin) on allowlisted 4.x firmware; highlight export if [H12] allows; adopting existing sideloaded books; accessibility and localization | AT-30 to AT-34 pass |

### 8.2 Hardware lab and measurement

- **Devices.** **L2-A**: signed in, about 150 store books, firmware pinned to the current 4.38.x build. **L2-B**: freshly reset and signed in, no store books. **L2-C**: sacrificial; takes firmware updates as they ship and runs the malformed corpus.
- **Network.** An OpenWrt access point with packet capture, and switchable client isolation and DNS-rebind protection; a second VLAN; a Windows 11, a macOS 15 and an Ubuntu 24.04 laptop.
- **Device logs.** Kobo developer options: type `devmodeon` in the Kobo's search box, enable sync and packet logging, restart, then stream the log with `nc <kobo-ip> 5001` (the method Komga documents).
- **Database checks** over USB, always on a **read-only copy** of `.kobo/KoboReader.sqlite`. Column names follow the 4.x schema; Phase 0 confirms them.

```sql
-- No duplicate books (must return 0 rows)
SELECT Title, Attribution, COUNT(*) FROM content
 WHERE ContentType = 6 GROUP BY Title, Attribution HAVING COUNT(*) > 1;

-- Identity and position of a hub book
SELECT ContentID, ReadStatus, ___PercentRead, ChapterIDBookmarked, DateLastRead
  FROM content WHERE ContentID = :book_id AND ContentType = 6;

-- Annotations of a hub book (compare before and after an update)
SELECT BookmarkID, ContentID, StartContainerPath, StartOffset, EndContainerPath, EndOffset,
       Type, substr(Text, 1, 60) AS text
  FROM Bookmark WHERE VolumeID = :book_id ORDER BY ContentID, StartContainerPath;
```

- **Timing:** hub logs (request timestamps and bytes) plus screen video for user-visible latencies.
- **Battery:** the Kobo's battery percentage read from its UI at the start and end of runs of at least 20 cycles, starting unplugged at 100%, compared with a control run on the stock endpoint.

### 8.3 Acceptance tests

All tests run on real Libra 2 hardware and have pass/fail criteria.

**Phase 1 (MVP)**

| ID | Test | Pass criteria |
|---|---|---|
| AT-01 | Onboarding, happy path (L2-A) | "Paired ✓" within 10 min of first launch, with exactly one USB session. The conf has exactly one `api_endpoint`, equal to the hub URL. Backups exist on the device and the laptop. After the first Sync, the number of store entitlements equals the pre-pairing baseline, and 3 random store books open |
| AT-02 | Endpoint persistence | After 3 reboots, 5 sleep/wake cycles and Wi-Fi off/on, the endpoint is unchanged (read back over USB) and every manual Sync reaches the hub |
| AT-03 | First EPUB | A 5 MB reflowable EPUB is Ready within 20 s, listed within 30 s of Sync and openable within 60 s. It opens in the kepub renderer: a highlight across a page break works and the chapter time-left statistic is shown. Title, author, series and cover match the laptop |
| AT-04 | TXT in Windows-1252 | CRLF line endings, hard-wrapped at 72 columns, 30 "CHAPTER I"–"CHAPTER XXX" headings, curly quotes (0x93/0x94) and em dashes (0x97). The table of contents has 30 entries with exact titles; 5 sampled pages show no U+FFFD or mojibake; no line breaks mid-sentence |
| AT-05 | TXT in GB18030 (Chinese) | Decoded correctly; at least 95% of 第X章 chapters detected; no mojibake |
| AT-06 | MOBI | A KF8/hybrid file and a MOBI 6 file with images and a filepos table of contents both open; 10 random table-of-contents entries land on the right chapter; images show; EXTH metadata is correct |
| AT-07 | DRM | An Adobe ADEPT EPUB, an LCP EPUB, a DRM-protected MOBI and a Kobo-store kepub copied off a device are all rejected at intake with the DRM message, and nothing reaches the device. A DRM-free EPUB with obfuscated fonts is accepted |
| AT-08 | Batch of 25 | All 25 reach the Kobo; the duplicate query returns 0 rows; with hold-back, no per-book taps are needed; Sync taps are recorded and number at most ceil(25 / cap) + 1 |
| AT-09 | Update of an unopened book (U2) | With a sentinel sentence changed in chapter 1, Sync plus one tap shows the sentinel; ContentID unchanged; the duplicate query returns 0 rows; the laptop shows "Updated on Kobo (rev 2)" |
| AT-10 | Update mid-read, current chapter unchanged | Read to chapter 7 (about 43%); make 3 highlights (chapters 2, 7 and 9), 1 note (chapter 2) and 1 bookmark; publish a revision that changes only chapter 10. Afterwards the book opens within ±1 page of the previous position; all 5 annotations are present and anchored to the same text (`Bookmark.Text` and a visual check); `___PercentRead` is within ±0.5 |
| AT-11 | Update mid-read, current chapter changed | The hub holds the update (`hold_reading`); 3 Syncs leave the device copy untouched; after "Update now" it is delivered and the book opens in chapter 7 (exact position recorded); no crash, no duplicate |
| AT-12 | Interrupted download | An 80 MB illustrated book, with Wi-Fi turned off (or the device put to sleep) at about 50%. No damaged book can be opened; the book shows as not downloaded; after Wi-Fi returns and the book is tapped, the download completes; the SHA-256 of the device file (read over USB) equals the artifact hash |
| AT-13 | Lost responses | A fault-injecting proxy drops sync responses 3 times, both before and after the body is sent. Every book is present exactly once, and the ledger matches the device |
| AT-14 | Delete from the laptop | After Sync, the book is gone from My Books and from the device's storage (checked over USB); restoring within 30 days brings it back |
| AT-15 | Remove on the Kobo | The hub records REMOVED_ON_KOBO; 3 further Syncs don't resend the book; "Send again" works |
| AT-16 | Hub offline | With the laptop asleep, a Kobo Sync shows an error, the device stays stable and store books stay readable. After the laptop wakes, the next Sync delivers pending items exactly once |
| AT-17 | Firewall | With the Windows network set to Public, onboarding flags the missing contact within 3 min of Sync and shows the fix; after the fix, pairing succeeds. Same with the macOS firewall prompt denied |
| AT-18 | Malformed corpus | 200 files: zip bombs, XXE, billion laughs, path traversal, 50,000-node pages, 100 MP images, broken fonts, scripts and beacons, fuzzed ZIPs. The pipeline never crashes and never exceeds 120 s per file or 1.5 GB resident memory. Every accepted output opens on L2-C to its first page within 5 s and turns 20 pages at ≤ 1.5 s per turn. No Nickel crashes or reboots |
| AT-19 | Battery | 20 cycles that each deliver one 2 MB book cost at most 1.25× the battery of 20 stock syncs (the absolute target is calibrated in Phase 0) |
| AT-20 | Hub crash safety | `kill -9` during conversion, publish and download: no partially published revision; downloads restart cleanly; `integrity_check` returns ok |

**Phase 2**

| ID | Test | Pass criteria |
|---|---|---|
| AT-21 | Automatic re-download (U1) | In 10 of 10 trials, the update arrives with only a Sync tap; no duplicates; position within ±1 page; annotations as in AT-10 |
| AT-22 | Anchor boundary | A revision changes paragraph 40 of chapter 7, with highlights at paragraphs 10 and 60. The impact sheet marks only the region after paragraph 40 as at risk; the paragraph-10 highlight is intact after the update; the outcome for the paragraph-60 highlight is recorded; no crash |
| AT-23 | Path pinning | A new edition renames every XHTML file. After the update, the chapter part of `ChapterIDBookmarked` is unchanged and the position is kept |
| AT-24 | Rollback | Restoring rev 2 from rev 3 shows the rev-2 sentinel on the device and keeps the position; the history shows rev 4 with rev 2's content |
| AT-25 | Recovery after a device reset | After sign-out and sign-in, every hub book is delivered again exactly once, and positions are restored for at least 95% of books (if [H9] allows) |
| AT-26 | IP drift | After the laptop's address changes, an alert appears within 5 min and the guided fix restores sync |
| AT-27 | Endpoint-reset detection | Restoring the stock conf over USB (as a simulation) triggers the notification within the configured window, tested with 1 hour |
| AT-28 | Clock skew | With the laptop clock moved −2 hours and then +3 days across 10 change cycles, deliveries and ordering stay correct and reading state never regresses |
| AT-29 | 30-day soak | 500 books, daily Syncs, 20 updates, 10 deletions: no duplicates, no orphaned entitlements, and hub and device counts match |

**Phase 3**

| ID | Test | Pass criteria |
|---|---|---|
| AT-30 | Secure address | With an HTTPS endpoint, pairing and sync pass, and a packet capture at the access point contains no tokens or titles in clear text |
| AT-31 | Blind relay | With client isolation on, sync succeeds through the relay, and the relay's logs contain only the label and byte counts |
| AT-32 | Browser quick-send | The code expires at 10 min; a 6th wrong attempt within a minute is rate-limited; the downloaded book opens |
| AT-33 | Advanced mode (C-1) on allowlisted 4.x firmware | An in-place update keeps ContentID and position. After a firmware update, NickelMenu is still present, or the app detects that it's gone |
| AT-34 | Highlight export (if [H12] allows) | Exported highlights match the `Bookmark` rows for 3 books |

### 8.4 Release gates

- **Beta → general availability:** AT-01 to AT-20 pass on the current Libra 2 firmware; contract tests pass against the latest captures; no known path creates duplicates; at least 99.5% crash-free sessions in the laptop app; support articles exist for F9–F13.
- **Every Kobo firmware release for the Libra 2:** AT-01, -02, -03, -09, -10, -12 and -16 are re-run on L2-C within 5 business days. Until then the app labels that firmware "untested", and the kill switch is ready.

---

## 9. Open Technical Questions (verify on a Libra 2 before coding)

Each question needs a recorded answer (packet capture, USB database diff and firmware build) in Phase 0, or before the phase that depends on it.

**Priority 0: blocks the MVP architecture (answer in Phase 0)**

| ID | Question | How to verify | Unblocks |
|---|---|---|---|
| H1 | On 4.38.x, with the device signed in, does `api_endpoint=http://<IPv4>:28765/kobo/<token>` (plain HTTP on a non-standard port) take effect and persist across eject, reboot, sleep and Wi-Fi changes? Does Nickel revert it when it's edited after sign-in, as reported on newer devices? | Edit on L2-A and L2-B, reboot, capture traffic, read the conf back | Option B go/no-go (pivot rule, §3.7) |
| H2 | Does a firmware update, a factory reset, or signing out and back in reset `api_endpoint` or the `image_*` keys? | L2-C through the next Libra 2 update; reset tests | F13 detection; re-pair UX |
| H3 | After a `ChangedEntitlement` with unchanged IDs and a new `Url` and `Size`: is the copy cleared, is it downloaded again automatically, is the ContentID kept, do the `content` progress fields and `Bookmark` rows survive, where does the file live (`.kobo/kepub/<id>`?), and is the old file left behind? | Database diff before and after, plus a filesystem listing | U2 behavior and UX copy; F3, F4 |
| H4 | For the two-phase `Preview` → `Full` `NewEntitlement` flip: does it download automatically? Does it create duplicates? Are progress and annotations kept? What does the book look like between the phases? | 10 trials on L2-B | U1 in Phase 2 |
| H5 | Does a metadata-only `ChangedEntitlement` (identical `DownloadUrls`) clear the downloaded copy? Do title, author, series and cover update? | Database diff | Metadata push policy |
| H6 | Does the new-book auto-download cap apply per response page, per sync session or per day? Does the pattern of a non-empty page with `continue` followed by an empty page behave, with no loops or errors? | Deliver 12 books with page sizes of 5 and 12 | Batch size, hold-back, acknowledgment pattern |
| H7 | Downloads: does Nickel resume with `Range` or `If-Range`? What happens on Wi-Fi loss or sleep? What are the timeouts and size limits? Does it follow redirects (needed for store covers)? Which `Content-Type` values does it accept? | Fault injection at the access point | §5.8, F8, cover redirects |
| H8 | Which entitlement and metadata fields are the minimum Nickel accepts on 4.38.x? How do `Series`, `Description` HTML, `Language` and contributors render? What does `IsSocialEnabled` change? Which request headers carry the device ID and firmware version? | Field-elimination experiments | Entitlement builder; device panel |
| H9 | Reading state: are `PUT /v1/library/{id}/state` calls for hub books sent to the hub, and when? What is the exact `Location` format for KEPUB (source path plus kobo span) and for EPUB? Does Nickel apply a server `ReadingState` sent with an entitlement or as `ChangedReadingState`, and how does it resolve conflicts? | Captures while reading; injected states | Impact analysis, CR8, AT-25 |

**Priority 1: answer before Phase 2**

| ID | Question | How to verify | Unblocks |
|---|---|---|---|
| H10 | After a re-download, do highlights whose kobo spans still exist stay anchored? What happens to highlights whose spans moved or disappeared: hidden, misplaced, or a crash? | Experiments in the style of AT-10 and AT-22 | Claims about anchor risk |
| H11 | Does pinning internal file paths keep chapter `ContentID`s and `ChapterIDBookmarked` valid across revisions? | Rename-everything experiment | Path pinning |
| H12 | Does Nickel upload highlights for hub books to `readingservices.kobo.com` (a privacy issue)? What does Kobo return for unknown IDs, and does Nickel retry forever (a battery issue)? Is overriding `reading_services_host`, which is host-only and persisted in the conf, safe to set and to revert? **Partly answered** by people with other servers ([sources](SAFETY.md#sources)), on other models and firmware: a signed-in Kobo uploads them for every book, Kobo keeps them, and the Kobo then takes over what Kobo's server answers. With that host set to their own server, people lost highlights | Capture at the access point, since this traffic bypasses the hub | T8; highlight export |
| H13 | Does `IsRemoved: true` delete the file and purge the `Bookmark` rows? Does re-adding the same `Id` bring annotations back? | Database diff | Delete and restore UX copy |
| H14 | On 4.38.x, which `Resources` keys are written back to the conf, does leaving one out wipe it, and how often is `/v1/initialization` called? | Conf diff after initialization variants | Override list; restoring defaults when unpairing |
| H15 | When does Nickel sync without user action (on Wi-Fi connect, on wake, on an interval), and how often does it PUT state while reading? What does a sync cost in battery compared with stock? | Overnight capture plus battery runs | Battery budget; wording about automatic sync |

**Priority 2: answer before Phase 3**

| ID | Question | How to verify | Unblocks |
|---|---|---|---|
| H16 | Does Nickel trust Let's Encrypt certificate chains (ISRG Root X1 and X2) and send SNI? What happens when the device clock is wrong? | A test endpoint with a Let's Encrypt certificate | Secure address, relay |
| H17 | Does Nickel resolve router-DNS hostnames, `.local` (mDNS) names, and public names that resolve to private addresses? Does it use IPv6? | DNS experiments with rebind protection on and off | Stable-name design |
| H18 | Kepub renderer: obfuscated fonts (IDPF and Adobe), fixed-layout KEPUB, SVG covers, MathML. How does the Adobe renderer handle the same files? | A rendering test set | The §4.5 decision table |
| H19 | With the hub unreachable, what errors does Nickel show, does it back off, does the store UI degrade, and could it ever revert the endpoint? With auth answered locally (Local-only), what breaks, and how does the user recover? | Take the hub offline; a local-auth experiment on L2-B | F9 messaging; Local-only mode |
| H20 | The Kobo browser: where do downloads go and how are they named? Does a re-download overwrite or duplicate? Which file types are accepted? Do cookies persist? | Browser tests | Option A quick-send |
| H21 | If the Libra 2 receives 5.x or 6.x firmware, which answers to H1–H15 change? NickelMenu is documented as incompatible with 5.x | On release, on L2-C | Firmware allowlist; response to R1 |
| H22 | Which device requests refer to hub IDs (analytics events, collections, product lookups, recommendations), and what must be filtered? | Capture during a week of normal use | §5.5 filters |
| H23 | Sideload paths: after an in-place replacement and `rescan_books`, does Nickel refresh title, author and cover for the existing path while keeping progress and annotations? Does NickelMenu survive a 4.38.x firmware update? | L2-C with NickelMenu installed | Option C design; Advanced mode |
