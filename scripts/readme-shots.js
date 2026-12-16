"use strict";
// Takes the screenshots that the README shows, into docs/images/. Like the
// browser tests in e2e/, it runs the real app with sample books, pairs a fake
// Kobo through it, and has kobosim play the Kobo. Run it from the repository
// root after changing how the app looks:
//   node scripts/readme-shots.js
// It needs Go, and Playwright as the tests do (cd e2e && npm ci).

const { execFile, execFileSync, spawn } = require("node:child_process");
const { promisify } = require("node:util");
const execFileP = promisify(execFile);
const fs = require("node:fs");
const http = require("node:http");
const net = require("node:net");
const os = require("node:os");
const path = require("node:path");
const { chromium, devices } = require(require.resolve("playwright", { paths: [path.join(__dirname, "..", "e2e"), __dirname] }));

const ROOT = path.resolve(__dirname, "..");
const OUT = path.join(ROOT, "docs", "images");
const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "ebsync-shots-"));
const exe = (n) => path.join(tmp, process.platform === "win32" ? `${n}.exe` : n);
const books = path.join(tmp, "books");
const LAN = "192.168.1.20"; // the address the app offers the Kobo
const PASSWORD = "correct horse battery staple";
const WIDTH = 1040; // narrow enough that the README shows the text at a readable size
const procs = [];
const servers = [];

function listen(port) {
  return new Promise((resolve, reject) => {
    const s = net.createServer();
    s.once("error", reject);
    s.listen(port, "127.0.0.1", () => {
      const p = s.address().port;
      s.close(() => resolve(p));
    });
  });
}

