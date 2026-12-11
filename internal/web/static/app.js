"use strict";
// ebook_sync local app. Everything that comes from books or files (titles,
// authors, file names, messages) is untrusted and is only ever written with
// textContent, never as HTML.

const $ = (sel, root = document) => root.querySelector(sel);
const SVGNS = "http://www.w3.org/2000/svg";

function el(tag, attrs, ...kids) {
  const n = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v === undefined || v === null || v === false) continue;
    if (k === "class") n.className = v;
    else if (k.startsWith("on")) n.addEventListener(k.slice(2), v);
    else if (k === "value" && (tag === "input" || tag === "select" || tag === "textarea")) n.value = v;
    else n.setAttribute(k, v === true ? "" : v);
  }
  for (const k of kids.flat(Infinity)) {
    if (k === null || k === undefined || k === false) continue;
    n.append(k instanceof Node ? k : document.createTextNode(String(k)));
  }
  return n;
}

function icon(name, cls) {
  const s = document.createElementNS(SVGNS, "svg");
  s.setAttribute("class", cls ? `icon ${cls}` : "icon");
  s.setAttribute("aria-hidden", "true");
  const u = document.createElementNS(SVGNS, "use");
  u.setAttribute("href", `#i-${name}`);
  s.append(u);
  return s;
}

function button(label, onclick, cls, extra) {
  return el("button", { type: "button", class: `btn ${cls || ""}`.trim(), onclick, ...(extra || {}) }, label);
}

// ---- talking to the hub ----

let offline = false;

async function api(method, path, body, headers) {
  const opt = { method, headers: { "X-EBS": "1", ...(headers || {}) } };
  if (body instanceof Blob || body instanceof ArrayBuffer) opt.body = body;
  else if (body !== undefined) {
    opt.body = JSON.stringify(body);
    opt.headers["Content-Type"] = "application/json";
  }
  let r;
  try {
    r = await fetch(path, opt);
  } catch {
    setOffline(true);
    throw Object.assign(new Error("ebook_sync is not answering. Is it still running?"), { offline: true });
  }
  setOffline(false);
  const data = await r.json().catch(() => ({}));
  if (!r.ok) throw Object.assign(new Error(data.error || r.statusText), { status: r.status, data });
  return data;
}

function setOffline(v) {
  if (offline === v) return;
  offline = v;
  $("#offline").hidden = !v;
  if (v) retryWhileOffline();
  else scheduleRefresh();
}

function retryWhileOffline() {
  setTimeout(async () => {
    if (!offline) return;
    await refresh();
    if (offline) retryWhileOffline();
  }, 3000);
}

// ---- small helpers ----

function toast(msg, kind, action) {
  // The same message again replaces the one still showing rather than stacking up.
  if (!action) for (const old of [...$("#toasts").children]) if (old.dataset.msg === msg && !$("button", old)) old.remove();
  const t = el("div", { class: `toast ${kind || ""}`, role: kind === "error" ? "alert" : "status", "data-msg": msg },
    kind === "error" ? icon("alert") : kind === "ok" ? icon("check") : null,
    el("span", {}, msg),
    action ? el("button", { type: "button", class: "btn link", onclick: () => { t.remove(); action.run(); } }, action.label) : null);
  $("#toasts").append(t);
  setTimeout(() => { t.classList.add("leaving"); setTimeout(() => t.remove(), 300); }, kind === "error" ? 8000 : action ? 7000 : 4000);
}

function fail(e) {
  if (!e.offline) toast(e.message, "error");
}

function ago(ts) {
  if (!ts) return "never";
  const s = (Date.now() - Date.parse(ts)) / 1000;
  if (Number.isNaN(s)) return "";
  if (s < 45) return "just now";
  if (s < 3600) return `${Math.max(1, Math.round(s / 60))} min ago`;
  if (s < 86400) return `${Math.round(s / 3600)} h ago`;
  if (s < 7 * 86400) return `${Math.round(s / 86400)} d ago`;
  return new Date(ts).toLocaleDateString();
}

function dateStr(ts) {
  return ts ? new Date(ts).toLocaleDateString(undefined, { year: "numeric", month: "short", day: "numeric" }) : "";
}

function plural(n, noun) {
  return n === 1 ? `1 ${noun}` : `${n} ${noun}s`;
}

function size(n) {
  return n >= 1 << 20 ? `${(n / (1 << 20)).toFixed(1)} MB` : `${Math.max(1, Math.round(n / 1024))} KB`;
}

function formatName(f) {
  return f === "kepub" ? "KEPUB" : (f || "").toUpperCase();
}

function hash(s) {
  let h = 0;
  for (const c of s) h = (h * 31 + c.codePointAt(0)) >>> 0;
  return h;
}

function initials(title) {
  const words = (title || "?").replace(/[^\p{L}\p{N}\s]/gu, " ").split(/\s+/).filter(Boolean);
  return (words.slice(0, 2).map((w) => [...w][0]).join("") || "?").toUpperCase();
}

function coverEl(b, cls) {
  if (b.cover) return el("img", { class: `cover ${cls || ""}`, src: b.cover, alt: "", loading: "lazy" });
  return el("div", { class: `cover ph ph-${hash(b.title || "") % 6} ${cls || ""}`, "aria-hidden": "true" }, initials(b.title));
}

// ask shows a confirmation dialog and resolves to true for OK.
function ask({ title, body, ok = "OK", cancel = "Cancel", danger = false }) {
  const d = $("#confirm");
  $("#confirm-title").textContent = title;
  $("#confirm-body").replaceChildren(...[].concat(body || []).map((p) => (typeof p === "string" ? el("p", {}, p) : p)));
  const okBtn = $("#confirm-ok");
  okBtn.textContent = ok;
  okBtn.className = `btn ${danger ? "danger-solid" : "primary"}`;
  $("#confirm-cancel").textContent = cancel;
  if (d.open) d.close();
  d.returnValue = "";
  d.showModal();
  (danger ? $("#confirm-cancel") : okBtn).focus();
  return new Promise((resolve) => d.addEventListener("close", () => resolve(d.returnValue === "ok"), { once: true }));
}

// Closing a dialog by clicking the backdrop around it.
function closeOnBackdrop(d) {
  d.addEventListener("mousedown", (e) => {
    if (e.target !== d) return;
    const r = d.getBoundingClientRect();
    if (e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom) d.close();
  });
}

function ejectHow() {
  switch (state && state.platform) {
    case "windows": return "In File Explorer, right-click the Kobo's drive and choose Eject";
    case "darwin": return "In Finder, click the eject button next to KOBOeReader";
    default: return "Eject or unmount the KOBOeReader drive in your file manager";
  }
}

// ---- state ----

let state = null;

