"use strict";
// End-to-end tests of ebook_sync online ("ebsync host"): the app behind its
// password, a Kobo paired from the browser, and kobosim syncing through the
// server's public address. The browser's private file system stands in for
// the Kobo's USB drive: the folder picker returns a folder there that holds
// a copy of a fake Kobo's files.
//
// Everything goes through a proxy, as on a server that others can reach.
//
// Run from the repository root (needs Go and Playwright):
//   node --test e2e/online.test.js
// Screenshots go to $E2E_SCREENSHOTS/online (default: a temporary folder).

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
const { chromium, devices } = require("playwright");
const { accessible, barriers } = require("./accessible.js");

const ROOT = path.resolve(__dirname, "..");
const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "ebsync-online-"));
const OUT = path.join(process.env.E2E_SCREENSHOTS || path.join(tmp, "screenshots"), "online");
const exe = (n) => path.join(tmp, process.platform === "win32" ? `${n}.exe` : n);
const dirs = { data: path.join(tmp, "data"), books: path.join(tmp, "books"), vol: path.join(tmp, "KOBOeReader") };
const PASSWORD = "correct horse battery staple";
const KOBO_FILES = [".kobo/version", ".kobo/KoboReader.sqlite", ".kobo/Kobo/Kobo eReader.conf"];
let origin = "";
let hub = null;
let hubOut = "";
let hubPort = 0;
let store = null;
let proxy = null;
let away = false; // the server is stopped, and the proxy says so
let browser = null;
let context = null;
let page = null;
let stockConf = "";
const problems = [];
// Answers that are meant to fail: the sign-in page before signing in, and a
// wrong password.
const allowedFailures = ["401 GET /", "401 POST /signin"];
let signedOut = false;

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

// startStore runs a stand-in for the Kobo store with no store books.
function startStore() {
  store = http.createServer((req, res) => {
    let reply = {};
    if (req.url.startsWith("/v1/initialization")) {
      reply = { Resources: { image_host: "//cdn.kobo.com/book-images/", library_sync: "https://storeapi.kobo.com/v1/library/sync" } };
    } else if (req.url.startsWith("/v1/library/sync")) {
      reply = [];
    }
    const body = Buffer.from(JSON.stringify(reply));
    res.writeHead(200, { "Content-Type": "application/json", "Content-Length": body.length });
    res.end(body);
  });
  return new Promise((resolve) => store.listen(0, "127.0.0.1", () => resolve(store.address().port)));
}

// startProxy runs a stand-in for the proxy in front of a server. It passes
// everything on to the hub, and has its own words for a hub that is away.
function startProxy(port) {
  proxy = http.createServer((req, res) => {
    const on = http.request({ host: "127.0.0.1", port: hubPort, method: req.method, path: req.url, headers: req.headers, agent: false }, (r) => {
      res.writeHead(r.statusCode, r.headers);
      r.on("error", () => res.destroy());
      r.pipe(res);
    });
    on.on("error", () => {
      if (res.headersSent) return res.destroy();
      res.writeHead(502, { "Content-Type": "text/html" });
      res.end("<html><h1>502 Bad Gateway</h1></html>");
    });
    res.on("close", () => on.destroy());
    req.pipe(on);
  });
  return new Promise((resolve) => proxy.listen(port, "127.0.0.1", resolve));
}

async function startHub() {
  hubOut = "";
  hub = spawn(exe("ebsync"), ["--data", dirs.data, "host"], {
    env: { ...process.env, EBSYNC_PUBLIC_URL: origin, EBSYNC_PASSWORD: PASSWORD, PORT: String(hubPort) },
  });
  hub.stdout.on("data", (b) => { hubOut += b; });
  hub.stderr.on("data", (b) => { hubOut += b; });
  await until(() => /is running online/.test(hubOut), 15000, "the server to start");
}

const hubRuns = () => hub && hub.exitCode === null && hub.signalCode === null;

async function stopHub() {
  if (!hubRuns()) return;
  const exited = new Promise((r) => hub.once("exit", r));
  hub.kill("SIGINT");
  await exited;
}

