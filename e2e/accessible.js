"use strict";
// What the browser tests check about accessibility on each page they reach:
//
//   - axe-core's rules for WCAG 2.2, levels A and AA, and its good practices,
//     in light and in dark;
//   - what axe-core does not check: that fields, their hints, icons and the
//     mark of the focus stand out, and that nothing with the focus is hidden
//     behind something else (one round with the Tab key);
//   - that nothing sticks out sideways or is cut in a window 320 pixels wide
//     (as large text or zoom makes it), also with wider text spacing.
//
// It cannot tell how a page sounds in a screen reader: that takes a person.

const axe = require("axe-core").source;

const RULES = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22a", "wcag22aa", "best-practice"];

// barriers is what was found. The last test of a file looks at it, so that one
// fault does not hide the others.
const barriers = [];

async function accessible(page, where) {
  const found = new Set();
  const add = (list, when) => list.forEach((f) => found.add(`${where}${when ? `, ${when}` : ""}: ${f}`));
  // What the hub knows is on the page first: if it came in between, it could
  // push away what has the focus. (The sign-in page has nothing to ask for.)
  await page.evaluate(() => (typeof refresh === "function" ? refresh() : null));
  const before = await page.evaluate(() => (matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light"));
  await page.evaluate(axe);
  await page.evaluate(helpers);
  add(await walk(page));
  for (const colorScheme of ["light", "dark"]) {
    await page.emulateMedia({ colorScheme });
    await settled(page);
    const { violations } = await page.evaluate((tags) => window.axe.run(document, { runOnly: { type: "tag", values: tags } }), RULES);
    add(violations.flatMap((v) => v.nodes.map((n) => `${v.id}: ${n.target.join(" ")}: ${n.failureSummary.replace(/\s+/g, " ")}`)), colorScheme);
    add(await page.evaluate(() => [...window.a11y.fields(), ...window.a11y.icons(), ...window.a11y.marks()]), colorScheme);
  }
  await page.emulateMedia({ colorScheme: before });

  const size = page.viewportSize();
  const fits = () => page.evaluate(() => window.a11y.fits());
  await page.setViewportSize({ width: 320, height: 640 });
  add(await fits(), "320 pixels wide");
  await page.evaluate(() => window.a11y.space(true));
  add(await fits(), "320 pixels wide, spaced out");
  await page.setViewportSize(size);
  add(await fits(), "spaced out");
  await page.evaluate(() => window.a11y.space(false));
  await settled(page);
  barriers.push(...found);
}

// settled waits for colours that fade into each other.
function settled(page) {
  return page.waitForFunction(() => document.getAnimations().every((a) => a.effect.getComputedTiming().iterations === Infinity));
}

// walk goes through the page with the Tab key, once round.
async function walk(page) {
  const found = [];
  await page.evaluate(() => window.a11y.start());
  for (let i = 0; i < 400; i++) {
    await page.keyboard.press("Tab");
    const hidden = await page.evaluate(() => window.a11y.stop());
    if (!hidden) break;
    found.push(...hidden);
  }
  await page.evaluate(() => window.a11y.end());
  return found;
}

// helpers runs in the page.
function helpers() {
  const ctx = new OffscreenCanvas(1, 1).getContext("2d", { willReadFrequently: true });
  // seen paints colours over each other, and tells which one is seen.
  const seen = (colours) => {
    for (const c of ["#fff", ...colours]) {
      ctx.fillStyle = c;
      ctx.fillRect(0, 0, 1, 1);
    }
    return [...ctx.getImageData(0, 0, 1, 1).data].slice(0, 3);
  };
  const luminance = (rgb) => {
    const [r, g, b] = rgb.map((v) => v / 255).map((v) => (v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4));
    return 0.2126 * r + 0.7152 * g + 0.0722 * b;
  };
  // grounds are the background colours that lie behind what is in a node.
  const grounds = (n) => {
    const out = [];
    for (let p = n; p; p = p.parentElement) {
      out.unshift(getComputedStyle(p).backgroundColor);
      if (p.tagName === "DIALOG") break; // it lies in front of the page
    }
    return out;
  };
  const contrast = (colour, ground) => {
    const [a, b] = [luminance(seen([...ground, colour])), luminance(seen(ground))].sort((x, y) => y - x);
    return (a + 0.05) / (b + 0.05);
  };
  const label = (n) => `${n.tagName.toLowerCase()}${n.id ? `#${n.id}` : ""} “${(n.getAttribute("aria-label") || n.textContent || n.placeholder || "").trim().replace(/\s+/g, " ").slice(0, 40)}”`;
  const shown = (n) => n.checkVisibility({ visibilityProperty: true });

  // fields: the edge of a field needs a contrast of 3 to what is inside and
  // outside of it, and its hint 4.5.
  const fields = () => {
    const found = [];
    for (const n of document.querySelectorAll("input:not([type=file]), select, textarea")) {
      if (!shown(n)) continue;
      const edge = getComputedStyle(n).borderTopColor;
      const c = Math.min(contrast(edge, grounds(n)), contrast(edge, grounds(n.parentElement)));
      if (c < 3) found.push(`${label(n)}: the contrast of its edge is ${c.toFixed(2)}`);
      if (!n.placeholder) continue;
      const hint = contrast(getComputedStyle(n, "::placeholder").color, grounds(n));
      if (hint < 4.5) found.push(`${label(n)}: the contrast of its hint is ${hint.toFixed(2)}`);
    }
    return found;
  };

  // icons: an icon needs a contrast of 3 to what is behind it.
  const icons = () => {
    const found = [];
    for (const n of document.querySelectorAll("svg.icon")) {
      if (!shown(n) || n.closest(":disabled")) continue;
      const c = contrast(getComputedStyle(n).color, grounds(n));
      if (c < 3) found.push(`the icon in ${label(n.parentElement)}: its contrast is ${c.toFixed(2)}`);
    }
    return found;
  };

  let visited = new Set();
  let began = null;
  const goBack = () => {
    if (began.focus && began.focus !== document.body) began.focus.focus({ preventScroll: true });
    else if (document.activeElement) document.activeElement.blur();
    scrollTo(began.x, began.y);
  };
  const start = () => {
    began = { focus: document.activeElement, x: scrollX, y: scrollY };
    visited = new Set();
  };
  // stop looks at what has the focus now. It returns nothing at the end of
  // the round.
  const stop = () => {
    const n = document.activeElement || document.body;
    if (visited.has(n)) return null;
    visited.add(n);
    if (n === document.body) return [];
    // One of nine points of it must be in sight.
    const r = n.getBoundingClientRect();
    const at = [0.05, 0.5, 0.95];
    const inSight = at.some((x) => at.some((y) => {
      const top = document.elementFromPoint(r.left + r.width * x, r.top + r.height * y);
      return top && n.contains(top);
    }));
    return inSight ? [] : [`${label(n)}: has the focus while it is hidden`];
  };
  // marks looks at the mark that each stop of the round gets with the focus.
  // It must be an outline: Windows' high contrast keeps no other mark.
  const marks = () => {
    const found = [];
    for (const n of visited) {
      if (n === document.body || !n.isConnected) continue;
      n.focus({ preventScroll: true });
      // It may be drawn around a larger area, with ::after.
      const mark = [getComputedStyle(n), getComputedStyle(n, "::after")]
        .find((s) => s.outlineStyle !== "none" && parseFloat(s.outlineWidth) >= 2);
      const c = mark && contrast(mark.outlineColor, grounds(n.parentElement));
      if (!mark) found.push(`${label(n)}: does not show that it has the focus`);
      else if (c < 3) found.push(`${label(n)}: the contrast of the mark of the focus is ${c.toFixed(2)}`);
    }
    goBack();
    return found;
  };

  // fits: nothing sticks out sideways, and no text is cut without a sign.
  const fits = () => {
    const found = [];
    for (const n of [document.documentElement, ...document.querySelectorAll("dialog[open]")]) {
      if (n.scrollWidth > n.clientWidth + 1) found.push(`${n.id || n.tagName} sticks out sideways (${n.scrollWidth} in ${n.clientWidth} pixels)`);
    }
    for (const n of document.querySelectorAll("body *")) {
      if (n.closest("svg, .sr-only") || !n.textContent.trim() || !shown(n)) continue;
      const s = getComputedStyle(n);
      const wide = n.scrollWidth > n.clientWidth + 1;
      const cut = s.overflowX === "hidden" && s.textOverflow !== "ellipsis" && s.webkitLineClamp === "none" && (wide || n.scrollHeight > n.clientHeight + 1);
      if (cut || (n.tagName === "BUTTON" && wide)) found.push(`${label(n)}: its text is cut or sticks out`);
    }
    return found;
  };

  // space sets the text spacing of WCAG 1.4.12.
  const sheet = new CSSStyleSheet();
  sheet.replaceSync(`* { line-height: 1.5 !important; letter-spacing: .12em !important; word-spacing: .16em !important; }
    p { margin-bottom: 2em !important; }`);
  const space = (on) => { document.adoptedStyleSheets = on ? [sheet] : []; };

  window.a11y = { fields, fits, icons, marks, space, start, stop, end: goBack };
}

module.exports = { accessible, barriers };