async function refresh() {
  let s;
  try {
    s = await api("GET", "/api/state");
  } catch (e) {
    if (e.status === 401) signedOut();
    return;
  }
  for (const k of ["books", "trash", "intake", "missing", "devices", "events", "addresses"]) s[k] = s[k] || [];
  state = s;
  document.documentElement.dataset.platform = s.platform;
  render();
}

let pending = null;
function scheduleRefresh() {
  clearTimeout(pending);
  pending = setTimeout(refresh, 120);
}

function signedOut() {
  $("#main").replaceChildren(el("section", { class: "panel setup" },
    el("h2", {}, "Signed out"),
    el("p", {}, "This page opens from ebook_sync itself, which signs you in."),
    el("p", { class: "muted" }, "Start ebook_sync again (on Windows, double-click ebsync.exe). If it is already running, it opens this app in your browser.")));
  for (const id of ["#footer", "#device-chip", "#add-books", "#open-settings"]) $(id).hidden = true;
}

function render() {
  $("#loading").hidden = true;
  for (const id of ["#library", "#activity", "#footer"]) $(id).hidden = false;
  renderChip();
  renderBanners();
  renderSetup();
  renderAttention();
  settleUploads();
  renderBooks();
  renderDevices();
  renderTrash();
  renderEvents();
  renderFooter();
  if (detail.id && $("#detail").open) loadDetail(detail.id, true);
}

// ---- header and banners ----

// storeWaitText explains a first Sync that stopped because this computer
// could not reach the Kobo store.
const storeWaitText = ["Your Kobo reached this computer, but this computer could not reach the Kobo store. ",
  "ebook_sync needs the store once, before the Kobo's first Sync. Check that this computer is online, then tap Sync on the Kobo again."];

function deviceStatus(d) {
  if (!d.bound_at) return { cls: "wait", text: "Waiting for its first Sync" };
  if (d.store_wait) return { cls: "warn", text: "Waiting for the Kobo store" };
  if (d.host && !d.address_ok) return { cls: "warn", text: "Can't reach this computer: its address changed" };
  return { cls: "ok", text: d.last_sync ? `Last Sync ${ago(d.last_sync)}` : "Connected" };
}

function renderChip() {
  const chip = $("#device-chip");
  chip.hidden = false;
  const devs = state.devices;
  if (!devs.length) {
    chip.className = "chip";
    chip.replaceChildren(el("span", { class: "dot" }), "No Kobo paired yet");
    return;
  }
  if (devs.length > 1) {
    const worst = devs.map(deviceStatus).find((s) => s.cls !== "ok");
    chip.className = `chip ${worst ? worst.cls : "ok"}`;
    chip.replaceChildren(el("span", { class: "dot" }), `${devs.length} Kobos`);
    return;
  }
  const s = deviceStatus(devs[0]);
  chip.className = `chip ${s.cls}`;
  chip.replaceChildren(el("span", { class: "dot" }), `${devs[0].name} · ${s.text}`);
}

function banner(kind, iconName, content, actions) {
  return el("div", { class: `banner ${kind}`, role: "status" }, icon(iconName),
    el("div", {}, content, actions && actions.length ? el("div", { class: "row-actions" }, actions) : null));
}

function renderBanners() {
  const out = [];
  if (state.watch_error) {
    out.push(banner("warn", "alert", [el("strong", {}, "Your Kobo folder is not being watched. "), state.watch_error],
      [button("Choose another folder", openSettings)]));
  }
  if (!state.addresses.length) {
    out.push(banner("warn", "wifi-off", [el("strong", {}, "This computer is not on a network your Kobo can reach. "),
      "Connect it to the same Wi-Fi as your Kobo."]));
  } else {
    for (const d of state.devices) {
      if (d.host && !d.address_ok) {
        out.push(banner("warn", "alert", [el("strong", {}, `${d.name} can't reach this computer. `),
          `It was set up to connect to ${d.host}, but this computer's address is now ${state.addresses.join(" or ")}. `,
          "Connect the Kobo by USB and pair it again. (To keep the address from changing, reserve it for this computer in your router.)"],
          [button("Pair again over USB", openUSB)]));
      }
    }
  }
  $("#banners").replaceChildren(...out);
}

// ---- setup ----

function setStep(sel, st) {
  $(sel).className = `step ${st}`;
}

function renderSetup() {
  const devs = state.devices;
  const synced = devs.some((d) => d.bound_at && !d.store_wait);
  $("#setup").hidden = synced;
  if (synced) {
    placePairUI($("#usb .pair-slot"));
    return;
  }
  const paired = devs.length > 0;
  setStep("#step-connect", paired ? "done" : "current");
  setStep("#step-sync", paired ? "current" : "todo");
  setStep("#step-books", state.books.some((b) => b.title !== "Welcome to ebook_sync") ? "done" : paired ? "current" : "todo");
  $(".eject-text").textContent = `${ejectHow()}. On the Kobo, wait for the Home screen, check that Wi-Fi is on, and tap Sync. The first book to arrive is a short welcome book.`;
  const wait = $("#sync-wait");
  wait.hidden = !paired;
  const storeWait = paired && devs[devs.length - 1].store_wait;
  wait.className = storeWait ? "note warn" : "note";
  if (storeWait) {
    wait.replaceChildren(el("strong", {}, storeWaitText[0]), storeWaitText[1]);
  } else if (paired) {
    const d = devs[devs.length - 1];
    const test = d.host ? `http://${d.host}:${state.ports[0]}/` : "";
    wait.replaceChildren(el("div", { class: "searching" }, el("span", { class: "spinner" }), el("strong", {}, "Waiting for your Kobo to sync…")),
      el("p", { class: "muted small" }, "This page updates by itself. If nothing happens after you tap Sync: ",
        test ? ["open ", el("code", {}, test), " in the Kobo's web browser (in Beta Features). If the page says ebook_sync can see the device, the connection works. "] : null,
        state.platform === "windows" ? "Check that Windows Firewall allows ebsync on private networks, and that " : "Check that ",
        "the Kobo and this computer use the same Wi-Fi."));
  }
  placePairUI($("#step-connect .pair-slot"));
}

// ---- pairing over USB ----