// kobo runs kobosim on the fake Kobo, whose settings file is a copy of the
// one the browser wrote.
async function kobo(...args) {
  const { stdout } = await execFileP(exe("kobosim"), ["-volume", dirs.vol, ...args], { encoding: "utf8" });
  return stdout;
}

async function shot(name, p, opts) {
  fs.mkdirSync(OUT, { recursive: true });
  await (p || page).waitForTimeout(250);
  await (p || page).screenshot({ path: path.join(OUT, `${name}.png`), ...(opts || {}) });
}

// plugIn copies the fake Kobo's files into the browser's file system.
async function plugIn() {
  const files = Object.fromEntries(KOBO_FILES.map((rel) => [rel, fs.readFileSync(path.join(dirs.vol, rel)).toString("base64")]));
  await page.evaluate(async (files) => {
    const root = await navigator.storage.getDirectory();
    const vol = await root.getDirectoryHandle("KOBOeReader", { create: true });
    for (const [rel, b64] of Object.entries(files)) {
      const parts = rel.split("/");
      let dir = vol;
      for (const p of parts.slice(0, -1)) dir = await dir.getDirectoryHandle(p, { create: true });
      const w = await (await dir.getFileHandle(parts.at(-1), { create: true })).createWritable();
      await w.write(Uint8Array.from(atob(b64), (c) => c.charCodeAt(0)));
      await w.close();
    }
  }, files);
}

// writesAsked tells, for each write to the Kobo since it was last called, whether
// the browser would have asked before the page was left in that moment.
const writesAsked = () => page.evaluate(() => window.asked.splice(0));

// koboFiles lists the Kobo's settings folder in the browser's file system.
function koboFiles() {
  return page.evaluate(async () => {
    const root = await navigator.storage.getDirectory();
    const dir = await (await (await root.getDirectoryHandle("KOBOeReader")).getDirectoryHandle(".kobo")).getDirectoryHandle("Kobo");
    const out = {};
    for await (const [name, h] of dir.entries()) out[name] = await (await h.getFile()).text();
    return out;
  });
}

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

// share does what Android does when a book is shared with the installed
// app: it posts the file to the share target's address, /share, as a form.
async function share(p, file) {
  const b64 = fs.readFileSync(path.join(dirs.books, file)).toString("base64");
  await p.evaluate(([name, b64]) => {
    const dt = new DataTransfer();
    dt.items.add(new File([Uint8Array.from(atob(b64), (c) => c.charCodeAt(0))], name, { type: "application/epub+zip" }));
    const input = Object.assign(document.createElement("input"), { type: "file", name: "books" });
    input.files = dt.files;
    const form = Object.assign(document.createElement("form"), { method: "post", action: "/share", enctype: "multipart/form-data" });
    form.append(input);
    document.body.append(form);
    form.submit();
  }, [file, b64]);
}

// signIn signs in on a page that shows the sign-in page.
async function signIn(p) {
  await p.locator("#password").waitFor();
  await p.fill("#password", PASSWORD);
  await p.click("button[type=submit]");
  await p.locator("#library").waitFor();
}

// chooseKobo picks the Kobo in the folder picker, and waits for what the
// app reads on it.
async function chooseKobo(status) {
  await page.click("text=Choose my Kobo…");
  await page.locator(".vol .pill", { hasText: status }).waitFor();
}

