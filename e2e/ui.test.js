"use strict";
// End-to-end tests of the app. They build the real ebsync binary, start it
// the way double-clicking it does, and drive the app in Chromium. A fake Kobo
// USB volume is paired through the app, and kobosim plays the Kobo: it syncs,
// downloads, reads and deletes books with the requests a Kobo makes.
//
// Run from the repository root (needs Go and Playwright):
//   node --test e2e/ui.test.js
// Screenshots go to $E2E_SCREENSHOTS (default: a temporary folder).

const { describe, it, before, beforeEach, after } = require("node:test");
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
const { accessible, barriers } = require("./accessible.js");

const ROOT = path.resolve(__dirname, "..");
const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "ebsync-e2e-"));
const OUT = process.env.E2E_SCREENSHOTS || path.join(tmp, "screenshots");
const exe = (n) => path.join(tmp, process.platform === "win32" ? `${n}.exe` : n);
// A long name, which no line can be broken in: on Windows whole paths are like
// that.
const deep = path.join(tmp, "a_folder_with_a_long_name_that_does_not_fit_in_a_narrow_window");
const dirs = {
  data: path.join(tmp, "data"),
  kobo: path.join(deep, "Kobo folder"),
  kobo2: path.join(deep, "Kobo folder 2"),
  books: path.join(tmp, "books"),
  vol: path.join(deep, "KOBOeReader"),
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

const hubRuns = () => hub && hub.exitCode === null && hub.signalCode === null;

async function stopHub() {
  if (!hubRuns()) return;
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

// endRoutes takes away what a test put between the page and the hub. It waits
// for the answers that are on their way: Playwright gives those by itself when
// it does not, and then fails the file, not a test, when they arrive.
const endRoutes = () => page.unrouteAll({ behavior: "wait" });

// once answers the next request for an address in place of the hub. Playwright
// has {times: 1} for that; but when it was used, Playwright stops looking at
// the page's requests, and an answer that is set up in that moment is lost.
async function once(url, answer) {
  let used = false;
  await page.route(url, (r) => {
    if (used) return r.continue();
    used = true;
    return r.fulfill(answer);
  });
}

// hold keeps requests waiting between the page and the hub: all of them, or
// the first ones. letGo lets the next one go on, or gives it an answer instead
// of the hub's.
const held = [];
const hold = (url, first = Infinity) => page.route(url, async (r) => {
  const answer = first-- > 0 ? await new Promise((f) => { held.push(f); }) : null;
  await (answer ? r.fulfill(answer) : r.continue());
});
async function letGo(answer) {
  await until(() => held.length, 5000, "a request");
  held.shift()(answer);
}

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

async function state() {
  return (await page.request.get(`http://127.0.0.1:${ports.app}/api/state`)).json();
}

// elsewhere changes the number of a book in its series behind the page's
// back, as another window would, and waits until the page shows it.
async function elsewhere(title, number) {
  const b = (await state()).books.find((x) => x.title === title);
  const r = await page.request.post(`http://127.0.0.1:${ports.app}/api/books/${b.id}/metadata`,
    { headers: { "X-EBS": "1" }, data: { series: "Seasons", series_index: number } });
  assert.ok(r.ok(), await r.text());
  await card(title).locator(".series", { hasText: `#${number}` }).waitFor();
  if (await page.isVisible("#detail")) await waitText("#detail-head", `#${number}`);
}

// focused tells what has the focus: its id, or else its text.
function focused() {
  return page.evaluate(() => {
    const n = document.activeElement;
    return n.id || n.textContent.trim().replace(/\s+/g, " ") || n.tagName;
  });
}

// leavingAsks tells whether the browser asks before the page is left or closed.
function leavingAsks() {
  return page.evaluate(() => {
    const e = new Event("beforeunload", { cancelable: true });
    window.dispatchEvent(e);
    return e.defaultPrevented;
  });
}

// inFront tells whether nothing covers the middle of a node.
function inFront(locator) {
  return locator.evaluate((n) => {
    const r = n.getBoundingClientRect();
    return n.contains(document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2));
  });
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
  page.setDefaultTimeout(15000);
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

// A test that failed may have left the hub stopped, requests waiting, a window
// open, or words in the search box: the next one starts afresh.
beforeEach(async () => {
  if (!hubRuns()) await startHub();
  while (held.length) held.shift()();
  await endRoutes();
  await page.evaluate(() => {
    for (const d of document.querySelectorAll("dialog[open]")) d.close();
    const f = document.querySelector("#filter");
    if (!f || !f.value) return;
    f.value = "";
    f.dispatchEvent(new Event("input"));
  });
});

describe("ebook_sync app", () => {
  it("asks to sign in without the link", async () => {
    const ctx = await browser.newContext();
    const p = await ctx.newPage();
    const r = await p.goto(`http://127.0.0.1:${ports.app}/`);
    assert.equal(r.status(), 401);
    assert.match(await p.textContent("body"), /double-click/);
    await accessible(p, "sign-in");
    const api = await p.request.get(`http://127.0.0.1:${ports.app}/api/state`);
    assert.equal(api.status(), 401);
    await ctx.close();
  });

  it("starts with the setup steps and an empty library", async () => {
    await page.goto(link);
    await page.locator("#setup").waitFor();
    assert.equal(await page.getAttribute("#step-connect", "class"), "step current");
    assert.equal(await page.getAttribute("#step-connect", "aria-current"), "step");
    assert.equal(await page.textContent("#step-connect h3"), "Step 1: Connect your Kobo by USB");
    await page.locator("#empty").waitFor();
    assert.match(await page.textContent("#device-chip"), /No Kobo paired yet/);
    assert.match(await page.textContent("#empty-folder"), /Kobo folder/);
    assert.match(await page.textContent("#version"), /e2e/);
    await shot("01-first-run", { fullPage: true });
    await accessible(page, "first run");
  });

  it("pairs a Kobo found by typing its location", async () => {
    await page.click("text=Find my Kobo");
    await page.locator(".pair-results .note, .pair-results .vol").first().waitFor();
    if (!(await page.$(".manual[open]"))) await page.click(".manual summary");
    await page.fill(".manual input", `"${dirs.vol}"`); // quotes, as "Copy as path" adds them
    await page.click("text=Check this location");
    const vol = page.locator(".vol");
    await vol.waitFor();
    // It says how little is known about this Kobo, and about another model.
    await waitText(".vol .note.warn", "ebook_sync has not been tried on a real Kobo yet, only on a simulated one. Pairing can be undone with Unpair.");
    const version = path.join(dirs.vol, ".kobo", "version"), libraTwo = fs.readFileSync(version, "utf8");
    fs.writeFileSync(version, libraTwo.replace(/388$/, "383"));
    await page.click("text=Check this location");
    await waitText(".vol .note.warn", "ebook_sync is made for the Kobo Libra 2, and has not been tried on this model. Pairing can be undone with Unpair.");
    fs.writeFileSync(version, libraTwo);
    await page.click("text=Check this location");
    await vol.locator("strong", { hasText: /^Kobo Libra 2$/ }).waitFor();
    assert.match(await vol.textContent(), /Syncs with the Kobo store/);
    assert.match(await vol.textContent(), new RegExp(`reach this computer at ${LAN.replaceAll(".", "\\.")}`));
    await page.click(".pair > .explain summary");
    await accessible(page, "a Kobo to pair");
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
    assert.equal(await page.textContent("#step-connect h3"), "Step 1, done: Connect your Kobo by USB");
    assert.equal(await page.getAttribute("#step-sync", "aria-current"), "step");
    await waitText("#sync-wait", "Waiting for your Kobo");
    await waitText("#device-chip", "Waiting for its first Sync");
    await shot("02-paired", { fullPage: true });
    await accessible(page, "paired");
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
    await accessible(page, "store unreachable");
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

  it("says that a file is too large without sending it", async () => {
    let sent = 0;
    const count = (r) => { if (r.method() === "POST") sent++; };
    page.on("request", count);
    await page.route("**/api/state", async (r) => {
      const response = await r.fetch(), json = await response.json();
      json.limits.max_upload_mb = 1;
      await r.fulfill({ response, json });
    });
    await page.evaluate(() => refresh());
    await page.setInputFiles("#file-input", { name: "Atlas.epub", mimeType: "application/epub+zip", buffer: Buffer.alloc(1.5 * 1024 * 1024) });
    await page.locator("#upload-list li.bad", { hasText: "Atlas.epub" }).locator(".up-msg", { hasText: "Larger than 1 MB" }).waitFor();
    page.off("request", count);
    assert.equal(sent, 0);
    await endRoutes();
    await page.evaluate(() => refresh());
  });

  it("says that a folder cannot be added", async () => {
    const dir = path.join(tmp, "My books");
    fs.mkdirSync(dir);
    const cdp = await page.context().newCDPSession(page);
    for (const type of ["dragEnter", "dragOver", "drop"]) {
      await cdp.send("Input.dispatchDragEvent", { type, x: 600, y: 400, data: { items: [], files: [dir], dragOperationsMask: 1 } });
    }
    const hint = { hasText: "If it is a folder, drop the books in it instead." };
    await page.locator("#upload-list li.bad", { hasText: "My books" }).locator(".up-msg", hint).waitFor();
    // On Windows a folder looks like an empty file, not like one that cannot be read.
    await page.setInputFiles("#file-input", { name: "On Windows", mimeType: "", buffer: Buffer.alloc(0) });
    await page.locator("#upload-list li.bad", { hasText: "On Windows" }).locator(".up-msg", hint).waitFor();
    assert.equal(await page.isVisible("#offline"), false);
    await page.locator("#uploads-close").press("Enter");
    assert.equal(await page.isVisible("#uploads"), false);
    assert.equal(await focused(), "main", "the list is gone, and the focus is not lost");
  });

  it("shows what could not be added after the list was closed", async () => {
    const report = path.join(tmp, "Report.pdf");
    fs.writeFileSync(report, "%PDF-1.7 not a book");
    await hold("**/api/books");
    await page.setInputFiles("#file-input", [path.join(dirs.books, "Salt and Iron.epub"), report]);
    await until(() => held.length, 5000, "the first file");
    assert.ok(await leavingAsks(), "the browser asks before the page is left");
    await page.click("#uploads-close");
    await letGo();
    await letGo();
    await page.locator("#upload-list li.bad", { hasText: "Report.pdf" }).waitFor();
    assert.deepEqual(await page.locator("#upload-list li strong").allTextContents(), ["Report.pdf"]);
    await until(async () => !(await leavingAsks()), 2000, "the end of the upload");
    await endRoutes();
    await page.click("#uploads-close");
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

  it("shows the settings as they were just saved", async () => {
    await hold("**/api/state"); // the hub is slow to tell what changed
    await settings({ cap: 7 });
    await waitText(".toast", "Settings saved");
    await page.click("#open-settings");
    assert.equal(await page.inputValue("#set-cap"), "7", "saving again would bring back the old number");
    const free = setInterval(() => { while (held.length) held.shift()(); }, 50);
    await endRoutes();
    clearInterval(free);
    // Another window saves other settings while this one only shows them.
    const r = await page.request.post(`http://127.0.0.1:${ports.app}/api/settings`,
      { headers: { "X-EBS": "1" }, data: { kobo_folder: dirs.kobo, new_book_cap: 6 } });
    assert.ok(r.ok(), await r.text());
    await until(() => page.evaluate(() => state.settings.new_book_cap === 6), 5000, "the page to know");
    assert.equal(await leavingAsks(), false, "nothing was typed");
    await page.click("#settings-cancel");
    await settings({ cap: 5 });
    await page.locator("#settings").waitFor({ state: "hidden" });
  });

  it("refuses a settings value it cannot use", async () => {
    const wrong = (sel) => page.$eval(sel, (n) => [n === document.activeElement, n.getAttribute("aria-invalid"), document.getElementById(n.getAttribute("aria-describedby") || "none")?.id]);
    await settings({ folder: path.basename(deep) });
    await waitText("#set-error", "not a full path");
    assert.deepEqual(await wrong("#set-folder"), [true, "true", "set-error"]);
    assert.ok(await leavingAsks(), "the browser asks before the page is left");
    await accessible(page, "settings with an error");
    await page.fill("#set-folder", dirs.kobo);
    await page.fill("#set-cap", "0");
    await page.click("#settings button[type=submit]");
    await waitText("#set-error", "a whole number from 1 to");
    assert.deepEqual(await wrong("#set-cap"), [true, "true", "set-error"]);
    assert.ok(await leavingAsks(), "the number is not saved, either");
    assert.equal(await page.getAttribute("#set-folder", "aria-invalid"), null);
    await page.click("#settings-cancel");
    await page.locator("#settings").waitFor({ state: "hidden" });
    assert.equal(await leavingAsks(), false, "the settings were given up");
    await page.click("#open-settings");
    assert.deepEqual(await page.$$eval("#set-folder, #set-cap", (l) => l.map((n) => n.value)), [dirs.kobo, "5"]);
    await page.click("#settings-cancel");
  });

  it("searches and sorts the library", async () => {
    await page.fill("#filter", "lighthouse");
    await until(async () => (await page.locator("#books .card").count()) === 1, 3000, "one search hit");
    await waitText("#matches[role=status]", "1 book found");
    await page.fill("#filter", "zzz");
    await waitText("#matches", "No book matches your search.");
    await page.fill("#filter", "");
    assert.equal(await page.textContent("#matches"), "");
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
    assert.ok(await inFront(page.locator(".toast", { hasText: "Saved as version 2" })), "the book's window hides the message");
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
    await waitText("#events li", /Winter Orchard: A Novel: Details changed.* \(version 2\)$/);
  });

  it("changes only the details that were edited", async () => {
    const title = "A Field Guide to Small Rivers";
    const book = async () => (await state()).books.find((b) => b.title.startsWith(title));
    const names = ["Martin Luther King, Jr.", "Ann Lee"];
    const { id } = await book();
    const details = async () => (await (await page.request.get(`http://127.0.0.1:${ports.app}/api/books/${id}`)).json()).metadata;
    const authors = async () => (await details()).authors.map((a) => a.name);
    const r = await page.request.post(`http://127.0.0.1:${ports.app}/api/books/${id}/metadata`, { headers: { "X-EBS": "1" }, data: { authors: names } });
    assert.ok(r.ok(), await r.text());
    await card(title).locator(".by", { hasText: "Ann Lee" }).waitFor();
    await openBook(title);
    await page.fill("#f-title", `${title}, Revised`);
    await page.click("text=Save details");
    await waitText("#detail-title", "Revised");
    assert.deepEqual(await authors(), names, "the authors were not edited");
    // A name with a comma in it stays one name, among others or alone.
    assert.equal(await page.inputValue("#f-authors"), names.join("; "));
    await page.fill("#f-authors", names[0]);
    await page.click("text=Save details");
    await waitText("#detail-head .by", /^Martin Luther King, Jr\.$/);
    assert.deepEqual(await authors(), [names[0]]);
    await page.fill("#f-authors", "Martin Luther King, Jr.; Ann Lee; Bo Diaz");
    await page.click("text=Save details");
    await waitText("#detail-head .by", "Bo Diaz");
    assert.deepEqual(await authors(), [...names, "Bo Diaz"]);
    await page.fill("#f-authors", "Ann Lee; Bo Diaz");
    await page.click("text=Save details");
    await waitText("#detail-head .by", /^Ann Lee, Bo Diaz$/);
    // Without such a name, commas are enough.
    await page.fill("#f-authors", "Ann Lee, Bo Diaz, Cy Young");
    await page.fill("#f-title", title);
    await page.click("text=Save details");
    await waitText("#detail-head .by", "Cy Young");
    assert.deepEqual(await authors(), ["Ann Lee", "Bo Diaz", "Cy Young"]);
    await closeBook();
  });

  it("changes a book's cover, and restores an earlier version", async () => {
    const title = "A Field Guide to Small Rivers";
    await openBook(title);
    const cover = () => page.getAttribute("#detail-head img", "src");
    const before = await cover();
    const picture = path.join(tmp, "cover.png");
    await page.locator("#detail-form").screenshot({ path: picture });
    // Choosing no picture after all does not close the book's window, and a
    // new picture leaves words alone that are not saved yet.
    await page.fill("#f-series", "Rivers");
    await page.$eval("#f-cover", (n) => n.dispatchEvent(new Event("cancel", { bubbles: true })));
    assert.equal(await page.isVisible("#confirm"), false, "the book's window is about to close");
    await hold("**/cover");
    await page.setInputFiles("#f-cover", picture);
    await until(() => held.length, 5000, "the picture");
    await page.fill("#f-series", "");
    assert.ok(await leavingAsks(), "the browser asks before the page is left");
    await page.fill("#f-series", "Rivers");
    await letGo();
    await waitText(".toast", "Cover changed");
    await endRoutes();
    await until(async () => (await cover()) !== before, 5000, "the new cover");
    assert.equal(await page.inputValue("#f-series"), "Rivers");
    await page.fill("#f-series", "");
    const version = Number(/Version (\d+)/.exec(await page.textContent("#detail-head .pills"))[1]);
    assert.match(await page.locator("#detail-history li").first().textContent(), new RegExp(`^Version ${version}.*Cover changed`));
    await page.getByRole("button", { name: "Restore this version (1)" }).click();
    await confirm("Restore");
    await waitText("#detail-head .pills", `Version ${version + 1}`);
    assert.equal(await page.textContent("#detail-title"), title);
    assert.match(await page.textContent("#detail-head .by"), /^(?!.*Cy Young)/, "the authors of version 1");
    await closeBook();
    await waitText("#events li", new RegExp(`${title}: Cover changed \\(version ${version}\\)$`));
    await waitText("#events li", new RegExp(`${title}: Version 1 restored, as version ${version + 1}$`));
  });

  it("says what is wrong with a detail, and saves nothing", async () => {
    const { id } = (await state()).books.find((b) => b.title === "Notes from the Harbour");
    await openBook("Notes from the Harbour");
    const version = await page.textContent("#detail-head .pills");
    const refused = async (sel, value, message) => {
      const old = await page.inputValue(sel);
      await page.fill(sel, value);
      await page.click("text=Save details");
      await waitText("#f-error[role=alert]", message);
      assert.deepEqual(await page.$eval(sel, (n) => [n === document.activeElement, n.getAttribute("aria-invalid"), n.getAttribute("aria-describedby")]), [true, "true", "f-error"], sel);
      await page.fill(sel, old);
    };
    await refused("#f-title", " ", "A book needs a title.");
    await refused("#f-index", "2", "Type the name of the series too");
    await page.fill("#f-series", "Lights");
    await refused("#f-index", "two", "a number, such as 2 or 2.5");
    await refused("#f-authors", " ", "A book needs at least one author.");
    // What only the hub finds is said in the same place.
    allowedFailures.add(`400 POST /api/books/${id}/metadata`);
    const authors = await page.inputValue("#f-authors");
    await page.fill("#f-authors", Array.from({ length: 33 }, (_, i) => `Author ${i}`).join(", "));
    await page.click("text=Save details");
    await waitText("#f-error", "A book can have at most 32 authors.");
    assert.equal(await page.textContent("#detail-head .pills"), version);
    await page.fill("#f-authors", authors);
    await page.fill("#f-index", "1,5");
    await page.click("text=Save details");
    await waitText("#detail-head", "Lights #1.5");
    assert.equal(await page.isVisible("#f-error"), false);
    await closeBook();
  });

  it("does not lose words that are not saved yet", async () => {
    await openBook("Winter Orchard: A Novel");
    await page.fill("#f-title", "Winter Orchard: A Nov");
    await page.keyboard.press("Escape");
    await waitText("#confirm[open]", "Close without saving?");
    await page.click("#confirm-cancel");
    assert.equal(await page.inputValue("#f-title"), "Winter Orchard: A Nov");
    assert.ok(await leavingAsks(), "the browser asks before the page is left");
    // The key is held down: a browser heeds only the first objection.
    await page.focus("#f-title");
    for (let i = 0; i < 12; i++) {
      await page.keyboard.down("Escape");
      await page.waitForTimeout(30);
    }
    await page.keyboard.up("Escape");
    if (await page.isVisible("#confirm")) await page.click("#confirm-cancel");
    assert.ok(await page.isVisible("#detail"), "holding the Escape key closed the window");
    assert.equal(await page.inputValue("#f-title"), "Winter Orchard: A Nov");
    // The book changes in another window.
    await elsewhere("Winter Orchard: A Novel", 4);
    assert.equal(await page.inputValue("#f-title"), "Winter Orchard: A Nov");
    assert.equal(await focused(), "f-title");
    await page.click("#detail-close");
    await confirm("Close without saving");
    await page.locator("#detail").waitFor({ state: "hidden" });
    await openBook("Winter Orchard: A Novel");
    assert.equal(await page.inputValue("#f-title"), "Winter Orchard: A Novel");
    await elsewhere("Winter Orchard: A Novel", 2);
    await closeBook();
    assert.equal(await leavingAsks(), false);
  });

  it("keeps what was typed last when it is saved twice in a row", async () => {
    const title = "Winter Orchard: A Novel";
    await hold("**/metadata");
    await openBook(title);
    await page.fill("#f-title", "Winter Orchard: The Beginning");
    await page.click("text=Save details");
    await until(() => held.length, 5000, "the first request");
    await page.fill("#f-title", title); // taken back
    await page.fill("#f-index", "2");
    await page.click("text=Save details");
    await page.waitForTimeout(200);
    assert.equal(held.length, 1, "the second time was not saved after the first");
    await letGo();
    await until(() => held.length, 5000, "the second request");
    await page.fill("#f-index", "3");
    await page.click("text=Save details");
    await page.waitForTimeout(200);
    assert.equal(held.length, 1, "the third time was not saved after the second");
    await letGo();
    await letGo();
    await waitText("#detail-head", "Seasons #3");
    await waitText("#detail-title", title);
    // All of it is taken back while it is being saved.
    await page.fill("#f-index", "7");
    await page.click("text=Save details");
    await until(() => held.length, 5000, "the first request");
    await page.fill("#f-index", "3");
    await page.click("text=Save details");
    await letGo();
    await letGo();
    await waitText("#detail-head", "Seasons #3");
    assert.equal(await page.locator(".toast", { hasText: "Nothing was changed" }).count(), 0);
    await until(async () => !(await leavingAsks()), 5000, "everything to be saved");
    await closeBook();
    // The first one fails: what it was to change goes with the second.
    allowedFailures.add(`507 POST /api/books/${(await state()).books.find((b) => b.title === title).id}/metadata`);
    await openBook(title);
    await page.fill("#f-series", "Orchards");
    await page.click("text=Save details");
    await until(() => held.length, 5000, "the first request");
    await page.fill("#f-index", "4");
    await page.click("text=Save details");
    await letGo({ status: 507, json: { error: "The disk is full." } });
    await waitText("#f-error", "The disk is full.");
    await letGo();
    await waitText("#detail-head", "Orchards #4");
    assert.equal(await page.isVisible("#f-error"), false);
    await closeBook();
    await endRoutes();
    await elsewhere(title, 2);
  });

  it("does not let the words of one book wait for another book", async () => {
    const books = { "Winter Orchard: A Novel": "5", "Salt and Iron": "6" };
    const before = (await state()).books;
    await hold("**/metadata");
    for (const [title, number] of Object.entries(books)) {
      await openBook(title);
      await page.fill("#f-series", "Seasons");
      await page.fill("#f-index", number);
      await page.click("text=Save details");
      await closeBook();
    }
    await until(() => held.length === 2, 5000, "both requests");
    await page.waitForTimeout(200); // the window is gone, and the words in it
    assert.ok(await leavingAsks(), "the browser asks before the page is left");
    await letGo();
    await letGo();
    for (const [title, number] of Object.entries(books)) await card(title).locator(".series", { hasText: `#${number}` }).waitFor();
    assert.equal(await leavingAsks(), false, "everything is saved");
    // The words of a save that failed are given up with the message about it.
    const salt = before.find((b) => b.title === "Salt and Iron");
    allowedFailures.add(`507 POST /api/books/${salt.id}/metadata`);
    await openBook("Salt and Iron");
    await page.fill("#f-series", "Metals");
    await page.click("text=Save details");
    await closeBook();
    await letGo({ status: 507, json: { error: "The disk is full." } });
    const failure = page.locator(".toast.error", { hasText: "The changes to “Salt and Iron” were not saved." });
    await failure.waitFor();
    await page.waitForTimeout(200);
    assert.ok(await leavingAsks(), "the words are only in the message");
    await accessible(page, "a message about something that went wrong");
    await failure.locator("button", { hasText: "Close" }).click();
    assert.equal(await leavingAsks(), false);
    await endRoutes();
    await openBook("Salt and Iron");
    await page.fill("#f-series", "");
    await page.fill("#f-index", "");
    await page.click("text=Save details");
    await until(async () => !(await state()).books.find((b) => b.id === salt.id).series, 5000, "the series to be gone");
    await closeBook();
    await elsewhere("Winter Orchard: A Novel", 2);
  });

  it("does not mix up two books while one is being saved", async () => {
    const title = "Winter Orchard: A Novel";
    const form = () => page.$eval("#detail-form", (n) => [...n.querySelectorAll("input[type=text]")].map((i) => i.value).join("|"));
    const save = async (number, answer) => {
      await openBook(title);
      await page.fill("#f-index", number);
      await page.click("text=Save details");
      await until(() => held.length, 5000, "the request");
      await closeBook(); // which asks nothing: the words are being saved
      await openBook("Salt and Iron");
      const words = await form();
      const done = page.waitForResponse("**/metadata");
      await letGo(answer);
      await done;
      await page.waitForTimeout(300);
      assert.equal(await form(), words);
      await closeBook(); // nor here: nothing was typed
    };
    await hold("**/metadata");
    await save("3");
    await card(title).locator(".series", { hasText: "#3" }).waitFor();
    // Saving fails after the window was closed. The words are not lost.
    const id = (await state()).books.find((b) => b.title === title).id;
    allowedFailures.add(`507 POST /api/books/${id}/metadata`);
    await save("4", { status: 507, json: { error: "The disk is full." } });
    const failure = page.locator(".toast.error", { hasText: `The changes to “${title}” were not saved. The disk is full.` });
    const again = failure.locator("button", { hasText: "Edit again" });
    await failure.waitFor();
    await endRoutes();
    // Neither when the book cannot be shown, nor when a window is open in which
    // other words were typed.
    allowedFailures.add(`502 GET /api/books/${id}`);
    await once(`**/api/books/${id}`, { status: 502, body: "" });
    await again.click();
    await waitText(".toast", "ebook_sync is not answering");
    await page.locator("#offline").waitFor({ state: "hidden", timeout: 10000 });
    const goOn = async (book) => {
      await openBook(book);
      await page.fill("#f-series", "Metals");
      await again.click();
      await waitText("#confirm[open]", "Close without saving?");
      await page.click("#confirm-cancel");
      await again.waitFor();
      assert.equal(await page.inputValue("#f-series"), "Metals", book);
    };
    await goOn(title);
    await page.click("#detail-close");
    await confirm("Close without saving");
    await goOn("Salt and Iron");
    await hold(`**/api/books/${id}`, 1);
    await again.click();
    await confirm("Close without saving");
    await until(() => held.length, 5000, "the request for the book");
    await page.waitForTimeout(200);
    assert.ok(await leavingAsks(), "the words are not in the form yet");
    await letGo();
    await page.locator("#detail[open] #detail-title", { hasText: title }).waitFor();
    assert.equal(await page.inputValue("#f-index"), "4");
    assert.equal(await failure.count(), 0);
    await endRoutes();
    await page.click("text=Save details");
    await waitText("#detail-head", "#4");
    await closeBook();
    await elsewhere(title, 2);
  });

  it("puts back only what was edited when saving failed", async () => {
    const title = "Salt and Iron";
    const { id } = (await state()).books.find((b) => b.title === title);
    allowedFailures.add(`507 POST /api/books/${id}/metadata`);
    await hold("**/metadata");
    await openBook(title);
    await page.fill("#f-title", "Salt and Iron: A Novel");
    await page.click("text=Save details");
    await closeBook();
    await letGo({ status: 507, json: { error: "The disk is full." } });
    const failure = page.locator(".toast.error", { hasText: `The changes to “${title}” were not saved.` });
    await failure.waitFor();
    await endRoutes();
    // Meanwhile, another window puts the book in a series.
    await elsewhere(title, 3);
    await failure.locator("button", { hasText: "Edit again" }).click();
    await page.locator("#detail[open] #detail-title", { hasText: title }).waitFor();
    assert.deepEqual(await page.$$eval("#f-title, #f-series, #f-index", (l) => l.map((n) => n.value)), ["Salt and Iron: A Novel", "Seasons", "3"]);
    await page.fill("#f-title", title);
    await page.fill("#f-series", "");
    await page.fill("#f-index", "");
    await page.click("text=Save details");
    await until(async () => !(await state()).books.find((b) => b.id === id).series, 5000, "the series to be gone");
    await closeBook();
  });

  it("keeps your place when something changes elsewhere", async () => {
    const title = "Winter Orchard: A Novel";
    await page.locator("#devices button", { hasText: "Forget this Kobo" }).focus();
    await page.evaluate(() => { for (const n of document.querySelectorAll("#devices .device, #books .card img")) n.kept = true; });
    await elsewhere(title, 5);
    assert.equal(await focused(), "Forget this Kobo");
    // What did not change is left alone: a screen reader does not read it
    // again, and pictures do not flicker.
    assert.ok(await page.evaluate(() => [...document.querySelectorAll("#devices .device, #books .card img")].filter((n) => n.kept).length >= 5));
    // The order of the books changes with it.
    await card("Salt and Iron").locator("button").focus();
    await elsewhere(title, 6);
    assert.equal(await focused(), "Salt and Iron");
    await openBook(title);
    await page.focus("#f-policy");
    await elsewhere(title, 7);
    assert.equal(await focused(), "f-policy");
    await page.focus("#f-series");
    await elsewhere(title, 2);
    assert.equal(await focused(), "f-series");
    await closeBook();
  });

  it("keeps up when many things change at once", async () => {
    // Slow answers, as for a large library.
    let looks = 0, now = 0, most = 0, last = 0;
    await page.route("**/api/state", async (r) => {
      looks++;
      last = Date.now();
      most = Math.max(most, ++now);
      await new Promise((f) => setTimeout(f, 300));
      await r.continue();
      now--;
    });
    await page.evaluate(async () => {
      for (let i = 0; i < 40; i++) {
        scheduleRefresh();
        await new Promise((f) => setTimeout(f, 50));
      }
    });
    const end = Date.now();
    await until(() => last > end - 100 && !now, 5000, "a look after the last change");
    await endRoutes();
    assert.ok(looks >= 3, `${looks} looks in two seconds`);
    assert.equal(most, 1, "an older answer could replace a newer one");
  });

  it("draws only the books that changed", async () => {
    // A large library was drawn anew after every change: half a second for
    // 5,000 books, in which the page did not answer.
    const made = await page.evaluate(() => {
      const real = state;
      const books = Array.from({ length: 400 }, (_, i) => ({ ...real.books[i % real.books.length], id: `book-${i}`, title: `Book ${i}`, rev: 1 }));
      state = { ...real, books };
      const card = (id) => document.querySelector(`#books [data-id="${id}"]`);
      const create = document.createElement;
      let n = 0;
      document.createElement = function (...a) { n++; return create.apply(this, a); };
      const count = (change) => { n = 0; change(); return n; };
      const type = (text) => { const f = document.querySelector("#filter"); f.value = text; f.dispatchEvent(new Event("input")); };
      // What it says about the book itself, not which version is on the Kobo.
      const told = (id) => ["h3", ".meta"].map((part) => card(id).querySelector(part).innerText).join("\n");
      const out = { all: count(render), nothing: count(render) };
      out.one = count(() => { state = { ...state, books: books.map((b, i) => (i === 7 ? { ...b, title: "A new name", rev: 2 } : b)) }; render(); });
      out.shown = told("book-7");
      out.back = count(() => { state = { ...state, books }; render(); });
      out.shownBack = told("book-7");
      out.search = count(() => { type("Book 39"); type(""); });
      out.cards = document.querySelectorAll("#books .card").length;
      out.kobos = count(() => { state = { ...state, devices: [...real.devices, { ...real.devices[0], id: "another" }] }; render(); });
      out.pills = card("book-9").querySelector(".pills").innerText;
      document.createElement = create;
      state = real;
      render();
      return out;
    });
    assert.ok(made.all > 2000, `${made.all} elements for 400 books`);
    const few = made.nothing + 40;
    assert.ok(made.nothing < 400 && made.one < few && made.back < few && made.search < 2 * few, JSON.stringify(made));
    assert.match(made.shown, /^A new name\n.*version 2/);
    assert.match(made.shownBack, /^Book 7\n/);
    assert.doesNotMatch(made.shownBack, /version 2/);
    assert.equal(made.cards, 400);
    assert.match(made.pills, /^Kobo.*: /, "with two Kobos, a book says which one it is on");
  });

  it("goes on showing the library when an answer is cut off", async () => {
    const books = await page.locator("#books .card").count();
    await once("**/api/state", { contentType: "application/json", body: '{"books": [' });
    await page.evaluate(() => scheduleRefresh());
    await page.locator("#offline").waitFor();
    assert.equal(await page.locator("#books .card").count(), books);
    await page.locator("#offline").waitFor({ state: "hidden", timeout: 10000 });
  });

  it("works in many tabs at once", async () => {
    // A browser has at most six connections to one address, for all its tabs
    // together, and starting the app again opens one more tab. Playwright
    // shows every tab as if it were in front: the test tells which are not.
    const inFrontNow = (p, yes) => p.evaluate((yes) => {
      Object.defineProperty(document, "hidden", { configurable: true, value: !yes });
      document.dispatchEvent(new Event("visibilitychange"));
    }, yes);
    const ctx = await browser.newContext();
    const tabs = [];
    for (let i = 0; i < 8; i++) {
      if (i) await inFrontNow(tabs[i - 1], false);
      const p = await ctx.newPage();
      tabs.push(p);
      await p.goto(link, { timeout: 8000 });
      await p.locator("#books .card", { hasText: "Salt and Iron" }).waitFor({ timeout: 8000 });
    }
    // The first tab shows at once what changed while nobody saw it, and then
    // what changes while somebody does.
    const [first] = tabs;
    const number = (n) => first.locator("#books .card .series", { hasText: `Seasons #${n}` }).waitFor({ timeout: 5000 });
    await elsewhere("Winter Orchard: A Novel", 8);
    await inFrontNow(tabs.at(-1), false);
    await inFrontNow(first, true);
    await number(8);
    await elsewhere("Winter Orchard: A Novel", 2);
    await number(2);
    await ctx.close();
  });

  it("warns before the disk with the library is full", async () => {
    let left = 12;
    await page.route("**/api/state", async (r) => {
      const real = await r.fetch();
      await r.fulfill({ response: real, json: { ...(await real.json()), disk_left_mb: left } });
    });
    const warning = page.locator("#banners .banner");
    const look = () => page.evaluate(() => refresh());
    await look();
    assert.equal(await warning.innerText(), "The disk with your library is almost full. It has 12 MB left. Make some room on it, or new books may not fit.");
    await accessible(page, "an almost full disk");
    left = 0;
    await look();
    assert.match(await warning.innerText(), /It has 0 MB left/);
    left = undefined;
    await look();
    assert.equal(await warning.count(), 0, "the warning goes when there is room again");
    await endRoutes();
  });

  it("can be used with the keyboard alone", async () => {
    await page.reload();
    await card("Salt and Iron").waitFor();
    const tab = async (n = 1) => { for (let i = 0; i < n; i++) await page.keyboard.press("Tab"); };
    await tab();
    assert.equal(await focused(), "Skip to the content");
    assert.ok(await inFront(page.locator(".skip")), "the link is seen when it has the focus");
    await page.keyboard.press("Enter");
    assert.equal(await focused(), "main");
    // One letter does nothing by itself (WCAG 2.1.4): speech input types
    // letters by accident.
    for (const key of "/abcdefghijklmnopqrstuvwxyz?") await page.keyboard.press(key);
    assert.equal(await focused(), "main");
    assert.equal(await page.inputValue("#filter"), "");
    await tab(3); // over the search box and the order
    const book = await focused();
    assert.equal(book, await page.locator("#books .card .title").first().textContent());
    await page.keyboard.press("Enter");
    await page.locator("#detail[open] #detail-title", { hasText: book }).waitFor();
    assert.equal(await focused(), "detail-close");
    await page.keyboard.press("Escape");
    await page.locator("#detail").waitFor({ state: "hidden" });
    assert.equal(await focused(), book, "closing the window goes back to the book");
    // From the status of the Kobo to the part of the page about it.
    await page.locator("#device-chip").press("Enter");
    assert.equal(await focused(), "kobos-title");
  });

  it("closes a window with a click beside it, but not in the middle of one", async () => {
    await openBook("Salt and Iron");
    await page.mouse.move(10, 400);
    await page.mouse.down();
    assert.ok(await page.isVisible("#detail"), "pressing the button is not a click yet");
    await page.mouse.move(600, 400);
    await page.mouse.up();
    assert.ok(await page.isVisible("#detail"), "the click was taken back");
    // Selecting text, the mouse may leave the window. (The click before it
    // ends what the mouse selected so far, which would be dragged.)
    const title = await page.locator("#f-title").boundingBox();
    const y = title.y + title.height / 2;
    await page.mouse.click(title.x + 60, y);
    await page.waitForTimeout(600); // or it is a double click
    await page.mouse.down();
    await page.mouse.move(10, y);
    await page.mouse.up();
    assert.ok(await page.$eval("#f-title", (n) => n.selectionEnd > n.selectionStart), "the mouse selected text");
    assert.ok(await page.isVisible("#detail"), "the click began in the window");
    await page.mouse.click(10, 400);
    await page.locator("#detail").waitFor({ state: "hidden" });
    // The second half of a double click on a book lands beside its window.
    await page.evaluate(() => window.scrollTo(0, 0));
    const { x: left, y: top } = await page.locator("#books .card").first().boundingBox();
    await page.mouse.click(left + 40, top + 40);
    await page.locator("#detail[open]").waitFor();
    await page.mouse.down({ clickCount: 2 });
    await page.mouse.up({ clickCount: 2 });
    await page.waitForTimeout(200);
    assert.ok(await page.isVisible("#detail"), "a double click opens a book and closes it again");
    await closeBook();
  });

  it("offers to convert a book again that an older version converted", async () => {
    await openBook("Salt and Iron");
    assert.equal(await page.locator("text=Convert again").count(), 0, "this version converted it");
    await closeBook();
    await page.route(/\/api\/books\/[^/]+$/, async (r) => {
      const response = await r.fetch(), json = await response.json();
      await r.fulfill({ response, json: { ...json, older_converter: true } });
    });
    await openBook("Salt and Iron");
    await accessible(page, "a book of an older version");
    const [sent] = await Promise.all([page.waitForRequest((r) => r.method() === "POST"), page.locator("text=Convert again").press("Enter")]);
    assert.match(sent.url(), /\/renderer$/);
    assert.deepEqual(sent.postDataJSON(), { renderer: "auto" });
    await page.locator(".toast", { hasText: "This version is already in your library" }).waitFor();
    await endRoutes();
    await closeBook();
  });

  it("gives back a book's file", async () => {
    await openBook("Salt and Iron");
    const [d] = await Promise.all([page.waitForEvent("download"), page.click("text=Download the file")]);
    assert.match(d.suggestedFilename(), /^Salt and Iron.*\.epub$/);
    assert.equal(fs.readFileSync(await d.path()).subarray(0, 4).toString("latin1"), "PK\x03\x04");
    assert.notEqual(await page.getAttribute("#detail-actions a", "download"), null, "an error does not replace the page");
    await closeBook();
  });

  it("holds an update to a book being read until asked", async () => {
    await kobo("read", "Lighthouse", "40");
    await page.setInputFiles("#file-input", path.join(dirs.books, "updates", "The Lighthouse Keeper.epub"));
    await card("The Lighthouse Keeper").locator(".pill", { hasText: "Version 2 held back" }).waitFor({ timeout: 10000 });
    await openBook("The Lighthouse Keeper");
    await waitText("#detail-kobo", "can't tell which chapter you're on");
    await shot("05-update-held");
    await accessible(page, "book with a held update");
    await page.locator("text=Send the update now").press("Enter");
    await waitText("#detail-kobo", "Version 2 arrives at the next Sync");
    assert.equal(await focused(), "On your Kobo", "the button is gone, and the focus is on the part it was in");
    await closeBook();
    await kobo("sync");
    await card("The Lighthouse Keeper").locator(".pill", { hasText: "On Kobo (version 2)" }).waitFor();
  });

  it("asks what to do with a book it cannot place", async () => {
    await page.setInputFiles("#file-input", path.join(dirs.books, "decide", "Salt and Iron (another edition).epub"));
    await page.locator("#attention").waitFor();
    await waitText("#intake .notice", "Is this an update of");
    await shot("06-decision");
    await accessible(page, "a question");
    // A decision that did not work out is not shown as done.
    const why = "It could not be added: disk full.";
    await once("**/api/intake/*", { json: { outcome: "failed", message: why } });
    await page.click("text=Add as a separate book");
    const failure = page.locator(".toast.error", { hasText: why });
    await failure.waitFor();
    await failure.locator("button", { hasText: "Close" }).click();
    await failure.waitFor({ state: "detached" });
    await page.click("text=Add as a separate book");
    await page.locator("#attention").waitFor({ state: "hidden" });
    await until(async () => (await card("Salt and Iron").count()) === 2, 5000, "two Salt and Iron books");
    // The upload tray stops pointing at a decision that was made.
    await page.locator("#upload-list li.ok", { hasText: "another edition" }).locator(".up-msg", { hasText: "Added to your library." }).waitFor();
  });

  it("asks about the letters of a text file, and then about the book", async () => {
    const line = "Za\xbf\xf3\xb3\xe6 g\xea\x9cl\xb9 ja\x9f\xf1, powiedzia\xb3 \xb3\xf3dzki \xbfeglarz i spojrza\xb3 na \x9cwiec\xea.\n\n"; // windows-1250
    const text = "The first pages of this book are in plain English.\n\n".repeat(30) + line.repeat(20);
    const file = { name: "Tomas Reyes - Salt and Iron.txt", mimeType: "text/plain", buffer: Buffer.from(text, "latin1") };
    await page.setInputFiles("#file-input", file);
    const asked = page.locator("#intake .notice", { hasText: file.name });
    const upload = page.locator("#upload-list li", { hasText: file.name }).locator(".up-msg");
    await asked.locator(".choice", { hasText: "Zażółć gęślą jaźń" }).locator("button", { hasText: "Read it as windows-1250" }).click();
    await asked.locator("p", { hasText: "Is this an update of" }).waitFor();
    assert.equal(await asked.count(), 1, "one question about a file at a time");
    await until(async () => (await upload.textContent()).startsWith("Is this an update of"), 5000, "the next question beside the file that was added");
    await asked.locator("text=Ignore this file").click();
    await asked.waitFor({ state: "detached" });
    await until(async () => (await upload.textContent()) === "Ignored.", 5000, "the file as ignored");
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
    await page.locator("#confirm[open]").waitFor();
    await accessible(page, "a question before a book is deleted");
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
    await accessible(page, "Trash");
    // The list of added files leaves room to scroll to the end of the page.
    await until(async () => !(await page.locator(".toast").count()), 12000, "the messages to go");
    await page.setInputFiles("#file-input", { name: "report.pdf", mimeType: "application/pdf", buffer: Buffer.from("%PDF-1.7") });
    await page.locator("#upload-list li.bad", { hasText: "report.pdf" }).waitFor();
    const size = page.viewportSize();
    for (const [width, height] of [[390, 844], [1100, 480]]) {
      await page.setViewportSize({ width, height });
      await accessible(page, `The list of added files in ${width} × ${height}`);
    }
    await page.setViewportSize(size);
    await page.click("#uploads-close");
    await page.locator("#trash button", { hasText: "Restore" }).click();
    await page.locator("#trash-section").waitFor({ state: "hidden" });
    await until(async () => (await card("Salt and Iron").count()) === 2, 5000, "the restored book");
  });

  it("shows a book removed on the Kobo and sends it again", async () => {
    await kobo("delete", "Field Guide");
    await card("A Field Guide to Small Rivers").locator(".pill", { hasText: "Removed on the Kobo" }).waitFor();
    await openBook("A Field Guide to Small Rivers");
    await page.locator("text=Send to this Kobo again").press("Enter");
    await page.locator("#detail-kobo button", { hasText: "Remove from this Kobo" }).waitFor();
    assert.equal(await focused(), "On your Kobo", "a second press of the key must not remove the book");
    await closeBook();
    await kobo("sync");
    assert.match(await kobo("list"), /A Field Guide to Small Rivers/);
  });

  it("asks before deleting a book whose file left the Kobo folder", async () => {
    fs.rmSync(path.join(dirs.kobo, "Notes from the Harbour - Ines Calder.txt"));
    await waitText("#missing .notice", "Its file was removed", 15000);
    await page.locator("#missing >> text=Keep it").press("Enter");
    await page.locator("#attention").waitFor({ state: "hidden" });
    assert.equal(await focused(), "main", "nothing is left to decide, and the focus is not lost");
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
    await accessible(page, "refused files");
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
    await elsewhere("Winter Orchard: A Novel", 3);
    assert.ok(await page.isVisible("#missing .notice .notice"), "the list closed when something else changed");
    await shot("missing");
    await accessible(page, "files that are gone");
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

  it("can be left while it opens a folder", async () => {
    let asked;
    await page.route("**/api/open", async (r) => {
      asked = await leavingAsks();
      await r.fulfill({ json: {} });
    });
    await page.evaluate(() => openFolder("data"));
    await page.unroute("**/api/open");
    assert.equal(asked, false, "the browser asks before the page is left");
  });

  it("leads to the guide", async () => {
    const help = page.locator("#footer").getByRole("link", { name: "Help" });
    assert.equal(await help.getAttribute("href"), "https://github.com/JonathanJiWu/ebook_sync#readme");
    // In a tab of its own: books that are being added go on here.
    assert.equal(await help.getAttribute("target"), "_blank");
  });

  it("looks right in light, dark and narrow windows", async () => {
    await page.evaluate(() => window.scrollTo(0, 0));
    await shot("03-library", { fullPage: true });
    await accessible(page, "library");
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
    // With letters twice as large, as a phone's settings make them, a date is
    // still read across.
    const cdp = await page.context().newCDPSession(page);
    await cdp.send("Page.setFontSizes", { fontSizes: { standard: 32, fixed: 26 } });
    await page.waitForFunction(() => getComputedStyle(document.documentElement).fontSize === "32px");
    const lines = await page.locator("#devices dd").nth(1).evaluate((n) => {
      const r = document.createRange();
      r.selectNodeContents(n);
      return new Set([...r.getClientRects()].map((c) => Math.round(c.top))).size;
    });
    await shot("10-narrow-large-text", { fullPage: true });
    await cdp.send("Page.setFontSizes", { fontSizes: { standard: 16, fixed: 13 } });
    assert.ok(lines <= 2, `with large text, the date in the Kobo's card takes ${lines} lines`);
    await page.setViewportSize({ width: 1200, height: 860 });
  });

  it("says when the hub stops and reconnects when it is back", async () => {
    expectNetErrors = true;
    const offline = page.locator("#offline");
    await stopHub();
    await offline.waitFor({ timeout: 15000 });
    await shot("10-offline");
    await accessible(page, "hub not answering");
    await startHub();
    await offline.waitFor({ state: "hidden", timeout: 15000 });
    await card("The Lighthouse Keeper").waitFor();

    // The same in a book's window, which covers the page.
    await openBook("The Lighthouse Keeper");
    const policy = await page.inputValue("#f-policy");
    await stopHub();
    await offline.waitFor({ timeout: 15000 });
    assert.ok(await inFront(offline), "the book's window hides that ebook_sync is not answering");
    await shot("10-offline-book");
    await accessible(page, "hub not answering, in a book's window");
    const notDone = page.locator(".toast", { hasText: "That did not work: ebook_sync is not answering." });
    await page.selectOption("#f-policy", policy === "manual" ? "immediate" : "manual");
    await notDone.waitFor();
    assert.ok(await inFront(notDone));
    await page.fill("#f-title", "The Lighthouse Keeper's Daughter");
    await page.click("text=Save details");
    await waitText("#f-error", "ebook_sync is not answering.");
    await page.click("#detail-actions >> text=Delete");
    await page.locator("#confirm[open]").waitFor();
    assert.ok(await inFront(offline), "the question hides that ebook_sync is not answering");
    await page.click("#confirm-cancel");
    await until(() => inFront(offline), 2000, "the message in the book's window again");
    await startHub();
    await offline.waitFor({ state: "hidden", timeout: 15000 });
    await page.waitForFunction((v) => document.querySelector("#f-policy").value === v, policy);
    assert.equal(await page.inputValue("#f-title"), "The Lighthouse Keeper's Daughter", "the words are still there to be saved");
    await page.click("#detail-close");
    await confirm("Close without saving");
    // The settings say it too, and blame no field for it.
    await page.click("#open-settings");
    await stopHub();
    await offline.waitFor({ timeout: 15000 });
    assert.ok(await inFront(offline), "the settings hide that ebook_sync is not answering");
    await page.click("#settings button[type=submit]");
    await waitText("#set-error", "ebook_sync is not answering.");
    assert.equal(await page.locator("#settings [aria-invalid]").count(), 0);
    await page.click("#settings-cancel");
    await until(() => inFront(offline), 2000, "the message on the page again");
    await startHub();
    await offline.waitFor({ state: "hidden", timeout: 15000 });
    expectNetErrors = false;
    assert.equal(await leavingAsks(), false, "what failed is not under way any more");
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
    assert.equal(await page.locator("#usb .vol .note").count(), 0, "a warning about the first pairing");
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

  it("put no barriers in the way (WCAG 2.2, A and AA)", () => {
    assert.deepEqual(barriers, []);
  });
});