const pairUI = (() => {
  const results = el("div", { class: "pair-results", "aria-live": "polite" });
  const findBtn = el("button", { type: "button", class: "btn primary", onclick: () => find() }, icon("usb"), "Find my Kobo");
  const manualIn = el("input", { type: "text", placeholder: "E:", "aria-label": "Where the Kobo is: its drive letter or folder", spellcheck: "false", autocomplete: "off" });
  const manual = el("details", { class: "manual" }, el("summary", {}, "My Kobo isn't found"),
    el("p", { class: "muted small" }, "Check the cable, and that the Kobo shows that it is connected to a computer. If it is, type where it appears on this computer: its drive letter, like E:, or its folder."),
    el("form", { class: "inline-form", onsubmit: (e) => { e.preventDefault(); find(manualIn.value); } },
      manualIn, el("button", { type: "submit", class: "btn" }, "Check this location")));
  const confName = el("code", {}, ".kobo/Kobo/Kobo eReader.conf");
  const explain = el("details", { class: "explain" }, el("summary", {}, "What does pairing change on my Kobo?"),
    el("p", {}, "One line in one file: ", el("code", {}, "api_endpoint"), " in ", confName,
      ", the Kobo's settings file. That line tells the Kobo where to sync. Pairing points it at this computer, which answers for your ebook_sync books and passes everything else on to the Kobo store, so store books keep syncing as before."),
    el("p", {}, "Before it writes, ebook_sync checks that the file is a Kobo settings file and that the edit changes nothing else in it, and it keeps a copy of the file on the Kobo and on this computer. It changes nothing else on the Kobo: not its software, not its database, not its books."),
    el("p", {}, "While paired, the Kobo syncs through this computer, so Sync works while ebook_sync is running. Unpair puts the line back."));
  const root = el("div", { class: "pair" }, el("div", { class: "row-actions" }, findBtn), results, explain, manual);

  // The settings file's name as this computer shows it.
  function showPlatform() {
    confName.textContent = state && state.platform === "windows" ? ".kobo\\Kobo\\Kobo eReader.conf" : ".kobo/Kobo/Kobo eReader.conf";
  }

  async function find(path) {
    if (path !== undefined && !path.trim()) {
      manualIn.focus();
      return;
    }
    manual.hidden = explain.hidden = false;
    findBtn.disabled = true;
    results.replaceChildren(el("p", { class: "searching" }, el("span", { class: "spinner" }), "Looking for a Kobo…"));
    let r;
    try {
      r = await api("GET", "/api/volumes" + (path ? `?path=${encodeURIComponent(path)}` : ""));
    } catch (e) {
      results.replaceChildren(el("p", { class: "error-text", role: "alert" }, e.message));
      return;
    } finally {
      findBtn.disabled = false;
    }
    if (!r.volumes.length) {
      results.replaceChildren(el("p", { class: "note" }, "No Kobo found. Connect it with a USB cable, tap Connect on its screen, and try again."));
      manual.open = true;
      return;
    }
    results.replaceChildren(...r.volumes.map((v) => volumeCard(v, r.addresses)));
  }

  function volumeCard(v, addrs) {
    const [cls, label] = {
      this: ["ok", "Paired with this computer"],
      other: ["warn", "Paired with another computer"],
      store: ["", "Syncs with the Kobo store"],
    }[v.pairing] || ["warn", "Its settings could not be read"];
    let ipCtl = null;
    let ipField = null;
    if (addrs.length > 1) {
      ipCtl = el("select", { id: `ip-${hash(v.root)}` }, addrs.map((a) => el("option", { value: a }, a)));
      ipField = [el("label", { class: "field", for: ipCtl.id }, el("span", {}, "This computer's address"),
        el("small", {}, "This computer is on more than one network. Choose the one your Kobo uses (usually your home Wi-Fi).")), ipCtl];
    } else if (!addrs.length) {
      ipCtl = el("input", { type: "text", id: `ip-${hash(v.root)}`, placeholder: "192.168.1.20", spellcheck: "false" });
      ipField = [el("label", { class: "field", for: ipCtl.id }, el("span", {}, "This computer's address"),
        el("small", {}, "No network address was found. Connect this computer to the Kobo's Wi-Fi, then click Find my Kobo again, or type the address.")), ipCtl];
    }
    const ip = () => (ipCtl ? ipCtl.value.trim() : addrs[0]);
    let card = null;
    const pairBtn = el("button", { type: "button", class: "btn primary", onclick: () => pair(v, ip(), pairBtn, card, false) },
      v.pairing === "this" ? "Pair again" : "Pair this Kobo");
    card = el("div", { class: "vol" },
      el("div", { class: "vol-head" }, icon("device"),
        el("div", {}, el("strong", {}, `Kobo ${v.model}`),
          el("div", { class: "muted small" }, `${v.root} · serial …${v.serial.slice(-4)} · firmware ${v.firmware || "unknown"}`)),
        el("span", { class: `pill ${cls}` }, label)),
      !v.tested ? el("p", { class: "note warn" }, "This model has not been tested yet; only the Kobo Libra 2 has. Pairing can be undone with Unpair.") : null,
      ipField,
      addrs.length === 1 ? el("p", { class: "muted small" }, `Your Kobo will reach this computer at ${addrs[0]}.`) : null,
      el("div", { class: "row-actions" }, pairBtn,
        v.pairing === "this" || v.pairing === "other" ? button("Unpair", () => unpair(v), "danger") : null));
    return card;
  }

  async function pair(v, ip, btn, card, force) {
    btn.disabled = true;
    try {
      const res = await api("POST", "/api/pair", { volume: v.root, ip, force });
      card.replaceWith(pairedCard(res));
      manual.open = explain.open = false;
      manual.hidden = explain.hidden = true; // the card says what changed
      scheduleRefresh();
    } catch (e) {
      btn.disabled = false;
      if (e.status === 409 && e.data && e.data.needs_force) {
        const yes = await ask({ title: "Pair an untested firmware?", body: [e.message + ".", "Pairing changes one setting and keeps a backup of it, so Unpair can undo it."], ok: "Pair anyway" });
        if (yes) await pair(v, ip, btn, card, true);
        return;
      }
      fail(e);
    }
  }

  function pairedCard(res) {
    const bl = res.baseline || {};
    return el("div", { class: "success", role: "status" }, icon("check"),
      el("div", {},
        el("strong", {}, "Paired. Your Kobo now syncs with this computer."),
        el("ol", {},
          el("li", {}, `${ejectHow()}.`),
          el("li", {}, "On the Kobo, wait for the Home screen and check that Wi-Fi is on."),
          el("li", {}, "Tap Sync. The welcome book arrives first.")),
        bl.error ? null : el("p", { class: "muted small" }, `Before pairing, the Kobo had ${plural(bl.store_books || 0, "store book")} and ${plural(bl.sideloaded_books || 0, "sideloaded book")}. Store books keep syncing as before.`),
        (res.warnings || []).map((w) => el("p", { class: "note warn" }, w)),
        changes(res)));
  }

  // changes shows the one line pairing changed, where the backups are and
  // how to undo it.
  function changes(res) {
    const r = res.result || {};
    return el("details", { class: "explain" }, el("summary", {}, "What changed on your Kobo, and how to undo it"),
      el("p", {}, "One line in ", el("code", {}, res.conf_file), ", the Kobo's settings file:"),
      el("div", { class: "diff" },
        el("div", { class: "del" }, el("span", { class: "sr-only" }, "Before: "), r.previous_endpoint ? `api_endpoint=${r.previous_endpoint}` : "(no api_endpoint line)"),
        el("div", { class: "ins" }, el("span", { class: "sr-only" }, "Now: "), `api_endpoint=${res.endpoint}`)),
      el("p", {}, "Nothing else on the Kobo changed. Copies of the file as it was before pairing:"),
      el("ul", {},
        el("li", {}, "on the Kobo: ", el("code", {}, res.device_backup_file)),
        el("li", {}, "on this computer: ", el("code", {}, r.laptop_backup))),
      el("p", {}, "To undo it, connect the Kobo by USB, click Find my Kobo and then Unpair. Without ebook_sync, open the settings file in a plain text editor, change that line back, save it and eject the Kobo."));
  }

  async function unpair(v) {
    const yes = await ask({
      title: "Unpair this Kobo?",
      body: ["ebook_sync puts back the line it changed in the Kobo's settings file, from the copy it kept, so that the Kobo syncs with the Kobo store again instead of this computer.",
        "Nothing else on the Kobo changes."],
      ok: "Unpair", danger: true,
    });
    if (!yes) return;
    try {
      const r = await api("POST", "/api/unpair", { volume: v.root });
      const how = r.restored_from
        ? ["The sync setting was put back from ", el("code", {}, r.restored_from), "."]
        : ["No copy was found on the Kobo, so its sync address was set back to the Kobo store's, ", el("code", {}, r.endpoint), "."];
      results.replaceChildren(el("div", { class: "success", role: "status" }, icon("check"),
        el("div", {}, el("strong", {}, "Unpaired. "), how,
          el("p", {}, `${ejectHow()}. The Kobo then syncs with the Kobo store again.`))));
      manual.hidden = explain.hidden = true;
      // Unpairing the last Kobo brings back the setup steps, which this
      // message moves into: keep it in view.
      await refresh();
      results.scrollIntoView({ behavior: "smooth", block: "center" });
    } catch (e) {
      fail(e);
    }
  }

  return { root, find, showPlatform };
})();