before(async () => {
  const port = await freePort();
  hubPort = await freePort();
  origin = `http://127.0.0.1:${port}`;
  await startProxy(port);
  const storePort = await startStore();
  for (const [name, pkg] of [["ebsync", "./cmd/ebsync"], ["kobosim", "./internal/kobosim/cmd/kobosim"], ["mkfixtures", "./internal/testbooks/cmd/mkfixtures"]]) {
    execFileSync("go", ["build", "-ldflags", "-X main.version=e2e", "-o", exe(name), pkg], { cwd: ROOT, stdio: "inherit" });
  }
  execFileSync(exe("mkfixtures"), ["-books", dirs.books, "-volume", dirs.vol]);
  stockConf = fs.readFileSync(path.join(dirs.vol, ".kobo", "Kobo", "Kobo eReader.conf"), "utf8");
  fs.mkdirSync(dirs.data, { recursive: true });
  fs.writeFileSync(path.join(dirs.data, "config.json"), JSON.stringify({
    upstream: `http://127.0.0.1:${storePort}`, new_book_cap: 5, welcome_book: true, social_enabled: true,
  }));
  await startHub();

  browser = await chromium.launch();
  context = await browser.newContext({ viewport: { width: 1200, height: 860 }, deviceScaleFactor: 2 });
  // The folder picker returns the fake Kobo in the browser's file system. Each
  // write to it notes whether the browser would ask before the page is left then.
  await context.addInitScript(() => {
    window.showDirectoryPicker = async () => (await navigator.storage.getDirectory()).getDirectoryHandle("KOBOeReader");
    window.asked = [];
    const files = window.FileSystemFileHandle?.prototype, open = files?.createWritable;
    if (open) files.createWritable = function (...args) {
      const e = new Event("beforeunload", { cancelable: true });
      window.dispatchEvent(e);
      window.asked.push(e.defaultPrevented);
      return open.apply(this, args);
    };
  });
  page = await context.newPage();
  page.setDefaultTimeout(15000);
  page.on("console", (m) => {
    if (m.type() !== "error" && m.type() !== "warning") return;
    if (/Failed to load resource/.test(m.text())) return; // checked below, with their URLs
    problems.push(`${m.type()}: ${m.text()}`);
  });
  page.on("pageerror", (e) => problems.push(`pageerror: ${e.message}`));
  page.on("response", (r) => {
    if (r.status() < 400 || (signedOut && r.status() === 401) || (away && r.status() === 502)) return;
    const key = `${r.status()} ${r.request().method()} ${new URL(r.url()).pathname}`;
    const i = allowedFailures.indexOf(key);
    if (i >= 0) allowedFailures.splice(i, 1); // each one expected once
    else problems.push(`HTTP ${key}`);
  });
});

after(async () => {
  if (browser) await browser.close();
  await stopHub();
  if (proxy) proxy.close();
  if (store) store.close();
  if (process.env.E2E_KEEP) console.log("kept", tmp);
  else fs.rmSync(tmp, { recursive: true, force: true, maxRetries: 3 });
});

// A test that failed may have left the server stopped, or a window open: the
// next one starts afresh.
beforeEach(async () => {
  if (!hubRuns()) await startHub();
  away = false;
  await page.unrouteAll({ behavior: "wait" });
  await page.evaluate(() => { for (const d of document.querySelectorAll("dialog[open]")) d.close(); });
});

