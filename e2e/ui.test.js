"use strict";
// End-to-end tests of the app. They build the real ebsync binary, start it
// the way double-clicking it does, and drive the app in Chromium. A fake Kobo
// USB volume is paired through the app, and kobosim plays the Kobo: it syncs,
// downloads, reads and deletes books with the requests a Kobo makes.
//
// Run from the repository root (needs Go and Playwright):
//   node --test e2e/ui.test.js
// Screenshots go to $E2E_SCREENSHOTS (default: a temporary folder).

const { describe, it, before, after } = require("node:test");
const assert = require("node:assert/strict");
const { execFile, execFileSync, spawn } = require("node:child_process");
const { promisify } = require("node:util");
const execFileP = promisify(execFile);
const fs = require("node:fs");
const http = require("node:http");
const os = require("node:os");
const path = require("node:path");
const net = require("node:net");
const { chromium } = require("playwright");

const ROOT = path.resolve(__dirname, "..");
const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "ebsync-e2e-"));
const OUT = process.env.E2E_SCREENSHOTS || path.join(tmp, "screenshots");
const exe = (n) => path.join(tmp, process.platform === "win32" ? `${n}.exe` : n);
const dirs = {
  data: path.join(tmp, "data"),
  kobo: path.join(tmp, "Kobo folder"),
  kobo2: path.join(tmp, "Kobo folder 2"),
  books: path.join(tmp, "books"),
  vol: path.join(tmp, "KOBOeReader"),
};
const LAN = "192.168.1.20"; // what the hub offers the Kobo (EBSYNC_ADDRESS)
// The app writes paths on the Kobo as this computer writes them (\ on Windows).
const confShown = path.join(".kobo", "Kobo", "Kobo eReader.conf");
const escapeRe = (s) => s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
const ports = {};
let hub = null;
let hubOut = "";
let link = "";
let browser = null;
let page = null;
const problems = [];
let expectNetErrors = false;
let stockConf = ""; // the Kobo's settings file before pairing
let store = null;
let storeDown = false;

// startStore runs a stand-in for the Kobo store with no store books. While
// storeDown is set it drops every connection, like an unreachable store.
function startStore() {
  store = http.createServer((req, res) => {
    if (storeDown) {
      req.socket.destroy();
      return;
    }
    let reply = {};
    if (req.url.startsWith("/v1/initialization")) {
      reply = { Resources: {
        image_host: "//cdn.kobo.com/book-images/",
        image_url_template: "https://cdn.kobo.com/book-images/{ImageId}/{Width}/{Height}/false/image.jpg",
        library_sync: "https://storeapi.kobo.com/v1/library/sync",
      } };
    } else if (req.url.startsWith("/v1/library/sync")) {
      reply = [];
    }
    const body = Buffer.from(JSON.stringify(reply));
    res.writeHead(200, { "Content-Type": "application/json", "Content-Length": body.length });
    res.end(body);
  });
  return new Promise((resolve) => store.listen(0, "127.0.0.1", () => resolve(store.address().port)));
}
// Requests that are meant to fail, each once (the settings test types a
// folder that is not a full path).
const allowedFailures = new Set(["400 POST /api/settings"]);

function freePort() {
  return new Promise((resolve, reject) => {
    const s = net.createServer();
    s.on("error", reject);
    s.listen(0, "127.0.0.1", () => {
      const p = s.address().port;
      s.close(() => resolve(p));
    });
  });
}

async function until(fn, ms, what) {
  const end = Date.now() + ms;
  for (;;) {
    const v = await fn();
    if (v) return v;
    if (Date.now() > end) throw new Error(`timed out waiting for ${what}`);
    await new Promise((r) => setTimeout(r, 100));
  }
}

const env = { ...process.env, EBSYNC_ADDRESS: LAN, EBSYNC_NO_BROWSER: "1" };