function placePairUI(slot) {
  pairUI.showPlatform();
  if (slot && pairUI.root.parentNode !== slot) slot.append(pairUI.root);
}

function openUSB() {
  if (!$("#setup").hidden) {
    $("#setup").scrollIntoView({ behavior: "smooth" });
    return;
  }
  const d = $("#usb");
  d.open = true;
  d.scrollIntoView({ behavior: "smooth", block: "start" });
}

// ---- needs a decision ----

function renderAttention() {
  const pendingIntake = state.intake.filter((i) => i.outcome === "needs_input");
  const titleOf = (id) => (state.books.find((b) => b.id === id) || {}).title || "another book";
  $("#intake").replaceChildren(...pendingIntake.map((i) => {
    const decide = (d) => api("POST", `/api/intake/${i.id}`, { decision: d }).then((r) => { toast(r.message, "ok"); scheduleRefresh(); }).catch(fail);
    let choices;
    if (i.reason === "txt_encoding") {
      const prev = (i.options && i.options.previews) || {};
      choices = el("div", { class: "choices" }, ((i.options && i.options.encodings) || []).map((enc) =>
        el("div", { class: "choice" }, button(`Read it as ${enc}`, () => decide(`encoding:${enc}`)), el("div", { class: "preview" }, prev[enc] || ""))));
    } else {
      choices = el("div", { class: "row-actions" },
        button(`Replace “${titleOf(i.candidate)}”`, () => decide("update"), "primary"),
        button("Add as a separate book", () => decide("new")));
    }
    return el("div", { class: "notice" }, el("strong", {}, i.filename), el("p", {}, i.message), choices,
      el("div", { class: "row-actions" }, button("Ignore this file", () => decide("dismiss"), "link")));
  }));
  $("#missing").replaceChildren(...state.missing.map((m) => el("div", { class: "notice" },
    el("strong", {}, m.title),
    el("p", {}, "Its file was removed from your Kobo folder. Do you also want to delete the book from your library and your Kobo?"),
    el("div", { class: "row-actions" },
      button("Delete the book", async () => {
        try {
          await act(m.book_id, "trash", { confirm: true });
          await api("POST", "/api/missing/forget", { path: m.path });
          scheduleRefresh();
        } catch { /* reported */ }
      }, "danger"),
      button("Keep it", () => api("POST", "/api/missing/forget", { path: m.path }).then(scheduleRefresh).catch(fail))))));
  $("#attention").hidden = pendingIntake.length === 0 && state.missing.length === 0;
}

// ---- library ----

const pillClass = {
  downloaded: "ok", opened: "ok", on_kobo: "", waiting: "", waiting_cap: "",
  held: "warn", update_held: "warn", update_waiting: "", metadata_waiting: "",
  interrupted: "warn", removed_on_kobo: "bad", excluded: "bad",
};

function devicePills(b) {
  if (!state.devices.length) return [el("span", { class: "pill" }, "Ready for your Kobo")];
  return b.devices.map((d) => el("span", { class: `pill ${pillClass[d.state] || ""}`, title: d.hold_reason || "" },
    pillClass[d.state] === "ok" ? icon("check") : null,
    state.devices.length > 1 ? `${d.device}: ${d.label}` : d.label));
}

function sortBooks(list) {
  const by = $("#sort").value;
  if (by === "updated") return list; // the hub sends them newest first
  const key = by === "title" ? (b) => b.title : (b) => `${b.authors || "￿"}\u0000${b.title}`;
  return [...list].sort((a, b) => key(a).localeCompare(key(b), undefined, { sensitivity: "base", numeric: true }));
}

function bookCard(b) {
  const open = () => openDetail(b.id);
  return el("article", {
    class: "card", tabindex: "0", role: "button", "data-id": b.id,
    "aria-label": `${b.title}${b.authors ? `, by ${b.authors}` : ""}`,
    onclick: open,
    onkeydown: (e) => { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); open(); } },
  },
  coverEl(b),
  el("div", { class: "card-body" },
    el("h3", { class: "title" }, b.title),
    el("div", { class: "by" }, b.authors || "Unknown author"),
    b.series ? el("div", { class: "series" }, b.series) : null,
    el("div", { class: "meta" }, `${formatName(b.format)} · ${size(b.size)}`, b.rev > 1 ? ` · version ${b.rev}` : "",
      b.warnings ? ` · ${plural(b.warnings, "note")}` : ""),
    el("div", { class: "pills" }, devicePills(b))));
}