describe("ebook_sync online", () => {
  it("asks for the password", async () => {
    const r = await page.goto(`${origin}/`);
    assert.equal(r.status(), 401);
    await page.locator("#password").waitFor();
    await shot("01-sign-in");
    await accessible(page, "sign-in");
    await page.fill("#password", "not the password");
    await page.click("button[type=submit]");
    assert.equal(await page.textContent(".error-text"), "That is not the password.");
    // The field has the focus and says what is wrong.
    assert.deepEqual(await page.$eval("#password", (n) => [n === document.activeElement, n.getAttribute("aria-invalid"), document.getElementById(n.getAttribute("aria-describedby"))?.textContent]),
      [true, "true", "That is not the password."]);
    await shot("01-wrong-password");
    await accessible(page, "wrong password");
    await page.fill("#password", PASSWORD);
    await page.click("button[type=submit]");
    await page.locator("#setup").waitFor();
    await accessible(page, "first run");
    assert.match(await page.textContent("#device-chip"), /No Kobo paired yet/);
    assert.equal(await page.isVisible("#sign-out"), true);
    assert.equal(await page.isVisible("#empty-open"), false, "no Kobo folder to open online");
    assert.match(await page.textContent(".connect-text"), /syncs with your ebook_sync server/);
  });

  it("pairs a Kobo from the browser", async () => {
    await plugIn();
    await chooseKobo("Syncs with the Kobo store");
    const vol = page.locator(".vol");
    assert.match(await vol.textContent(), /Kobo Libra 2/);
    assert.match(await vol.locator(".note.warn").innerText(), /^ebook_sync has not been tried on a real Kobo yet/);
    await shot("02-found", page, { fullPage: true });
    await accessible(page, "a Kobo to pair");
    await writesAsked();
    await vol.locator("text=Pair this Kobo").click();
    await page.locator(".success", { hasText: "Paired" }).waitFor({ timeout: 15000 });
    assert.deepEqual(await writesAsked(), [true, true], "the browser asks before the page is left while it writes to the Kobo");
    await page.locator("#step-connect.done").waitFor();

    const after = await koboFiles();
    const conf = after["Kobo eReader.conf"];
    const endpoint = new RegExp(`^api_endpoint=${origin.replaceAll(".", "\\.")}/kobo/[A-Za-z0-9_-]{43}$`, "m");
    assert.match(conf, endpoint);
    const line = /^api_endpoint=.*$/m;
    assert.equal(conf.replace(line, ""), stockConf.replace(line, ""), "pairing changed only the api_endpoint line");
    const backups = Object.keys(after).filter((n) => /^Kobo eReader\.conf\.ebsync-\d{8}T\d{6}Z$/.test(n));
    assert.equal(backups.length, 1, `one backup on the Kobo: ${Object.keys(after)}`);
    assert.equal(after[backups[0]], stockConf, "the backup is the file as it was");
    await page.click(".success .explain summary");
    assert.match(await page.textContent(".success .explain"), /on the server, in its data folder/);
    await shot("02-paired", page, { fullPage: true });
    await accessible(page, "paired");

    // The Kobo is ejected with the settings the browser wrote.
    fs.writeFileSync(path.join(dirs.vol, ".kobo", "Kobo", "Kobo eReader.conf"), conf);
  });

  it("syncs the Kobo through the public address", async () => {
    assert.match(await kobo("sync"), /downloaded 1/);
    await page.locator("#device-chip", { hasText: "Last Sync" }).waitFor({ timeout: 10000 });
    await page.locator("#books .card", { hasText: "Welcome to ebook_sync" }).locator("text=On Kobo").waitFor({ timeout: 10000 });
    assert.equal(await page.isVisible("#setup"), false, "setup is done");
  });

  it("adds a book in the browser that reaches the Kobo at its next Sync", async () => {
    await page.setInputFiles("#file-input", path.join(dirs.books, "Winter Orchard.epub"));
    await page.locator("#books .card", { hasText: "Winter Orchard" }).waitFor({ timeout: 15000 });
    assert.match(await kobo("sync"), /downloaded 1/);
    await page.locator("#books .card", { hasText: "Winter Orchard" }).locator("text=On Kobo").waitFor({ timeout: 10000 });
    await shot("03-synced", page, { fullPage: true });
    await accessible(page, "library");
  });

  it("can be installed as an app that takes shared books", async () => {
    // Chrome's own check needs a full Chrome with a profile: the headless
    // shell, and private windows, never offer to install.
    const ctx = await chromium.launchPersistentContext(path.join(tmp, "profile"), { channel: "chromium" });
    try {
      const p = ctx.pages()[0] || (await ctx.newPage());
      await p.goto(`${origin}/`);
      await signIn(p);
      await p.evaluate(() => navigator.serviceWorker.ready);
      const cdp = await ctx.newCDPSession(p);
      const manifest = await cdp.send("Page.getAppManifest");
      assert.deepEqual(manifest.errors, [], "the manifest has no errors");
      assert.equal(manifest.url, `${origin}/manifest.webmanifest`);
      assert.equal(JSON.parse(manifest.data).share_target.action, "/share");
      const { installabilityErrors } = await cdp.send("Page.getInstallabilityErrors");
      assert.deepEqual(installabilityErrors, [], "Chrome can install the app");
      // The app on a phone: Settings says how to install it.
      await p.click("#open-settings");
      assert.match(await p.textContent("#phone-app"), /Install app/);
    } finally {
      await ctx.close();
    }
  });

  it("adds books shared from other apps, and they reach the Kobo", async () => {
    await page.evaluate(() => navigator.serviceWorker.ready);
    await share(page, "Salt and Iron.epub");
    await page.locator("#books .card", { hasText: "Salt and Iron" }).waitFor({ timeout: 15000 });
    assert.equal(page.url(), `${origin}/`, "the app's address is clean again");
    assert.equal(await page.evaluate(async () => (await (await caches.open("ebsync-share")).keys()).length), 0, "the shared file left the cache");
    assert.match(await kobo("sync"), /downloaded 1/);
    await page.locator("#books .card", { hasText: "Salt and Iron" }).locator("text=On Kobo").waitFor({ timeout: 10000 });
  });

  it("asks to share again when the service worker did not take the book", async () => {
    const ctx = await browser.newContext({ serviceWorkers: "block" });
    const p = await ctx.newPage();
    const errors = [];
    p.on("pageerror", (e) => errors.push(e.message));
    await p.goto(`${origin}/`);
    await signIn(p);
    await share(p, "The Lighthouse Keeper.epub");
    await p.locator(".toast", { hasText: "did not reach ebook_sync. Share it again." }).waitFor({ timeout: 15000 });
    assert.equal(p.url(), `${origin}/`);
    const s = await (await p.request.get(`${origin}/api/state`)).json();
    assert.equal(s.books.some((b) => b.title === "The Lighthouse Keeper"), false, "the server did not add what reached it");
    assert.deepEqual(errors, []);
    await ctx.close();
  });

  it("adds a book shared while signed out once signed in", async () => {
    const ctx = await browser.newContext();
    const p = await ctx.newPage();
    const errors = [];
    p.on("pageerror", (e) => errors.push(e.message));
    await p.goto(`${origin}/`);
    await signIn(p);
    await p.evaluate(() => navigator.serviceWorker.ready);
    await ctx.clearCookies();
    await share(p, "A Field Guide to Small Rivers.epub");
    await signIn(p);
    await p.locator("#books .card", { hasText: "A Field Guide to Small Rivers" }).waitFor({ timeout: 15000 });
    assert.deepEqual(errors, []);
    await ctx.close();
  });

  it("checks that a Kobo can sync through the public address", async () => {
    // The first check runs soon after the server starts.
    await until(async () => {
      const s = await (await page.request.get(`${origin}/api/state`)).json();
      return s.online && s.online.check;
    }, 15000, "the address check");
    await page.click("#open-settings");
    await page.locator("#settings[open]").waitFor();
    const info = await page.textContent("#settings-info");
    assert.match(info, /Kobo check\s*passed/);
    assert.match(info, /This address is not https/);
    assert.equal(await page.isVisible("#set-folder"), false, "no Kobo folder online");
    await shot("04-settings");
    await accessible(page, "settings");
    await page.keyboard.press("Escape");
    await page.locator("#settings").waitFor({ state: "hidden" });
    assert.equal(await page.locator("#banners .banner").count(), 0, "no warning when the check passed");
    assert.match(await page.evaluate(() => { const real = state; state = { ...real, disk_left_mb: 5 }; renderBanners(); const text = document.querySelector("#banners").innerText; state = real; renderBanners(); return text; }),
      /^The disk with your library is almost full/, "the disk of a server can be full too");
  });

  it("can be left while it only looks something up", async () => {
    const asked = [];
    const looks = /\/api\/(online\/check|kobo\/inspect)$/;
    await page.route(looks, async (r) => {
      asked.push(await page.evaluate(() => atStake()));
      await r.continue();
    });
    await page.evaluate(() => checkAddress());
    await page.locator(".toast", { hasText: "The check passed" }).waitFor();
    await page.click("text=Re-pair or unpair over USB");
    await chooseKobo("Paired with this server");
    await page.unroute(looks);
    assert.deepEqual(asked, [false, false], "the browser asks before the page is left");
  });

  it("says when the server is away, and comes back by itself", async () => {
    away = true;
    const offline = page.locator("#offline");
    await stopHub();
    await offline.waitFor({ timeout: 15000 });
    assert.match(await offline.innerText(), /The ebook_sync server is not answering/);
    await page.setInputFiles("#file-input", path.join(dirs.books, "The Lighthouse Keeper.epub"));
    await page.locator("#upload-list .up.bad", { hasText: "ebook_sync is not answering." }).waitFor();
    await page.locator("#books .card", { hasText: "Winter Orchard" }).click();
    await page.locator(".toast", { hasText: "That did not work: ebook_sync is not answering." }).waitFor();
    await shot("07-away");
    await page.locator(".toast", { hasText: "That did not work" }).waitFor({ state: "detached" });
    await page.click("#sign-out");
    await page.locator(".toast", { hasText: "That did not work: ebook_sync is not answering." }).waitFor();
    assert.equal(await page.locator("#books .card").count(), 4, "signing out did not work, and the page does not look as if it had");
    await startHub();
    await offline.waitFor({ state: "hidden", timeout: 15000 });
    away = false;
    // What changes elsewhere from now on is shown without waiting for the
    // look that this page takes every minute.
    const b = (await (await page.request.get(`${origin}/api/state`)).json()).books.find((x) => x.title === "Winter Orchard");
    await page.waitForTimeout(1500); // the looks at the return are over
    const r = await page.request.post(`${origin}/api/books/${b.id}/metadata`, { headers: { "X-EBS": "1" }, data: { series: "Seasons", series_index: 2 } });
    assert.ok(r.ok(), await r.text());
    await page.locator("#books .card .series", { hasText: "Seasons #2" }).waitFor({ timeout: 5000 });
    await page.click("#uploads-close");
  });

  it("names what a proxy in front of the server refuses", async () => {
    const refused = page.locator("#upload-list .up.bad .up-msg");
    const answer = (status) => once("**/api/books", { status, contentType: "text/html", body: "<html>no</html>" });
    const add = () => page.setInputFiles("#file-input", path.join(dirs.books, "The Lighthouse Keeper.epub"));
    allowedFailures.push("413 POST /api/books", "403 POST /api/books");
    await answer(413);
    await add();
    await refused.filter({ hasText: "The proxy in front of ebook_sync does not let files of this size through." }).waitFor();
    await answer(403);
    await add();
    await refused.filter({ hasText: "A proxy in front of ebook_sync answered in its place: 403 Forbidden." }).waitFor();
    // Not a page of somebody else's either: a proxy may ask to sign in to it.
    await answer(200);
    await add();
    await refused.filter({ hasText: "ebook_sync is not answering." }).waitFor();
    await page.locator("#offline").waitFor({ state: "hidden", timeout: 10000 });
    await page.click("#uploads-close");
  });

  it("keeps what was typed when the session is over", async () => {
    const asked = [];
    const answer = (d) => { asked.push(d.type()); d.dismiss(); };
    page.on("dialog", answer);
    await page.locator("#books .card", { hasText: "Winter Orchard" }).click();
    await page.locator("#detail[open]").waitFor();
    await page.fill("#f-series", "Orchards");
    signedOut = true;
    const r = await context.request.post(`${origin}/api/signout`, { headers: { "X-EBS": "1" } }); // in another tab
    assert.ok(r.ok(), await r.text());
    for (let i = 0; i < 3; i++) await page.evaluate(() => refresh());
    const said = page.locator(".toast.error", { hasText: "You are signed out. Sign in in another tab to go on here." });
    await said.waitFor();
    assert.equal(await said.count(), 1);
    await page.click("text=Save details");
    await page.locator("#f-error", { hasText: "You are signed out." }).waitFor();
    assert.deepEqual(asked, [], "the browser asks whether to leave the page");
    const [tab] = await Promise.all([context.waitForEvent("page"), said.locator("button", { hasText: "Sign in" }).click()]);
    await signIn(tab);
    await tab.close();
    signedOut = false;
    await page.click("text=Save details");
    await page.locator("#detail-head", { hasText: "Orchards #2" }).waitFor();
    await page.click("#detail-close");
    page.off("dialog", answer);
  });

  it("keeps the words that could not be saved when the session was over", async () => {
    const title = "Winter Orchard";
    let go = null;
    const waits = new Promise((sent) => page.route("**/metadata", async (r) => {
      await new Promise((f) => { go = f; sent(); });
      await r.continue();
    }));
    await page.locator("#books .card", { hasText: title }).click();
    await page.locator("#detail[open]").waitFor();
    await page.fill("#f-series", "Gardens");
    signedOut = true;
    await context.request.post(`${origin}/api/signout`, { headers: { "X-EBS": "1" } }); // in another tab
    await page.click("text=Save details");
    await waits;
    await page.click("#detail-close");
    await page.locator("#detail").waitFor({ state: "hidden" });
    // The page looks at the server while the words are on their way, and after.
    await page.evaluate(() => refresh());
    go();
    const failure = page.locator(".toast.error", { hasText: `The changes to “${title}” were not saved.` });
    await failure.waitFor();
    await page.unrouteAll({ behavior: "wait" });
    for (let i = 0; i < 3; i++) await page.evaluate(() => refresh());
    // Nothing can be edited yet, and the words stay in the message.
    await failure.locator("button", { hasText: "Edit again" }).click();
    await page.evaluate(() => refresh());
    await failure.waitFor();
    const [tab] = await Promise.all([context.waitForEvent("page"), page.locator(".toast.error button", { hasText: "Sign in" }).click()]);
    await signIn(tab);
    await tab.close();
    signedOut = false;
    await failure.locator("button", { hasText: "Edit again" }).click();
    await page.locator("#detail[open]").waitFor();
    assert.equal(await page.inputValue("#f-series"), "Gardens");
    await page.click("text=Save details");
    await page.locator("#detail-head", { hasText: "Gardens #2" }).waitFor();
    await page.click("#detail-close");
  });

  it("tells when the server took no note of an unpairing", async () => {
    allowedFailures.push("507 POST /api/kobo/unpair", "507 POST /api/kobo/unpair/done");
    await once("**/api/kobo/unpair", { status: 507, json: { error: "The disk is full." } });
    await once("**/api/kobo/unpair/done", { status: 507, json: { error: "The disk is full." } });
    await page.click("text=Re-pair or unpair over USB");
    await chooseKobo("Paired with this server");
    await page.locator(".vol").locator("text=Unpair").click();
    await page.click("#confirm-ok");
    await page.locator(".vol", { hasText: "The disk is full." }).waitFor();
    assert.equal(await page.evaluate(() => atStake()), false, "what failed is not under way any more");
    await page.locator(".vol").locator("text=Unpair").click();
    await page.click("#confirm-ok");
    await page.locator(".success", { hasText: "Unpaired" }).waitFor();
    assert.equal((await koboFiles())["Kobo eReader.conf"], stockConf, "the Kobo itself is unpaired");
    assert.match(await page.locator(".success .note.warn").innerText(), /the server did not take note of it\. Use “Forget this Kobo”/);
    assert.equal(await page.locator("#devices .device").count(), 1);
    await chooseKobo("Syncs with the Kobo store");
    await page.locator(".vol").locator("text=Pair this Kobo").click();
    await page.locator(".success", { hasText: "Paired" }).waitFor();
  });

  it("unpairs the Kobo from the browser", async () => {
    await page.reload();
    await page.click("text=Re-pair or unpair over USB");
    await chooseKobo("Paired with this server");
    assert.equal(await page.locator(".vol .note").count(), 0, "a warning about the first pairing");
    await page.locator(".vol").locator("text=Unpair").click();
    await page.click("#confirm-ok");
    await page.locator(".success", { hasText: "Unpaired" }).waitFor({ timeout: 15000 });
    const asked = await writesAsked();
    assert.ok(asked.length > 1 && asked.every(Boolean), `the browser asks while it writes to the Kobo: ${asked}`);
    const files = await koboFiles();
    assert.equal(files["Kobo eReader.conf"], stockConf, "unpairing put the settings file back as it was");
    const names = Object.keys(files);
    assert.ok(names.some((n) => /\.ebsync-used-\d{8}T\d{6}Z$/.test(n)), `the used backup: ${names}`);
    assert.ok(names.some((n) => /\.ebsync-unpair-\d{8}T\d{6}Z$/.test(n)), `the copy of the paired file: ${names}`);
    await page.locator("#device-chip", { hasText: "No Kobo paired yet" }).waitFor();
    await shot("05-unpaired", page, { fullPage: true });
  });

  it("gives each Kobo that is set up by hand a line of its own", async () => {
    await page.click("text=Change the setting by hand instead");
    const shown = page.locator(".manual-out .ins");
    const line = async () => (await shown.textContent()).replace("New line: ", "");
    await page.click("text=Show the line to type in");
    await shown.waitFor();
    const first = await line();
    assert.match(first, /^api_endpoint=http.*\/kobo\/[A-Za-z0-9_-]{43}$/);
    const text = await page.locator(".manual-out").innerText();
    assert.match(text, /do not type it into another Kobo/);
    assert.match(text, /change the line back to api_endpoint=https:\/\/storeapi\.kobo\.com\. If the Kobo synced with another server before/);
    await accessible(page, "a line to type in");
    await page.click("text=Show a line for another Kobo");
    await until(async () => (await line()) !== first, 5000, "another line");

    // The person types the second one into a Kobo that is new here, and it
    // syncs. Its serial number is not known.
    const file = (...rel) => path.join(dirs.vol, ".kobo", ...rel);
    fs.writeFileSync(file("version"), fs.readFileSync(file("version"), "utf8").replace(/^\w+/, "N418000000043"));
    fs.writeFileSync(file("Kobo", "Kobo eReader.conf"), stockConf.replace(/^api_endpoint=.*$/m, await line()));
    await kobo("-state", path.join(tmp, "second.json"), "sync");
    await page.locator("#device-chip", { hasText: "Last Sync" }).waitFor();
    // The browser finds that line in the Kobo's settings, and can end it.
    await plugIn();
    await page.click("text=Re-pair or unpair over USB");
    await chooseKobo("Paired with this server");
    await page.locator(".vol").locator("text=Unpair").click();
    await page.click("#confirm-ok");
    await page.locator(".success", { hasText: "Unpaired" }).waitFor();
    await page.locator("#device-chip", { hasText: "No Kobo paired yet" }).waitFor();
    assert.equal((await koboFiles())["Kobo eReader.conf"], stockConf);
  });

  it("says when it cannot tell which of two Kobos it unpaired", async () => {
    await page.reload();
    await page.click("text=Change the setting by hand instead");
    await page.click("text=Show the line to type in");
    const line = (await page.locator(".manual-out .ins").textContent()).replace("New line: ", "");
    fs.writeFileSync(path.join(dirs.vol, ".kobo", "Kobo", "Kobo eReader.conf"), stockConf.replace(/^api_endpoint=.*$/m, line));
    await kobo("-state", path.join(tmp, "third.json"), "sync");
    const another = await fetch(line.replace("api_endpoint=", "") + "/v1/initialization", { headers: { "X-Kobo-DeviceId": "another" } });
    assert.equal(another.status, 403, "a second Kobo with the same line");
    await plugIn();
    await page.locator("#device-chip", { hasText: "Last Sync" }).waitFor();
    await page.click("text=Re-pair or unpair over USB");
    await chooseKobo("Paired with this server");
    await page.locator(".vol").locator("text=Unpair").click();
    await page.click("#confirm-ok");
    await page.locator(".success", { hasText: "Unpaired" }).waitFor();
    assert.match(await page.locator(".success .note.warn").innerText(), /Two Kobos had this line .* “Forget this Kobo”/);
    await page.click("text=Forget this Kobo");
    await page.click("#confirm-ok");
    await page.locator("#device-chip", { hasText: "No Kobo paired yet" }).waitFor();
  });

  it("works on a phone", async () => {
    const phone = await browser.newContext({ ...devices["Pixel 7"] });
    const p = await phone.newPage();
    const errors = [];
    p.on("pageerror", (e) => errors.push(e.message));
    await p.goto(`${origin}/`);
    await p.fill("#password", PASSWORD);
    await p.click("button[type=submit]");
    await p.locator("#books .card", { hasText: "Winter Orchard" }).waitFor();
    assert.equal(await p.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), true, "no sideways scrolling");
    await shot("06-phone", p, { fullPage: true });
    await accessible(p, "phone");
    assert.deepEqual(errors, []);
    await phone.close();
  });

  it("logged no errors in the page", () => {
    assert.deepEqual(problems, []);
    assert.deepEqual(allowedFailures, [], "an expected failure did not happen");
    assert.doesNotMatch(hubOut, /level=ERROR/);
  });

  it("put no barriers in the way (WCAG 2.2, A and AA)", () => {
    assert.deepEqual(barriers, []);
  });

  it("signs out", async () => {
    signedOut = true;
    await page.click("#sign-out");
    await page.locator("#password").waitFor();
    assert.equal((await page.request.get(`${origin}/api/state`)).status(), 401);
  });
});
