"use strict";
// Makes the icons of the installable online app, internal/web/static/
// icon-192.png, icon-512.png, icon-maskable-192.png and icon-maskable-512.png,
// from icon.svg, with the browser the end-to-end tests use. Run it from the
// repository root after changing icon.svg:
//   node scripts/app-icons.js
// It needs Playwright, as the tests do (cd e2e && npm ci).

const fs = require("node:fs");
const path = require("node:path");
const { chromium } = require(require.resolve("playwright", { paths: [path.join(__dirname, "..", "e2e"), __dirname] }));

const STATIC = path.join(__dirname, "..", "internal", "web", "static");
const svg = fs.readFileSync(path.join(STATIC, "icon.svg"), "utf8");

// A maskable icon fills its square to the edges: a phone cuts it to its own
// shape (a circle, a rounded square), and keeps at least the circle in the
// middle 80%. The book is drawn smaller, to stay inside that circle.
const maskable = svg.replace(/ rx="[^"]*"/, "").replace("<g ", '<g transform="translate(32 32) scale(.8) translate(-32 -32)" ');
if (maskable === svg || !maskable.includes("scale(.8)")) throw new Error("icon.svg changed: update how this script makes the maskable icon");

(async () => {
  const browser = await chromium.launch();
  const page = await browser.newPage({ deviceScaleFactor: 1 });
  for (const [name, src] of [["icon", svg], ["icon-maskable", maskable]]) {
    for (const size of [192, 512]) {
      await page.setViewportSize({ width: size, height: size });
      const url = `data:image/svg+xml;base64,${Buffer.from(src).toString("base64")}`;
      await page.setContent(`<style>html, body { margin: 0; background: transparent; } img { display: block; }</style><img width="${size}" height="${size}" src="${url}">`);
      await page.locator("img").evaluate((img) => img.decode());
      const out = path.join(STATIC, `${name}-${size}.png`);
      await page.screenshot({ path: out, omitBackground: true, clip: { x: 0, y: 0, width: size, height: size } });
      console.log(path.relative(process.cwd(), out));
    }
  }
  await browser.close();
})().catch((e) => {
  console.error(e);
  process.exit(1);
});