function renderBooks() {
  const q = $("#filter").value.trim().toLowerCase();
  const all = state.books;
  const list = sortBooks(all.filter((b) => !q || `${b.title} ${b.authors} ${b.series || ""}`.toLowerCase().includes(q)));
  $("#count").textContent = all.length ? String(all.length) : "";
  $("#empty").hidden = all.length > 0;
  $(".tools").hidden = all.length === 0;
  $("#no-match").hidden = !(all.length && !list.length);
  $("#empty-folder").textContent = state.folder;
  const focused = document.activeElement && document.activeElement.closest && document.activeElement.closest("#books .card");
  const focusedID = focused && focused.dataset.id;
  $("#books").replaceChildren(...list.map(bookCard));
  if (focusedID) {
    const n = $(`#books .card[data-id="${CSS.escape(focusedID)}"]`);
    if (n) n.focus();
  }
}

// ---- Kobos ----

function deviceCard(d) {
  const s = deviceStatus(d);
  const test = d.host ? `http://${d.host}:${state.ports[0]}/` : "";
  return el("div", { class: "device panel" },
    el("div", { class: "device-head" }, icon("device"),
      el("div", {}, el("h3", {}, d.name), el("div", { class: `status ${s.cls}` }, el("span", { class: "dot" }), s.text))),
    el("dl", { class: "kv" },
      el("dt", {}, "Last Sync"), el("dd", {}, d.last_sync ? `${ago(d.last_sync)} (${new Date(d.last_sync).toLocaleString()})` : "not yet"),
      el("dt", {}, "Paired"), el("dd", {}, dateStr(d.created_at)),
      el("dt", {}, "Firmware"), el("dd", {}, d.firmware || "unknown"),
      el("dt", {}, "Connects to"), el("dd", {}, d.endpoint || "", d.host && !d.address_ok ? [" ", el("span", { class: "pill warn" }, "not this computer's address any more")] : null),
      d.baseline && !d.baseline.error ? [el("dt", {}, "Before pairing"),
        el("dd", {}, `${plural(d.baseline.store_books, "store book")}, ${plural(d.baseline.sideloaded_books, "sideloaded book")}`)] : null),
    !d.bound_at ? el("div", { class: "note" }, "On the Kobo, tap Sync to finish setting it up.",
      test ? [" To test the connection, open ", el("code", {}, test), " in the Kobo's web browser."] : null) : null,
    d.store_wait ? el("div", { class: "note warn" }, el("strong", {}, storeWaitText[0]), storeWaitText[1]) : null,
    el("div", { class: "row-actions" },
      button("Re-pair or unpair over USB", openUSB),
      button("Forget this Kobo", () => forgetDevice(d), "danger")));
}

async function forgetDevice(d) {
  const yes = await ask({
    title: `Forget ${d.name}?`,
    body: ["It can no longer sync with this computer, and shows a sync error until you unpair it or pair it again over USB.", "To stop syncing cleanly, use Unpair over USB instead."],
    ok: "Forget", danger: true,
  });
  if (!yes) return;
  api("POST", `/api/devices/${d.id}/forget`).then(() => { toast(`${d.name} forgotten`); scheduleRefresh(); }).catch(fail);
}

function renderDevices() {
  const devs = state.devices;
  $("#kobos-title").textContent = devs.length > 1 ? "Kobos" : "Kobo";
  $("#devices").replaceChildren(...(devs.length ? devs.map(deviceCard) : [el("p", { class: "muted" }, "No Kobo is paired yet.")]));
  $("#usb").hidden = !$("#setup").hidden; // during setup, pairing is step 1
  $("#kobos").hidden = !devs.length && !$("#setup").hidden;
}

// ---- trash ----

function renderTrash() {
  const n = state.trash.length;
  $("#trash-section").hidden = n === 0;
  $("#trash-count").textContent = n ? String(n) : "";
  $("#trash-note").textContent = `Deleted books can be restored for ${state.trash_days} days. Restoring one sends it back to your Kobo.`;
  $("#trash").replaceChildren(...state.trash.map((b) => {
    const open = !b.restorable_until || Date.parse(b.restorable_until) > Date.now();
    return el("div", { class: "row" }, coverEl(b, "tiny"),
      el("div", {}, el("strong", {}, b.title), el("div", { class: "muted small" }, b.authors || "Unknown author",
        " · ", open ? (b.restorable_until ? `can be restored until ${dateStr(b.restorable_until)}` : "") : "no longer restorable")),
      open ? button("Restore", () => act(b.id, "restore").then(() => toast(`Restored “${b.title}”`, "ok")).catch(() => {})) : null);
  }));
}

// ---- activity ----

const readingText = { ReadyToRead: "Marked unread on the Kobo", Reading: "Being read on the Kobo", Finished: "Finished on the Kobo" };
const decisionText = {
  update_now: "Update sent at the next Sync", when_finished: "Update waits until you finish the book", hold: "Updates held",
  release: "Updates no longer held", push_metadata: "New details sent at the next Sync",
};

const eventText = {
  published: ["ok", (e) => {
    const m = /^rev (\d+) \(([^)]*)\) from (.*)$/.exec(e.detail);
    if (!m) return "Added";
    return m[2].split(", ").includes("initial") ? `Added from ${m[3]}` : `New version (${m[1]}) from ${m[3]}`;
  }],
  downloaded: ["ok", () => "Downloaded to the Kobo"],
  download_interrupted: ["warn", (e) => `Download interrupted (${e.detail}); tap the book on the Kobo to try again`],
  reading_status: ["", (e) => readingText[e.detail] || `Reading status: ${e.detail}`],
  removed_on_kobo: ["", () => "Removed from My Books on the Kobo"],
  trashed: ["", () => "Moved to the Trash"],
  restored: ["ok", () => "Restored from the Trash"],
  metadata_edit: ["", (e) => `Details edited (${e.detail})`],
  rollback: ["", (e) => `Earlier version restored (${e.detail})`],
  decision: ["", (e) => decisionText[e.detail] || `Decision: ${e.detail}`],
  remove_from_device: ["", () => "Leaves the Kobo at the next Sync"],
  send_again: ["", () => "Goes back to the Kobo at the next Sync"],
  paired: ["ok", () => "Kobo connected for the first time"],
  usb_paired: ["ok", () => "Kobo paired over USB"],
  usb_unpaired: ["", (e) => `Kobo unpaired: ${e.detail}`],
  forgotten: ["", () => "Kobo forgotten"],
  batch_sent: ["", (e) => {
    const n = parseInt(e.detail, 10);
    return Number.isNaN(n) ? `Sync: ${e.detail}` : `Sync: ${plural(n, "change")} sent to the Kobo`;
  }],
  batch_lost: ["warn", () => "A Sync was interrupted; its books are sent again"],
  sync_paused: ["", () => "A long Sync stopped at its safety limit; the rest comes with the next Sync"],
  store_unreachable: ["warn", () => "The Kobo store could not be reached from this computer; it is needed once before the first Sync"],
  device_reset: ["warn", (e) => e.detail],
  bad_token: ["warn", () => "The Kobo's sync state was unreadable; everything was checked again"],
  bind_expired: ["warn", () => "The pairing expired before the Kobo synced; pair it again"],
  foreign_device: ["bad", () => "Another device used this Kobo's sync link and was refused"],
  artifact_corrupt: ["bad", (e) => `A stored file failed its check and was set aside (${e.detail})`],
  settings: ["", (e) => e.detail.charAt(0).toUpperCase() + e.detail.slice(1)],
};