// startHub runs "ebsync --data DIR" with no command, as a double-click does.
async function startHub() {
  hubOut = "";
  hub = spawn(exe("ebsync"), ["--data", dirs.data], { env });
  hub.stdout.on("data", (b) => { hubOut += b; });
  hub.stderr.on("data", (b) => { hubOut += b; });
  const m = await until(() => /App:\s+(http\S+)/.exec(hubOut), 15000, "the hub to start");
  link = m[1];
}

async function stopHub() {
  if (!hub || hub.exitCode !== null) return;
  const exited = new Promise((r) => hub.once("exit", r));
  hub.kill("SIGINT");
  await exited;
}

// kobo runs kobosim and resolves to what it printed; a failure rejects, with
// kobosim's error in the message. It must not block: this process serves the
// stand-in store that the hub asks while kobosim syncs.
async function kobo(...args) {
  const { stdout } = await execFileP(exe("kobosim"), ["-volume", dirs.vol, "-host", `127.0.0.1:${ports.kobo}`, ...args], { encoding: "utf8" });
  return stdout;
}

function conf() {
  return fs.readFileSync(path.join(dirs.vol, ".kobo", "Kobo", "Kobo eReader.conf"), "utf8");
}

const card = (title) => page.locator("#books .card", { hasText: title });

async function shot(name, opts) {
  fs.mkdirSync(OUT, { recursive: true });
  await page.waitForTimeout(250);
  await page.screenshot({ path: path.join(OUT, `${name}.png`), ...(opts || {}) });
}

async function waitText(sel, text, ms) {
  await page.locator(sel, { hasText: text }).first().waitFor({ state: "visible", timeout: ms || 8000 });
}

async function openBook(title) {
  await card(title).first().click();
  await page.locator("#detail[open] #detail-title", { hasText: title }).waitFor({ timeout: 5000 });
}

async function closeBook() {
  await page.click("#detail-close");
  await page.locator("#detail").waitFor({ state: "hidden" });
}

async function confirm(okText) {
  const d = page.locator("#confirm[open]");
  await d.waitFor();
  await d.locator("#confirm-ok", { hasText: okText }).click();
  await page.locator("#confirm").waitFor({ state: "hidden" });
}

async function settings(fields) {
  await page.click("#open-settings");
  await page.locator("#settings[open]").waitFor();
  if (fields.folder !== undefined) await page.fill("#set-folder", fields.folder);
  if (fields.cap !== undefined) await page.fill("#set-cap", String(fields.cap));
  await page.click("#settings button[type=submit]");
}

before(async () => {
  ports.kobo = await freePort();
  ports.app = await freePort();
  ports.store = await startStore();
  for (const [name, pkg] of [["ebsync", "./cmd/ebsync"], ["kobosim", "./internal/kobosim/cmd/kobosim"], ["mkfixtures", "./internal/testbooks/cmd/mkfixtures"]]) {
    execFileSync("go", ["build", "-ldflags", "-X main.version=e2e", "-o", exe(name), pkg], { cwd: ROOT, stdio: "inherit" });
  }
  execFileSync(exe("mkfixtures"), ["-books", dirs.books, "-volume", dirs.vol]);
  fs.mkdirSync(dirs.data, { recursive: true });
  fs.writeFileSync(path.join(dirs.data, "config.json"), JSON.stringify({
    kobo_folder: dirs.kobo, gateway_port: ports.kobo, ui_port: ports.app,
    upstream: `http://127.0.0.1:${ports.store}`,
    new_book_cap: 5, watch_folder: true, welcome_book: true, social_enabled: true,
  }));
  await startHub();
  browser = await chromium.launch();
  page = await browser.newPage({ viewport: { width: 1200, height: 860 }, deviceScaleFactor: 2 });
  page.on("console", (m) => {
    if (m.type() !== "error" && m.type() !== "warning") return;
    // Failed requests are checked below, with their URLs.
    if (/Failed to load resource/.test(m.text())) return;
    if (expectNetErrors && /ERR_CONNECTION_REFUSED|net::/.test(m.text())) return;
    problems.push(`${m.type()}: ${m.text()}`);
  });
  page.on("pageerror", (e) => problems.push(`pageerror: ${e.message}`));
  page.on("response", (r) => {
    if (r.status() < 400) return;
    const u = new URL(r.url());
    const key = `${r.status()} ${r.request().method()} ${u.pathname}`;
    if (allowedFailures.has(key)) allowedFailures.delete(key); // each one expected once
    else problems.push(`HTTP ${key}`);
  });
});