// freePort returns want when it is free, so that pictures show the app's
// usual port, and another free port when it is not.
const freePort = (want) => listen(want || 0).catch(() => listen(0));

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
  const s = http.createServer((req, res) => {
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
  servers.push(s);
  return new Promise((resolve) => s.listen(0, "127.0.0.1", () => resolve(s.address().port)));
}

// startApp runs ebsync and resolves to the match of ready in what it prints.
async function startApp(args, env, ready) {
  const p = spawn(exe("ebsync"), args, { env: { ...process.env, ...env } });
  let out = "";
  p.stdout.on("data", (b) => { out += b; });
  p.stderr.on("data", (b) => { out += b; });
  procs.push(p);
  return until(() => ready.exec(out), 15000, `ebsync ${args.join(" ")} to start:\n${out}`);
}

// shot saves the part of the page that holds el, with pad pixels of the
// page around it. The page must show all of el without scrolling.
async function shot(page, name, el, pad) {
  await page.waitForTimeout(300); // let transitions finish
  const b = await el.boundingBox();
  const x = Math.max(0, b.x - pad);
  const y = Math.max(0, b.y - pad);
  const right = Math.min(page.viewportSize().width, b.x + b.width + pad);
  await page.screenshot({ path: path.join(OUT, `${name}.png`), clip: { x, y, width: right - x, height: b.y + b.height + pad - y } });
  console.log("wrote", path.join("docs", "images", `${name}.png`));
}

const okUploads = (page) => page.locator("#upload-list .up.ok").count();
const onKobo = (page) => page.locator("#books .pill.ok").count();

// localApp is the app as the Windows download runs it: setup, pairing over
// USB, and the library once books have reached the Kobo.
async function localApp(browser) {
  const dirs = { data: path.join(tmp, "data"), kobo: path.join(tmp, "Kobo"), vol: path.join(tmp, "KOBOeReader") };
  execFileSync(exe("mkfixtures"), ["-books", books, "-volume", dirs.vol]);
  const ports = { kobo: await freePort(28765), app: await freePort(28766), store: await startStore() };
  fs.mkdirSync(dirs.data, { recursive: true });
  fs.writeFileSync(path.join(dirs.data, "config.json"), JSON.stringify({
    kobo_folder: dirs.kobo, gateway_port: ports.kobo, ui_port: ports.app,
    upstream: `http://127.0.0.1:${ports.store}`,
    new_book_cap: 5, watch_folder: true, welcome_book: true, social_enabled: true,
  }));
  const [, link] = await startApp(["--data", dirs.data], { EBSYNC_ADDRESS: LAN, EBSYNC_NO_BROWSER: "1" }, /App:\s+(http\S+)/);
  const kobo = (...args) => execFileP(exe("kobosim"), ["-volume", dirs.vol, "-host", `127.0.0.1:${ports.kobo}`, ...args]);

  const page = await browser.newPage({ viewport: { width: WIDTH, height: 1800 }, deviceScaleFactor: 2 });
  await page.goto(link);
  await page.locator("#setup").waitFor();
  await shot(page, "setup", page.locator("#setup"), 24);

  // Find my Kobo, with the Kobo's location typed in: this computer does not
  // list the fake Kobo as a drive.
  await page.click("text=Find my Kobo");
  await page.locator(".pair-results .note, .pair-results .vol").first().waitFor();
  if (!(await page.$(".manual[open]"))) await page.click(".manual summary");
  await page.fill(".manual input", dirs.vol);
  await page.click("text=Check this location");
  await page.locator(".vol").locator("text=Pair this Kobo").click();
  await page.locator(".success", { hasText: "Paired" }).waitFor();
  await shot(page, "paired", page.locator(".success"), 10);

  // The first Sync brings the welcome book, the next one the books added
  // here and in the Kobo folder. The last book waits for the Sync after.
  await kobo("sync");
  await page.locator("#setup").waitFor({ state: "hidden" });
  await page.setInputFiles("#file-input", ["The Lighthouse Keeper.epub", "Salt and Iron.epub", "Winter Orchard.epub"].map((f) => path.join(books, f)));
  await until(async () => (await okUploads(page)) === 3, 15000, "three uploads");
  const txt = "Notes from the Harbour - Ines Calder.txt";
  fs.copyFileSync(path.join(books, txt), path.join(dirs.kobo, txt));
  await page.locator("#books .card", { hasText: "Notes from the Harbour" }).waitFor({ timeout: 15000 });
  await kobo("sync");
  await until(async () => (await onKobo(page)) === 5, 10000, "five books on the Kobo");
  await page.setInputFiles("#file-input", path.join(books, "A Field Guide to Small Rivers.epub"));
  await page.locator("#books .card", { hasText: "A Field Guide" }).locator(".pill", { hasText: "Arrives at the next Sync" }).waitFor({ timeout: 15000 });
  await page.click("#uploads-close");
  await until(async () => (await page.locator("#toasts .toast").count()) === 0, 10000, "the messages to go");
  await page.waitForTimeout(300);
  const b = await page.locator("#books").boundingBox();
  await page.screenshot({ path: path.join(OUT, "library.png"), clip: { x: 0, y: 0, width: WIDTH, height: b.y + b.height + 18 } });
  console.log("wrote", path.join("docs", "images", "library.png"));
  await page.close();
}

// onlineApp is ebsync on a home server: a Kobo paired from a computer's
// browser, and a book shared to the app from an Android phone.
async function onlineApp(browser) {
  const dirs = { data: path.join(tmp, "online"), vol: path.join(tmp, "KOBOeReader online") };
  execFileSync(exe("mkfixtures"), ["-volume", dirs.vol]);
  const port = await freePort();
  const origin = `http://127.0.0.1:${port}`;
  const store = await startStore();
  fs.mkdirSync(dirs.data, { recursive: true });
  fs.writeFileSync(path.join(dirs.data, "config.json"), JSON.stringify({
    upstream: `http://127.0.0.1:${store}`, new_book_cap: 5, welcome_book: true, social_enabled: true,
  }));
  await startApp(["--data", dirs.data, "host"], { EBSYNC_PUBLIC_URL: origin, EBSYNC_PASSWORD: PASSWORD, PORT: String(port) }, /is running online/);
  const kobo = (...args) => execFileP(exe("kobosim"), ["-volume", dirs.vol, ...args]);
  const signIn = async (p) => {
    await p.goto(`${origin}/`);
    await p.fill("#password", PASSWORD);
    await p.click("button[type=submit]");
    await p.locator("#library").waitFor();
  };

  // The computer's browser pairs the Kobo. Its private file system stands in
  // for the Kobo's drive, as in e2e/online.test.js.
  const desk = await browser.newContext({ viewport: { width: WIDTH, height: 900 } });
  await desk.addInitScript(() => {
    window.showDirectoryPicker = async () => (await navigator.storage.getDirectory()).getDirectoryHandle("KOBOeReader");
  });
  const page = await desk.newPage();
  await signIn(page);
  const rels = [".kobo/version", ".kobo/KoboReader.sqlite", ".kobo/Kobo/Kobo eReader.conf"];
  const files = Object.fromEntries(rels.map((rel) => [rel, fs.readFileSync(path.join(dirs.vol, rel)).toString("base64")]));
  await page.evaluate(async (files) => {
    const vol = await (await navigator.storage.getDirectory()).getDirectoryHandle("KOBOeReader", { create: true });
    for (const [rel, b64] of Object.entries(files)) {
      const parts = rel.split("/");
      let dir = vol;
      for (const p of parts.slice(0, -1)) dir = await dir.getDirectoryHandle(p, { create: true });
      const w = await (await dir.getFileHandle(parts.at(-1), { create: true })).createWritable();
      await w.write(Uint8Array.from(atob(b64), (c) => c.charCodeAt(0)));
      await w.close();
    }
  }, files);
  await page.click("text=Choose my Kobo…");
  await page.locator(".vol").locator("text=Pair this Kobo").click();
  await page.locator(".success", { hasText: "Paired" }).waitFor({ timeout: 15000 });
  const conf = await page.evaluate(async () => {
    const vol = await (await navigator.storage.getDirectory()).getDirectoryHandle("KOBOeReader");
    const dir = await (await vol.getDirectoryHandle(".kobo")).getDirectoryHandle("Kobo");
    return (await (await dir.getFileHandle("Kobo eReader.conf")).getFile()).text();
  });
  fs.writeFileSync(path.join(dirs.vol, ".kobo", "Kobo", "Kobo eReader.conf"), conf);
  await kobo("sync");
  await page.setInputFiles("#file-input", ["The Lighthouse Keeper.epub", "Winter Orchard.epub"].map((f) => path.join(books, f)));
  await until(async () => (await okUploads(page)) === 2, 15000, "two uploads");
  await kobo("sync");
  await until(async () => (await onKobo(page)) === 3, 10000, "three books on the Kobo");
  await desk.close();

  // The phone shares a book with the installed app: Android posts it to
  // /share, where the app's service worker takes it.
  const phone = await browser.newContext({ ...devices["Pixel 7"] });
  const p = await phone.newPage();
  await signIn(p);
  await p.evaluate(() => navigator.serviceWorker.ready);
  const name = "Salt and Iron.epub";
  const b64 = fs.readFileSync(path.join(books, name)).toString("base64");
  await p.evaluate(([name, b64]) => {
    const dt = new DataTransfer();
    dt.items.add(new File([Uint8Array.from(atob(b64), (c) => c.charCodeAt(0))], name, { type: "application/epub+zip" }));
    const input = Object.assign(document.createElement("input"), { type: "file", name: "books" });
    input.files = dt.files;
    const form = Object.assign(document.createElement("form"), { method: "post", action: "/share", enctype: "multipart/form-data" });
    form.append(input);
    document.body.append(form);
    form.submit();
  }, [name, b64]);
  await p.locator("#books .card", { hasText: "Salt and Iron" }).waitFor({ timeout: 15000 });
  await p.locator("#upload-list .up.ok").waitFor();
  await p.waitForTimeout(500);
  // The screen down to the list of books being added, at its foot.
  const t = await p.locator("#uploads").boundingBox();
  const vp = p.viewportSize();
  await p.screenshot({ path: path.join(OUT, "phone.png"), clip: { x: 0, y: 0, width: vp.width, height: Math.min(vp.height, t.y + t.height + 6) } });
  console.log("wrote", path.join("docs", "images", "phone.png"));
  await phone.close();
}

async function main() {
  for (const [name, pkg] of [["ebsync", "./cmd/ebsync"], ["kobosim", "./internal/kobosim/cmd/kobosim"], ["mkfixtures", "./internal/testbooks/cmd/mkfixtures"]]) {
    execFileSync("go", ["build", "-o", exe(name), pkg], { cwd: ROOT, stdio: "inherit" });
  }
  fs.mkdirSync(OUT, { recursive: true });
  const browser = await chromium.launch();
  try {
    await localApp(browser);
    await onlineApp(browser);
  } finally {
    await browser.close();
  }
}

main()
  .catch((e) => {
    console.error(e);
    process.exitCode = 1;
  })
  .finally(async () => {
    for (const p of procs) {
      if (p.exitCode !== null) continue;
      const exited = new Promise((r) => p.once("exit", r));
      p.kill("SIGINT");
      await exited;
    }
    for (const s of servers) s.close();
    fs.rmSync(tmp, { recursive: true, force: true, maxRetries: 3 });
  });