let showAllEvents = false;

function renderEvents() {
  const titles = new Map([...state.books, ...state.trash].map((b) => [b.id, b.title]));
  const names = new Map(state.devices.map((d) => [d.id, d.name]));
  const list = showAllEvents ? state.events : state.events.slice(0, 12);
  $("#events").replaceChildren(...(list.length ? list.map((e) => {
    const [cls, text] = eventText[e.kind] || ["", (x) => `${x.kind.replaceAll("_", " ")}: ${x.detail}`];
    return el("li", {}, el("time", { datetime: e.at, title: new Date(e.at).toLocaleString() }, ago(e.at)),
      el("div", { class: `ev ${cls}` }, el("span", { class: "dot" }),
        el("span", {}, titles.has(e.book_id) ? el("strong", {}, `${titles.get(e.book_id)}: `) : null,
          state.devices.length > 1 && names.has(e.device_id) ? `${names.get(e.device_id)}: ` : null, text(e))));
  }) : [el("li", {}, el("span", { class: "empty-row" }, "Nothing yet."))]));
  // A first run shows the setup steps, not an empty Activity list.
  $("#activity").hidden = !state.events.length && !$("#setup").hidden;
  const more = $("#more-events");
  more.hidden = state.events.length <= 12;
  more.textContent = showAllEvents ? "Show less" : "Show more";
}

function renderFooter() {
  $("#version").textContent = `ebook_sync ${state.version}`;
}

// ---- book actions ----

async function act(id, action, body) {
  try {
    const r = await api("POST", `/api/books/${id}/${action}`, body);
    scheduleRefresh();
    return r;
  } catch (e) {
    if (e.status === 409 && action === "trash") {
      const yes = await ask({ title: "Delete a book you are reading?", body: [e.message], ok: "Delete anyway", danger: true });
      if (yes) return act(id, action, { confirm: true });
      throw Object.assign(new Error("cancelled"), { cancelled: true });
    }
    fail(e);
    throw e;
  }
}

async function deleteBook(b) {
  const yes = await ask({
    title: `Delete “${b.title}”?`,
    body: ["It moves to the Trash and leaves your Kobo at the next Sync.", `You can restore it from the Trash for ${state.trash_days} days.`],
    ok: "Delete", danger: true,
  });
  if (!yes) return;
  try {
    await act(b.id, "trash");
    $("#detail").close();
    toast(`Moved “${b.title}” to the Trash`, "", { label: "Undo", run: () => act(b.id, "restore").catch(() => {}) });
  } catch { /* reported */ }
}

// ---- book detail ----

const detail = { id: null, dirty: false, rev: 0 };

const kindText = {
  initial: "First version", content: "Text changed", markup: "Layout changed", metadata: "Details changed", cover: "Cover changed",
  renderer: "Renderer changed", rollback: "Rolled back", pipeline: "Rebuilt",
};

async function openDetail(id) {
  detail.id = id;
  detail.dirty = false;
  detail.rev = 0;
  await loadDetail(id, false);
}

async function loadDetail(id, refreshing) {
  let d;
  try {
    d = await api("GET", `/api/books/${id}`);
  } catch (e) {
    if (e.status === 404) $("#detail").close();
    else if (!refreshing) fail(e);
    return;
  }
  if (detail.id !== id) return;
  renderDetail(d, !refreshing || !detail.dirty || detail.rev !== d.book.rev);
  if (!$("#detail").open) {
    $("#detail").showModal();
    $("#detail-close").focus();
  }
}