after(async () => {
  if (browser) await browser.close();
  await stopHub();
  if (store) store.close();
  if (process.env.E2E_KEEP) console.log("kept", tmp);
  else fs.rmSync(tmp, { recursive: true, force: true, maxRetries: 3 });
});

describe("ebook_sync app", () => {
  it("asks to sign in without the link", async () => {
    const ctx = await browser.newContext();
    const p = await ctx.newPage();
    const r = await p.goto(`http://127.0.0.1:${ports.app}/`);
    assert.equal(r.status(), 401);
    assert.match(await p.textContent("body"), /double-click/);
    const api = await p.request.get(`http://127.0.0.1:${ports.app}/api/state`);
    assert.equal(api.status(), 401);
    await ctx.close();
  });

  it("starts with the setup steps and an empty library", async () => {
    await page.goto(link);
    await page.locator("#setup").waitFor();
    assert.equal(await page.getAttribute("#step-connect", "class"), "step current");
    await page.locator("#empty").waitFor();
    assert.match(await page.textContent("#device-chip"), /No Kobo paired yet/);
    assert.match(await page.textContent("#empty-folder"), /Kobo folder/);
    assert.match(await page.textContent("#version"), /e2e/);
    await shot("01-first-run", { fullPage: true });
  });

  it("pairs a Kobo found by typing its location", async () => {
    await page.click("text=Find my Kobo");
    await page.locator(".pair-results .note, .pair-results .vol").first().waitFor();
    if (!(await page.$(".manual[open]"))) await page.click(".manual summary");
    await page.fill(".manual input", `"${dirs.vol}"`); // quotes, as "Copy as path" adds them
    await page.click("text=Check this location");
    const vol = page.locator(".vol");
    await vol.waitFor();
    assert.match(await vol.textContent(), /Kobo Libra 2/);
    assert.match(await vol.textContent(), /Syncs with the Kobo store/);
    assert.match(await vol.textContent(), new RegExp(`reach this computer at ${LAN.replaceAll(".", "\\.")}`));
    await page.click(".pair > .explain summary");
    assert.match(await page.textContent(".pair > .explain"), new RegExp(`One line in one file: api_endpoint in ${escapeRe(confShown)},`));
    stockConf = conf();
    await vol.locator("text=Pair this Kobo").click();
    await page.locator(".success", { hasText: "Paired" }).waitFor();
    assert.match(conf(), new RegExp(`api_endpoint=http://${LAN.replaceAll(".", "\\.")}:${ports.kobo}/kobo/[A-Za-z0-9_-]{43}\\n`));
    const endpointLine = /^api_endpoint=.*$/m;
    assert.equal(conf().replace(endpointLine, ""), stockConf.replace(endpointLine, ""), "pairing changed only the api_endpoint line");
    // The card says which line changed, where the backups are and how to undo it.
    await page.click(".success .explain summary");
    assert.equal(await page.textContent(".success .diff .del"), "Before: api_endpoint=https://storeapi.kobo.com");
    assert.equal(await page.textContent(".success .diff .ins"), `Now: api_endpoint=http://${LAN}:${ports.kobo}/kobo/…`);
    const changed = await page.textContent(".success .explain");
    assert.match(changed, new RegExp(`One line in ${escapeRe(confShown)}, the Kobo's settings file`));
    assert.match(changed, new RegExp(`on the Kobo: ${escapeRe(confShown)}\\.ebsync-\\d{8}T\\d{6}Z`));
    assert.match(changed, /on this computer: .*backups.*Kobo eReader\.conf\.ebsync-/);
    assert.equal(await page.isVisible(".pair > .explain"), false, "the general explanation gives way to the card");
    await page.locator("#step-connect.done").waitFor();
    await waitText("#sync-wait", "Waiting for your Kobo");
    await waitText("#device-chip", "Waiting for its first Sync");
    await shot("02-paired", { fullPage: true });
  });

  it("explains a first Sync while the Kobo store is unreachable", async () => {
    storeDown = true;
    try {
      await assert.rejects(kobo("sync"), /initialization: 503/);
    } finally {
      storeDown = false;
    }
    await waitText("#sync-wait.note.warn", "this computer could not reach the Kobo store");
    await waitText("#device-chip", "Waiting for the Kobo store");
    await waitText("#events li", "The Kobo store could not be reached from this computer");
    assert.equal(await page.isVisible("#setup"), true, "setup stays open until a Sync gets through");
    await shot("02b-store-unreachable", { fullPage: true });
  });

  it("finishes setup at the Kobo's first Sync", async () => {
    assert.match(await kobo("sync"), /downloaded 1/);
    await page.locator("#setup").waitFor({ state: "hidden" });
    await waitText("#device-chip", "Last Sync");
    await card("Welcome to ebook_sync").locator(".pill", { hasText: "On Kobo" }).waitFor();
    await waitText("#events li", "Kobo connected for the first time");
  });

  it("adds books with the file chooser and by drag and drop", async () => {
    const pick = ["The Lighthouse Keeper.epub", "Salt and Iron.epub", "Winter Orchard.epub"].map((f) => path.join(dirs.books, f));
    await page.setInputFiles("#file-input", pick);
    await until(async () => (await page.locator("#upload-list .up.ok").count()) === 3, 15000, "three uploads");
    const name = "A Field Guide to Small Rivers.epub";
    const b64 = fs.readFileSync(path.join(dirs.books, name)).toString("base64");
    const dt = await page.evaluateHandle(({ name, b64 }) => {
      const t = new DataTransfer();
      t.items.add(new File([Uint8Array.from(atob(b64), (c) => c.charCodeAt(0))], name, { type: "application/epub+zip" }));
      return t;
    }, { name, b64 });
    await page.dispatchEvent("body", "dragenter", { dataTransfer: dt });
    await page.locator("#drag-overlay").waitFor();
    await page.dispatchEvent("body", "drop", { dataTransfer: dt });
    await page.locator("#drag-overlay").waitFor({ state: "hidden" });
    await card("A Field Guide to Small Rivers").waitFor();
    await until(async () => (await page.locator("#books .card").count()) === 5, 8000, "five books");
    assert.match(await card("Salt and Iron").textContent(), /The Harbour Cycle #1/);
  });

  it("imports books put in the Kobo folder", async () => {
    const name = "Notes from the Harbour - Ines Calder.txt";
    fs.copyFileSync(path.join(dirs.books, name), path.join(dirs.kobo, name));
    await card("Notes from the Harbour").waitFor({ timeout: 15000 });
    assert.match(await card("Notes from the Harbour").textContent(), /Ines Calder/);
  });

  it("sends new books in batches of the new-books-per-Sync setting", async () => {
    await settings({ cap: 2 });
    await page.locator("#settings").waitFor({ state: "hidden" });
    await waitText(".toast", "Settings saved");
    assert.match(await kobo("sync"), /downloaded 2/);
    await waitText("#books .pill", "Arrives at a later Sync (2 new books per Sync)");
    await settings({ cap: 5 });
    await page.locator("#settings").waitFor({ state: "hidden" });
    assert.match(await kobo("sync"), /downloaded 3/);
    await until(async () => (await page.locator("#books .pill.ok").count()) === 6, 8000, "all six books on the Kobo");
    await waitText("#events li", "changes sent to the Kobo");
  });

  it("refuses a settings value it cannot use", async () => {
    await settings({ folder: "Books/Kobo" });
    await waitText("#set-error", "not a full path");
    await page.click("#settings-cancel");
    await page.locator("#settings").waitFor({ state: "hidden" });
  });

  it("searches and sorts the library", async () => {
    await page.fill("#filter", "lighthouse");
    await until(async () => (await page.locator("#books .card").count()) === 1, 3000, "one search hit");
    await page.fill("#filter", "zzz");
    await page.locator("#no-match").waitFor();
    await page.fill("#filter", "");
    await page.selectOption("#sort", "title");
    assert.match(await page.locator("#books .card .title").first().textContent(), /A Field Guide/);
    await page.selectOption("#sort", "author");
    assert.match(await page.locator("#books .card .title").first().textContent(), /Winter Orchard/);
    await page.selectOption("#sort", "updated");
  });

  it("edits a book's details and sends them to the Kobo", async () => {
    await openBook("Winter Orchard");
    await page.fill("#f-title", "Winter Orchard: A Novel");
    await page.fill("#f-series", "Seasons");
    await page.fill("#f-index", "2");
    await page.click("text=Save details");
    await waitText(".toast", "Saved as version 2");
    await page.locator("#detail-title", { hasText: "Winter Orchard: A Novel" }).waitFor();
    // A book already on the Kobo gets new details with its next text
    // update, unless they are sent now (plan section 2.4, [H5]).
    await waitText("#detail-kobo", "wait for the book's next text update");
    await kobo("sync");
    assert.doesNotMatch(await kobo("list"), /Winter Orchard: A Novel/);
    await page.click("text=Send new details now");
    await confirm("Send");
    await page.locator("#detail-kobo", { hasText: "wait for the book's next text update" }).waitFor({ state: "detached" }).catch(() => {});
    await closeBook();
    assert.match(await card("Winter Orchard: A Novel").textContent(), /Seasons #2/);
    await kobo("sync");
    assert.match(await kobo("list"), /Winter Orchard: A Novel/);
  });

  it("holds an update to a book being read until asked", async () => {
    await kobo("read", "Lighthouse", "40");
    await page.setInputFiles("#file-input", path.join(dirs.books, "updates", "The Lighthouse Keeper.epub"));
    await card("The Lighthouse Keeper").locator(".pill", { hasText: "Version 2 held back" }).waitFor({ timeout: 10000 });
    await openBook("The Lighthouse Keeper");
    await waitText("#detail-kobo", "can't tell which chapter you're on");
    await shot("05-update-held");
    await page.click("text=Send the update now");
    await waitText("#detail-kobo", "Version 2 arrives at the next Sync");
    await closeBook();
    await kobo("sync");
    await card("The Lighthouse Keeper").locator(".pill", { hasText: "On Kobo (version 2)" }).waitFor();
  });

  it("asks what to do with a book it cannot place", async () => {
    await page.setInputFiles("#file-input", path.join(dirs.books, "decide", "Salt and Iron (another edition).epub"));
    await page.locator("#attention").waitFor();
    await waitText("#intake .notice", "Is this an update of");
    await shot("06-decision");
    await page.click("text=Add as a separate book");
    await page.locator("#attention").waitFor({ state: "hidden" });
    await until(async () => (await card("Salt and Iron").count()) === 2, 5000, "two Salt and Iron books");
    // The upload tray stops pointing at a decision that was made.
    await page.locator("#upload-list li.ok", { hasText: "another edition" }).locator(".up-msg", { hasText: "Added to your library." }).waitFor();
  });

  it("deletes a book, undoes it, and restores it from the Trash", async () => {
    // The separate edition is the Salt and Iron that is not in a series.
    const id = await page.evaluate(async () => {
      const s = await (await fetch("/api/state")).json();
      return s.books.find((b) => b.title === "Salt and Iron" && !b.series).id;
    });
    const second = page.locator(`#books .card[data-id="${id}"]`);
    await second.click();
    await page.locator("#detail[open]").waitFor();
    await page.click("#detail-actions >> text=Delete");
    await confirm("Delete");
    await waitText(".toast", "Moved");
    await page.locator(".toast >> text=Undo").click();
    await until(async () => (await card("Salt and Iron").count()) === 2, 5000, "the undone delete");
    await second.click();
    await page.locator("#detail[open]").waitFor();
    await page.click("#detail-actions >> text=Delete");
    await confirm("Delete");
    await page.locator("#trash-section").waitFor();
    assert.equal(await page.textContent("#trash-count"), "1");
    await page.click("#trash-section summary");
    await page.locator("#trash button", { hasText: "Restore" }).click();
    await page.locator("#trash-section").waitFor({ state: "hidden" });
    await until(async () => (await card("Salt and Iron").count()) === 2, 5000, "the restored book");
  });

  it("shows a book removed on the Kobo and sends it again", async () => {
    await kobo("delete", "Field Guide");
    await card("A Field Guide to Small Rivers").locator(".pill", { hasText: "Removed on the Kobo" }).waitFor();
    await openBook("A Field Guide to Small Rivers");
    await page.click("text=Send to this Kobo again");
    await closeBook();
    await kobo("sync");
    assert.match(await kobo("list"), /A Field Guide to Small Rivers/);
  });

  it("asks before deleting a book whose file left the Kobo folder", async () => {
    fs.rmSync(path.join(dirs.kobo, "Notes from the Harbour - Ines Calder.txt"));
    await waitText("#missing .notice", "Its file was removed", 15000);
    await page.click("#missing >> text=Keep it");
    await page.locator("#attention").waitFor({ state: "hidden" });
    await card("Notes from the Harbour").waitFor();
  });

  it("tells about files in the Kobo folder that it cannot add", async () => {
    const inFolder = (name) => path.join(dirs.kobo, name);
    fs.writeFileSync(inFolder("Broken Lantern.epub"), "PK\x03\x04 and nothing else");
    fs.writeFileSync(inFolder("Tax form.pdf"), "%PDF-1.7");
    const notice = page.locator("#refused .notice");
    await waitText("#refused .notice", "2 files in your Kobo folder", 15000);
    const text = await notice.textContent();
    assert.match(text, /Broken Lantern\.epub/);
    assert.match(text, /Tax form\.pdf: PDF files are not supported/);
    await shot("refused");
    await notice.locator("text=OK, hide this").click();
    await page.locator("#attention").waitFor({ state: "hidden" });
    fs.rmSync(inFolder("Broken Lantern.epub"));
    fs.rmSync(inFolder("Tax form.pdf"));
  });

  it("asks once about many files that left the Kobo folder", async () => {
    const notes = ["Fog All Night", "Two Boats", "A New Lamp", "Rain on the Glass"];
    const file = (title) => path.join(dirs.kobo, `${title} - Lena Park.txt`);
    for (const title of notes) fs.writeFileSync(file(title), `${title}\n\nby Lena Park\n\nThis is all there is to say about ${title.toLowerCase()}.\n`);
    for (const title of notes) await card(title).waitFor({ timeout: 15000 });
    for (const title of notes) fs.rmSync(file(title));
    await waitText("#missing > .notice > strong", "The files of 4 books were removed", 15000);
    assert.equal(await page.locator("#missing > .notice").count(), 1);
    await page.click("#missing >> text=Decide for each book");
    await shot("missing");
    await page.click("#missing >> text=Keep them all");
    await page.locator("#attention").waitFor({ state: "hidden" });
    for (const title of notes) await card(title).waitFor();
  });

  it("watches a new Kobo folder after a settings change", async () => {
    await settings({ folder: dirs.kobo2 });
    await page.locator("#settings").waitFor({ state: "hidden" });
    assert.ok(fs.statSync(dirs.kobo2).isDirectory());
    fs.writeFileSync(path.join(dirs.kobo2, "A Short Note - Lena Park.txt"), "A Short Note\n\nby Lena Park\n\nThe kettle was still warm when she left.\n");
    await card("A Short Note").waitFor({ timeout: 15000 });
    await waitText("#events li", "Kobo folder set to");
  });

  it("looks right in light, dark and narrow windows", async () => {
    await page.evaluate(() => window.scrollTo(0, 0));
    await shot("03-library", { fullPage: true });
    await openBook("The Lighthouse Keeper");
    await shot("04-book");
    await closeBook();
    await page.emulateMedia({ colorScheme: "dark" });
    await shot("07-library-dark", { fullPage: true });
    await page.click("#open-settings");
    await page.locator("#settings[open]").waitFor();
    await shot("08-settings-dark");
    await page.click("#settings-cancel");
    await page.emulateMedia({ colorScheme: "light" });
    await page.setViewportSize({ width: 390, height: 844 });
    await shot("09-narrow", { fullPage: true });
    // Nothing may stick out sideways on a phone-sized window.
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth + 1), "horizontal scroll at 390px");
    // The search box shows its whole hint.
    assert.ok(await page.$eval("#filter", (f) => f.clientWidth >= 300), "search box too narrow at 390px");
    // A toast sits above the upload tray rather than over it.
    const trayWasHidden = await page.$eval("#uploads", (u) => u.hidden);
    await page.evaluate(() => { document.querySelector("#uploads").hidden = false; toast("Layout check"); });
    await page.locator("body.tray-open").waitFor({ state: "attached" });
    await page.waitForFunction(() => document.getAnimations().length === 0);
    const tb = await page.locator(".toast", { hasText: "Layout check" }).boundingBox();
    const ub = await page.locator("#uploads").boundingBox();
    assert.ok(tb.y + tb.height <= ub.y, `toast ${JSON.stringify(tb)} overlaps the tray ${JSON.stringify(ub)}`);
    if (trayWasHidden) await page.evaluate(() => { document.querySelector("#uploads").hidden = true; });
    await page.setViewportSize({ width: 1200, height: 860 });
  });

  it("says when the hub stops and reconnects when it is back", async () => {
    expectNetErrors = true;
    await stopHub();
    await page.locator("#offline").waitFor({ timeout: 15000 });
    await shot("10-offline");
    await startHub();
    await page.locator("#offline").waitFor({ state: "hidden", timeout: 15000 });
    expectNetErrors = false;
    await card("The Lighthouse Keeper").waitFor();
  });

  it("opens the running app when started a second time", () => {
    const out = execFileSync(exe("ebsync"), ["--data", dirs.data], { env, encoding: "utf8", timeout: 20000 });
    assert.match(out, /already running/);
    assert.match(out, new RegExp(`http://127\\.0\\.0\\.1:${ports.app}/\\?k=`));
  });

  it("unpairs the Kobo over USB", async () => {
    await page.click("text=Re-pair or unpair over USB");
    await page.locator("#usb[open]").waitFor();
    await page.click("#usb >> text=Find my Kobo");
    await page.locator("#usb .pair-results .note, #usb .pair-results .vol").first().waitFor();
    if (!(await page.$("#usb .manual[open]"))) await page.click("#usb .manual summary");
    await page.fill("#usb .manual input", dirs.vol);
    await page.click("#usb >> text=Check this location");
    await waitText("#usb .vol", "Paired with this computer");
    await page.click("#usb .vol >> text=Unpair");
    await confirm("Unpair");
    await waitText(".success", "Unpaired");
    await waitText(".success", "put back from Kobo eReader.conf.ebsync-used-");
    assert.equal(conf(), stockConf, "unpairing gave back the settings file as it was before pairing");
    await page.locator("#setup").waitFor(); // no Kobo paired any more
  });

  it("logged no errors in the page", () => {
    assert.deepEqual(problems, []);
  });
});