function renderDetail(d, rebuildForm) {
  const b = d.book;
  const m = d.metadata;
  const id = b.id;
  const active = b.status === "active";

  $("#detail-head").replaceChildren(coverEl(b, "big"),
    el("div", {},
      el("h2", { id: "detail-title" }, b.title),
      el("div", { class: "by" }, b.authors || "Unknown author"),
      b.series ? el("div", { class: "muted" }, b.series) : null,
      el("div", { class: "pills" },
        el("span", { class: "pill" }, formatName(b.format)),
        el("span", { class: "pill" }, size(b.size)),
        el("span", { class: "pill" }, `Version ${b.rev}`),
        active ? null : el("span", { class: "pill bad" }, "In the Trash"))));

  // On your Kobo
  $("#detail-kobo-section").hidden = !active;
  const rows = b.devices.map((dv) => el("div", { class: "devstate" },
    el("div", {}, el("strong", {}, dv.device), " · ", dv.label),
    dv.reading ? el("div", { class: "muted small" }, `Reading status: ${dv.reading}`) : null,
    dv.hold_reason ? el("p", { class: "small" }, dv.hold_reason) : null,
    dv.metadata_waits ? el("p", { class: "small" }, "The new details wait for the book's next text update, because sending them on their own may make the Kobo download the book again.") : null,
    el("div", { class: "row-actions" },
      dv.held ? [
        button("Send the update now", () => act(id, "decision", { decision: "update_now" }).catch(() => {}), "primary"),
        button("When I finish the book", () => act(id, "decision", { decision: "when_finished" }).catch(() => {})),
      ] : null,
      dv.metadata_waits ? button("Send new details now", async () => {
        const yes = await ask({ title: "Send the new details now?", body: ["They go to your Kobo at the next Sync. You may then need to tap the book on the Kobo to download it again."], ok: "Send" });
        if (yes) act(id, "decision", { decision: "push_metadata" }).catch(() => {});
      }) : null,
      dv.can_send_again ? button("Send to this Kobo again", () => api("POST", `/api/books/${id}/devices/${dv.device_id}/send-again`).then(scheduleRefresh).catch(fail)) : null,
      dv.can_remove ? button("Remove from this Kobo", async () => {
        const yes = await ask({ title: "Remove from this Kobo?", body: ["The book leaves the Kobo at the next Sync but stays in your library. You can send it again later."], ok: "Remove" });
        if (yes) api("POST", `/api/books/${id}/devices/${dv.device_id}/remove`).then(scheduleRefresh).catch(fail);
      }) : null)));
  $("#detail-kobo").replaceChildren(...(rows.length ? rows : [el("p", { class: "muted" }, "No Kobo is paired yet. Once one is, this book goes to it at the next Sync.")]));

  // Details form
  if (rebuildForm) {
    detail.dirty = false;
    detail.rev = b.rev;
    const dirty = () => { detail.dirty = true; };
    const titleIn = el("input", { type: "text", id: "f-title", value: m.title || "", oninput: dirty });
    const authorsIn = el("input", { type: "text", id: "f-authors", value: (m.authors || []).map((a) => a.name).join(", "), oninput: dirty, placeholder: "Separate names with commas" });
    const seriesIn = el("input", { type: "text", id: "f-series", value: m.series ? m.series.name : "", oninput: dirty, "aria-label": "Series" });
    const indexIn = el("input", { type: "text", id: "f-index", value: m.series && m.series.index != null ? String(m.series.index) : "", oninput: dirty, inputmode: "decimal", "aria-label": "Number in the series", placeholder: "#" });
    const save = async (e) => {
      e.preventDefault();
      const patch = { title: titleIn.value.trim(), authors: authorsIn.value.split(",").map((s) => s.trim()).filter(Boolean), series: seriesIn.value.trim() };
      if (!patch.title) {
        toast("A book needs a title", "error");
        titleIn.focus();
        return;
      }
      const idx = parseFloat(indexIn.value);
      if (!Number.isNaN(idx)) patch.series_index = idx;
      try {
        const rec = await act(id, "metadata", patch);
        detail.dirty = false;
        toast(rec && rec.rev ? `Saved as version ${rec.rev}` : "Saved", "ok");
      } catch { /* reported */ }
    };
    const coverIn = el("input", { type: "file", accept: "image/jpeg,image/png,image/gif,image/webp", hidden: true, onchange: (e) => {
      const f = e.target.files[0];
      if (f) api("POST", `/api/books/${id}/cover`, f).then(() => { toast("Cover changed", "ok"); scheduleRefresh(); }).catch(fail);
      e.target.value = "";
    } });
    $("#detail-form").replaceChildren(el("form", { onsubmit: save },
      el("div", { class: "edit-grid" },
        el("label", { for: "f-title" }, "Title"), titleIn,
        el("label", { for: "f-authors" }, "Authors"), authorsIn,
        el("label", { for: "f-series" }, "Series"), el("div", { class: "series-row" }, seriesIn, indexIn)),
      el("div", { class: "row-actions" },
        el("button", { type: "submit", class: "btn primary" }, "Save details"),
        button("Change cover…", () => coverIn.click()), coverIn)));
  }

  // Updates
  $("#detail-updates-section").hidden = !active;
  const policy = el("select", { id: "f-policy", onchange: (e) => act(id, "policy", { policy: e.target.value }).then(() => toast("Saved", "ok")).catch(() => {}) },
    [["defer_if_reading", "Hold updates that change the chapter I'm reading"], ["immediate", "Always send updates"],
      ["defer_until_finished", "Send updates when I finish the book"], ["manual", "Only when I choose"]]
      .map(([v, t]) => el("option", { value: v, selected: b.push_policy === v }, t)));
  const renderer = el("select", { id: "f-renderer", onchange: (e) => act(id, "renderer", { renderer: e.target.value }).then(() => toast("Rebuilt for the chosen renderer", "ok")).catch(() => {}) },
    el("option", { value: "auto", selected: b.renderer_pref !== "epub" }, "Kobo renderer (KEPUB): page numbers and reading stats"),
    el("option", { value: "epub", selected: b.renderer_pref === "epub" }, "Adobe renderer (EPUB): for books that look wrong otherwise"));
  const hold = b.user_hold
    ? button("Stop holding updates", () => act(id, "decision", { decision: "release" }).catch(() => {}))
    : button("Hold all updates for now", () => act(id, "decision", { decision: "hold" }).catch(() => {}));
  $("#detail-updates").replaceChildren(
    el("div", { class: "edit-grid" }, el("label", { for: "f-policy" }, "New versions"), policy, el("label", { for: "f-renderer" }, "Renderer"), renderer),
    el("div", { class: "row-actions" }, hold));

  // History
  const revs = d.revisions || [];
  $("#detail-history").replaceChildren(el("table", {},
    el("thead", {}, el("tr", {}, el("th", {}, "Version"), el("th", {}, "When"), el("th", {}, "What changed"), el("th", {}))),
    el("tbody", {}, revs.map((r) => {
      const what = (r.change_kinds || []).map((k) => kindText[k] || k).join(", ") + (r.rollback_of_rev ? ` (back to version ${r.rollback_of_rev})` : "");
      const changed = r.diff ? (r.diff.spine_changes || []).filter((c) => c.change !== "unchanged").length : 0;
      const diff = r.diff ? ` · ${(r.diff.text_change_ratio * 100).toFixed(1)}% of paragraphs, ${plural(changed, "chapter")}` : "";
      return el("tr", {},
        el("td", {}, String(r.rev)),
        el("td", { title: new Date(r.created_at).toLocaleString() }, ago(r.created_at)),
        el("td", {}, what, el("span", { class: "muted" }, diff), r.source ? el("div", { class: "muted small" }, `from ${r.source}`) : null,
          r.findings && r.findings.length ? el("details", {}, el("summary", {}, plural(r.findings.length, "note")),
            el("ul", {}, r.findings.map((f) => el("li", {}, f.message)))) : null),
        el("td", {}, r.rev === b.rev ? el("span", { class: "current-rev" }, "Current")
          : active ? button("Restore this version", async () => {
            const yes = await ask({ title: `Restore version ${r.rev}?`, body: ["It is published again as a new version, and replaces the current one on your Kobo at the next Sync."], ok: "Restore" });
            if (yes) act(id, "rollback", { rev: r.rev }).then(() => toast(`Version ${r.rev} restored`, "ok")).catch(() => {});
          }, "small") : null));
    }))));

  // Actions
  $("#detail-actions").replaceChildren(
    el("a", { class: "btn", href: `/api/books/${id}/file` }, icon("download"), "Download the file"),
    active ? button([icon("trash"), "Delete"], () => deleteBook(b), "danger")
      : button("Restore from the Trash", () => act(id, "restore").then(() => toast("Restored", "ok")).catch(() => {}), "primary"));
}

// ---- adding books ----

async function upload(files) {
  if (!files.length) return;
  $("#uploads").hidden = false;
  const limit = state ? state.limits.max_upload_mb : 200;
  for (const f of files) {
    const row = el("li", { class: "up busy" }, el("span", { class: "up-icon" }, el("span", { class: "spinner" })),
      el("div", {}, el("strong", {}, f.name), el("span", { class: "up-msg" }, "Adding…")));
    $("#upload-list").prepend(row);
    try {
      if (f.size > limit * 1024 * 1024) throw new Error(`Larger than ${limit} MB`);
      const r = await api("POST", "/api/books", f, { "X-Filename": encodeURIComponent(f.name), "Content-Type": "application/octet-stream" });
      const kind = { published: "ok", resolved: "ok", duplicate: "info", needs_input: "warn" }[r.outcome] || "bad";
      if (r.outcome === "needs_input") row.dataset.intake = String(r.intake_id);
      finishUpload(row, kind, r.outcome === "needs_input" ? `${r.message} See “Needs your decision”.` : r.message || r.outcome);
    } catch (e) {
      finishUpload(row, "bad", e.message);
    }
  }
  scheduleRefresh();
}

// A file that waited for a decision is settled once the decision is made,
// in this window or another one.
function settleUploads() {
  for (const row of document.querySelectorAll("#upload-list li[data-intake]")) {
    const i = state.intake.find((x) => String(x.id) === row.dataset.intake);
    if (i && i.outcome === "needs_input") continue;
    delete row.dataset.intake;
    const msg = !i ? "Decided." : i.message === "Dismissed." ? "Ignored." : i.message.replace(/^Resolved: /, "");
    finishUpload(row, i && i.message === "Dismissed." ? "info" : "ok", msg);
  }
}

function finishUpload(row, kind, text) {
  row.className = `up ${kind}`;
  $(".up-icon", row).replaceChildren(icon({ ok: "check", info: "check", warn: "alert", bad: "x" }[kind]));
  $(".up-msg", row).textContent = text;
  if (kind === "ok" || kind === "info") {
    setTimeout(() => {
      row.remove();
      if (!$("#upload-list").children.length) $("#uploads").hidden = true;
    }, 9000);
  }
}

function setupDragAndDrop() {
  const overlay = $("#drag-overlay");
  let depth = 0;
  const hasFiles = (e) => e.dataTransfer && [...e.dataTransfer.types].includes("Files");
  window.addEventListener("dragenter", (e) => {
    if (!hasFiles(e)) return;
    depth++;
    overlay.hidden = false;
  });
  window.addEventListener("dragleave", (e) => {
    if (!hasFiles(e)) return;
    depth = Math.max(0, depth - 1);
    if (!depth) overlay.hidden = true;
  });
  window.addEventListener("dragover", (e) => {
    if (hasFiles(e)) e.preventDefault();
  });
  window.addEventListener("drop", (e) => {
    if (!hasFiles(e)) return;
    e.preventDefault();
    depth = 0;
    overlay.hidden = true;
    upload([...e.dataTransfer.files]);
  });
}

// ---- settings ----

function openSettings() {
  if (!state) return;
  const s = state.settings;
  $("#set-folder").value = s.kobo_folder;
  $("#set-cap").value = String(s.new_book_cap);
  $("#set-cap").max = String(state.limits.max_new_book_cap);
  $("#set-error").hidden = true;
  $("#settings-info").replaceChildren(
    el("dt", {}, "Version"), el("dd", {}, state.version),
    el("dt", {}, "Data folder"), el("dd", {}, el("code", {}, state.data_dir), " ", button("Open", () => openFolder("data"), "link")),
    el("dt", {}, "Addresses"), el("dd", {}, state.addresses.length ? state.addresses.join(", ") : "none (not connected to a network)"),
    el("dt", {}, "Ports"), el("dd", {}, `${state.ports[0]} for the Kobo, ${state.ports[1]} for this app`));
  $("#settings").showModal();
}

async function saveSettings(e) {
  e.preventDefault();
  const err = $("#set-error");
  const cap = Number($("#set-cap").value);
  if (!Number.isInteger(cap) || cap < 1 || cap > state.limits.max_new_book_cap) {
    err.textContent = `New books per Sync must be a whole number from 1 to ${state.limits.max_new_book_cap}.`;
    err.hidden = false;
    return;
  }
  try {
    await api("POST", "/api/settings", { kobo_folder: $("#set-folder").value, new_book_cap: cap });
    $("#settings").close();
    toast("Settings saved", "ok");
    scheduleRefresh();
  } catch (x) {
    err.textContent = x.message;
    err.hidden = false;
  }
}

async function openFolder(what) {
  try {
    await api("POST", "/api/open", { what });
  } catch (e) {
    const p = e.data && e.data.path;
    toast(p ? `Open this folder yourself: ${p}` : e.message, p ? "" : "error");
  }
}

// ---- start ----

document.addEventListener("DOMContentLoaded", () => {
  const pick = () => $("#file-input").click();
  $("#add-books").addEventListener("click", pick);
  $("#empty-add").addEventListener("click", pick);
  $("#empty-open").addEventListener("click", () => openFolder("kobo_folder"));
  $("#open-data").addEventListener("click", () => openFolder("data"));
  $("#file-input").addEventListener("change", (e) => {
    upload([...e.target.files]);
    e.target.value = "";
  });
  $("#uploads-close").addEventListener("click", () => {
    $("#upload-list").replaceChildren();
    $("#uploads").hidden = true;
  });
  // Tells the CSS how tall the upload tray is, so toasts can sit above it.
  new ResizeObserver(() => {
    const h = $("#uploads").hidden ? 0 : $("#uploads").offsetHeight;
    document.body.classList.toggle("tray-open", h > 0);
    document.body.style.setProperty("--tray-h", `${h}px`);
  }).observe($("#uploads"));
  $("#filter").addEventListener("input", () => state && renderBooks());
  $("#sort").addEventListener("change", () => state && renderBooks());
  $("#more-events").addEventListener("click", () => {
    showAllEvents = !showAllEvents;
    renderEvents();
  });
  $("#device-chip").addEventListener("click", () => {
    const target = $("#setup").hidden ? $("#kobos") : $("#setup");
    target.scrollIntoView({ behavior: "smooth", block: "start" });
  });
  $("#open-settings").addEventListener("click", openSettings);
  $("#settings-form").addEventListener("submit", saveSettings);
  $("#settings-close").addEventListener("click", () => $("#settings").close());
  $("#settings-cancel").addEventListener("click", () => $("#settings").close());
  $("#set-folder-open").addEventListener("click", () => openFolder("kobo_folder"));
  $("#detail-close").addEventListener("click", () => $("#detail").close());
  $("#detail").addEventListener("close", () => { detail.id = null; });
  for (const d of ["#detail", "#settings"]) closeOnBackdrop($(d));
  document.addEventListener("keydown", (e) => {
    if (e.key === "/" && !e.target.closest("input, select, textarea, dialog") && !$("#library").hidden) {
      e.preventDefault();
      $("#filter").focus();
    }
  });
  setupDragAndDrop();

  const es = new EventSource("/api/events");
  es.onmessage = scheduleRefresh;
  es.onopen = scheduleRefresh;
  es.onerror = () => { refresh(); };
  refresh();
  setInterval(refresh, 60000);
});
