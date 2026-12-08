"use strict";
// ebook_sync local app. Everything from books (titles, authors, messages) is
// untrusted and is only ever written with textContent.

const $ = (sel) => document.querySelector(sel);

function el(tag, attrs, ...kids) {
  const n = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v === undefined || v === null || v === false) continue;
    if (k === "class") n.className = v;
    else if (k.startsWith("on")) n.addEventListener(k.slice(2), v);
    else n.setAttribute(k, v === true ? "" : v);
  }
  for (const k of kids.flat()) {
    if (k === null || k === undefined || k === false) continue;
    n.append(k instanceof Node ? k : document.createTextNode(String(k)));
  }
  return n;
}

async function api(method, path, body, headers) {
  const opt = { method, headers: { "X-EBS": "1", ...(headers || {}) } };
  if (body instanceof Blob || body instanceof ArrayBuffer) opt.body = body;
  else if (body !== undefined) {
    opt.body = JSON.stringify(body);
    opt.headers["Content-Type"] = "application/json";
  }
  const r = await fetch(path, opt);
  const data = await r.json().catch(() => ({}));
  if (!r.ok) throw Object.assign(new Error(data.error || r.statusText), { status: r.status });
  return data;
}

function toast(msg) {
  const t = el("div", { class: "toast", role: "status" }, msg);
  document.body.append(t);
  setTimeout(() => t.remove(), 3500);
}

function ago(ts) {
  if (!ts) return "never";
  const s = (Date.now() - Date.parse(ts)) / 1000;
  if (s < 60) return "just now";
  if (s < 3600) return `${Math.round(s / 60)} min ago`;
  if (s < 86400) return `${Math.round(s / 3600)} h ago`;
  return new Date(ts).toLocaleDateString();
}

function plural(n, noun) {
  return n === 1 ? `1 ${noun}` : `${n} ${noun}s`;
}

function size(n) {
  return n > 1 << 20 ? `${(n / (1 << 20)).toFixed(1)} MB` : `${Math.max(1, Math.round(n / 1024))} KB`;
}

let state = null;

const pillClass = {
  downloaded: "ok", opened: "ok", on_kobo: "", waiting: "", waiting_cap: "",
  held: "warn", update_held: "warn", update_waiting: "", metadata_waiting: "",
  interrupted: "warn", removed_on_kobo: "bad", excluded: "bad",
};

function devicePills(b) {
  if (!state.devices.length) return [el("span", { class: "pill" }, "Ready for Kobo")];
  return b.devices.map((d) => el("span", { class: `pill ${pillClass[d.state] || ""}`, title: d.hold_reason || "" },
    state.devices.length > 1 ? `${d.device}: ${d.label}` : d.label));
}

function renderBooks() {
  const q = $("#filter").value.trim().toLowerCase();
  const list = state.books.filter((b) => !q || `${b.title} ${b.authors}`.toLowerCase().includes(q));
  $("#count").textContent = `(${state.books.length})`;
  $("#empty").hidden = state.books.length > 0;
  $("#books").replaceChildren(...list.map((b) => {
    const card = el("article", { class: "card", tabindex: "0", onclick: () => openBook(b.id), onkeydown: (e) => { if (e.key === "Enter") openBook(b.id); } },
      b.cover ? el("img", { src: b.cover, alt: "" }) : el("div", { class: "cover-ph" }),
      el("div", {},
        el("h4", {}, b.title),
        el("div", { class: "by" }, b.authors || "Unknown author", b.series ? ` · ${b.series}` : ""),
        el("div", { class: "muted" }, `rev ${b.rev} · ${b.format.toUpperCase()} · ${size(b.size)}`, b.warnings ? ` · ${plural(b.warnings, "warning")}` : ""),
        devicePills(b)));
    return card;
  }));
}

function renderAttention() {
  const pending = state.intake.filter((i) => i.outcome === "needs_input");
  const titleOf = (id) => (state.books.find((b) => b.id === id) || {}).title || "another book";
  $("#intake").replaceChildren(...pending.map((i) => {
    const actions = el("div", { class: "actions" });
    const decide = (d) => api("POST", `/api/intake/${i.id}`, { decision: d }).then((r) => toast(r.message)).catch((e) => toast(e.message));
    if (i.reason === "txt_encoding") {
      const prev = (i.options && i.options.previews) || {};
      for (const enc of (i.options && i.options.encodings) || []) {
        actions.append(el("div", {}, el("button", { type: "button", onclick: () => decide(`encoding:${enc}`) }, `Use ${enc}`),
          el("div", { class: "preview" }, prev[enc] || "")));
      }
    } else {
      actions.append(
        el("button", { type: "button", class: "primary", onclick: () => decide("update") }, `Update “${titleOf(i.candidate)}”`),
        el("button", { type: "button", onclick: () => decide("new") }, "Add as a separate book"));
    }
    actions.append(el("button", { type: "button", onclick: () => decide("dismiss") }, "Dismiss"));
    return el("div", { class: "notice" }, el("strong", {}, i.filename), el("div", {}, i.message), actions);
  }));
  $("#missing").replaceChildren(...state.missing.map((m) => el("div", { class: "notice" },
    el("div", {}, `“${m.title}” was removed from your Kobo folder. Also delete it from your library and your Kobo?`),
    el("div", { class: "actions" },
      el("button", { type: "button", class: "danger", onclick: () => act(m.book_id, "trash", { confirm: true }).then(() => api("POST", "/api/missing/forget", { path: m.path })) }, "Delete the book"),
      el("button", { type: "button", onclick: () => api("POST", "/api/missing/forget", { path: m.path }) }, "Keep it")))));
  $("#attention").hidden = pending.length === 0 && state.missing.length === 0;
}

function renderDevices() {
  const devs = state.devices;
  $("#devices-summary").textContent = devs.length === 0 ? "No Kobo paired yet"
    : devs.map((d) => d.bound_at ? `${d.name}: last Sync ${ago(d.last_sync)}` : `${d.name}: waiting for the first Sync`).join(" · ");
  $("#devices").replaceChildren(...devs.map((d) => el("div", { class: "device" },
    el("strong", {}, d.name),
    el("dl", { class: "kv" },
      el("dt", {}, "Status"), el("dd", {}, d.bound_at ? `Paired ✓ (first contact ${ago(d.bound_at)})` : "Paired over USB; tap Sync on the Kobo to finish"),
      el("dt", {}, "Last Sync"), el("dd", {}, ago(d.last_sync)),
      el("dt", {}, "Firmware"), el("dd", {}, d.firmware || "unknown"),
      el("dt", {}, "Endpoint"), el("dd", {}, d.endpoint || ""),
      d.baseline && !d.baseline.error ? [el("dt", {}, "Before pairing"), el("dd", {}, `${plural(d.baseline.store_books, "store book")}, ${d.baseline.sideloaded_books} sideloaded`)] : null),
    el("div", { class: "row-actions" },
      el("button", { type: "button", class: "danger", onclick: () => { if (confirm("Forget this Kobo? It stops syncing with this computer until you pair it again.")) api("POST", `/api/devices/${d.id}/forget`).catch((e) => toast(e.message)); } }, "Forget this Kobo")))));
}

function renderTrash() {
  $("#trash-section").hidden = state.trash.length === 0;
  $("#trash").replaceChildren(...state.trash.map((b) => {
    const open = !b.restorable_until || Date.parse(b.restorable_until) > Date.now();
    return el("div", { class: "device" },
      el("strong", {}, b.title), " ", el("span", { class: "muted" }, b.authors),
      el("div", { class: "muted" }, !open ? "No longer restorable" : b.restorable_until ? `Can be restored until ${new Date(b.restorable_until).toLocaleDateString()}` : ""),
      open ? el("div", { class: "row-actions" }, el("button", { type: "button", onclick: () => act(b.id, "restore") }, "Restore")) : null);
  }));
}

function renderEvents() {
  const titles = new Map([...state.books, ...state.trash].map((b) => [b.id, b.title]));
  $("#events").replaceChildren(...state.events.map((e) => el("li", {}, el("time", { datetime: e.at }, ago(e.at)),
    titles.has(e.book_id) ? el("strong", {}, `${titles.get(e.book_id)} · `) : null,
    `${e.kind.replaceAll("_", " ")}: ${e.detail}`)));
}

async function refresh() {
  try {
    state = await api("GET", "/api/state");
    for (const k of ["books", "trash", "intake", "missing", "devices", "events"]) state[k] = state[k] || [];
  } catch (e) {
    if (e.status === 401) document.body.textContent = "Open the link that “ebsync serve” printed to sign in.";
    return;
  }
  $("#folder").textContent = state.folder;
  renderBooks();
  renderAttention();
  renderDevices();
  renderTrash();
  renderEvents();
  if ($("#detail").open && currentBook) openBook(currentBook, true);
}

let pending = null;
function scheduleRefresh() {
  clearTimeout(pending);
  pending = setTimeout(refresh, 150);
}

async function act(id, action, body) {
  try {
    const r = await api("POST", `/api/books/${id}/${action}`, body);
    scheduleRefresh();
    return r;
  } catch (e) {
    if (e.status === 409 && action === "trash" && confirm(`${e.message}\n\nDelete it anyway?`)) return act(id, action, { confirm: true });
    toast(e.message);
    throw e;
  }
}

// ---- book detail ----

let currentBook = null;

const kindText = { initial: "First version", content: "Text changed", markup: "Layout changed", metadata: "Details changed", cover: "Cover changed", renderer: "Renderer changed", rollback: "Rolled back", pipeline: "Rebuilt" };

async function openBook(id, keepOpen) {
  currentBook = id;
  let d;
  try { d = await api("GET", `/api/books/${id}`); } catch (e) { toast(e.message); return; }
  const b = d.book, m = d.metadata;
  const body = $("#detail-body");
  const titleIn = el("input", { type: "text", value: m.title });
  const authorsIn = el("input", { type: "text", value: (m.authors || []).map((a) => a.name).join(", ") });
  const seriesIn = el("input", { type: "text", value: m.series ? m.series.name : "" });
  const indexIn = el("input", { type: "text", value: m.series && m.series.index != null ? String(m.series.index) : "", size: 4 });
  const save = () => {
    const patch = { title: titleIn.value.trim(), authors: authorsIn.value.split(",").map((s) => s.trim()).filter(Boolean), series: seriesIn.value.trim() };
    const idx = parseFloat(indexIn.value);
    if (!Number.isNaN(idx)) patch.series_index = idx;
    act(id, "metadata", patch).then(() => toast("Saved as a new revision")).catch(() => {});
  };
  const coverIn = el("input", { type: "file", accept: "image/*", hidden: true, onchange: (e) => {
    const f = e.target.files[0];
    if (f) api("POST", `/api/books/${id}/cover`, f).then(() => { toast("Cover updated"); scheduleRefresh(); }).catch((err) => toast(err.message));
  } });

  const devRows = b.devices.map((dv) => el("div", { class: "notice" },
    el("strong", {}, dv.device), ": ", dv.label, dv.reading ? el("div", { class: "muted" }, `Reading status: ${dv.reading}`) : null,
    dv.hold_reason ? el("div", {}, dv.hold_reason) : null,
    dv.metadata_waits ? el("div", { class: "muted" }, "A new title or cover waits for the next text update.") : null,
    el("div", { class: "actions" },
      dv.held ? [
        el("button", { type: "button", class: "primary", onclick: () => act(id, "decision", { decision: "update_now" }) }, "Update now"),
        el("button", { type: "button", onclick: () => act(id, "decision", { decision: "when_finished" }) }, "When I finish the book"),
      ] : null,
      b.user_hold ? el("button", { type: "button", onclick: () => act(id, "decision", { decision: "release" }) }, "Release hold") : el("button", { type: "button", onclick: () => act(id, "decision", { decision: "hold" }) }, "Hold updates"),
      dv.metadata_waits ? el("button", { type: "button", onclick: () => act(id, "decision", { decision: "push_metadata" }) }, "Send details now") : null,
      dv.can_send_again ? el("button", { type: "button", onclick: () => api("POST", `/api/books/${id}/devices/${dv.device_id}/send-again`).then(scheduleRefresh) }, "Send again") : null,
      dv.can_remove ? el("button", { type: "button", onclick: () => api("POST", `/api/books/${id}/devices/${dv.device_id}/remove`).then(scheduleRefresh) }, "Remove from this Kobo") : null)));

  const policy = el("select", { onchange: (e) => act(id, "policy", { policy: e.target.value }) },
    ...[["defer_if_reading", "Hold updates that change the chapter I'm reading"], ["immediate", "Always send updates"], ["defer_until_finished", "Send updates when I finish the book"], ["manual", "Only when I choose"]]
      .map(([v, t]) => el("option", { value: v, selected: b.push_policy === v }, t)));
  const renderer = el("select", { onchange: (e) => act(id, "renderer", { renderer: e.target.value }).then(() => toast("Rebuilding…")).catch(() => {}) },
    el("option", { value: "auto", selected: b.renderer_pref === "auto" }, "Kobo renderer (KEPUB)"),
    el("option", { value: "epub", selected: b.renderer_pref === "epub" }, "Adobe renderer (EPUB)"));

  const revs = el("table", {}, el("thead", {}, el("tr", {}, el("th", {}, "Rev"), el("th", {}, "When"), el("th", {}, "What changed"), el("th", {}, ""))),
    el("tbody", {}, ...(d.revisions || []).map((r) => {
      const what = (r.change_kinds || []).map((k) => kindText[k] || k).join(", ") + (r.rollback_of_rev ? ` (to rev ${r.rollback_of_rev})` : "");
      const diff = r.diff ? ` · ${(r.diff.text_change_ratio * 100).toFixed(1)}% of paragraphs; ${plural((r.diff.spine_changes || []).filter((c) => c.change !== "unchanged").length, "chapter")}; anchor risk ${r.diff.anchor_risk}` : "";
      return el("tr", {}, el("td", {}, r.rev), el("td", {}, ago(r.created_at)), el("td", {}, what, el("span", { class: "muted" }, diff),
        r.findings && r.findings.length ? el("details", {}, el("summary", {}, plural(r.findings.length, "note")), el("ul", {}, ...r.findings.map((f) => el("li", {}, `${f.code}: ${f.message}`)))) : null),
        el("td", {}, r.rev !== b.rev && b.status === "active" ? el("button", { type: "button", onclick: () => { if (confirm(`Restore revision ${r.rev}? This publishes it as a new revision.`)) act(id, "rollback", { rev: r.rev }).then(() => toast("Restored")).catch(() => {}); } }, "Restore this version") : el("span", { class: "muted" }, r.rev === b.rev ? "current" : "")));
    })));

  body.replaceChildren(
    el("h2", {}, b.title),
    el("p", { class: "muted" }, b.authors, b.series ? ` · ${b.series}` : "", ` · rev ${b.rev} · ${b.format.toUpperCase()} · ${size(b.size)}`),
    b.status === "active" ? el("section", {}, el("h3", {}, "On your Kobo"), devRows.length ? devRows : el("p", { class: "muted" }, "No Kobo paired.")) : null,
    el("section", {}, el("h3", {}, "Details"),
      el("div", { class: "edit-grid" },
        el("label", {}, "Title"), titleIn, el("label", {}, "Authors"), authorsIn, el("label", {}, "Series"), seriesIn, el("label", {}, "Number"), indexIn),
      el("div", { class: "row-actions" }, el("button", { type: "button", class: "primary", onclick: save }, "Save details"),
        el("label", { class: "link" }, "Change cover…", coverIn))),
    el("section", {}, el("h3", {}, "Updates"), el("div", { class: "edit-grid" }, el("label", {}, "Update policy"), policy, el("label", {}, "Renderer"), renderer)),
    el("section", {}, el("h3", {}, "History"), revs),
    el("section", { class: "row-actions" },
      el("a", { href: `/api/books/${id}/file`, class: "link" }, "Download the file"),
      b.status === "active"
        ? el("button", { type: "button", class: "danger", onclick: () => { if (confirm("Move this book to the Trash? It is removed from your Kobo at the next Sync.")) act(id, "trash").then(() => $("#detail").close()).catch(() => {}); } }, "Delete")
        : el("button", { type: "button", onclick: () => act(id, "restore") }, "Restore")));
  if (!keepOpen && !$("#detail").open) $("#detail").showModal();
}

// ---- uploads ----

async function upload(files) {
  for (const f of files) {
    const li = el("li", {}, `${f.name}: adding…`);
    $("#uploads").prepend(li);
    try {
      const r = await api("POST", "/api/books", f, { "X-Filename": encodeURIComponent(f.name), "Content-Type": "application/octet-stream" });
      li.textContent = `${f.name}: ${r.message || r.outcome}`;
    } catch (e) {
      li.textContent = `${f.name}: ${e.message}`;
    }
  }
  scheduleRefresh();
}

async function findKobo() {
  let r;
  try { r = await api("GET", "/api/volumes"); } catch (e) { toast(e.message); return; }
  if (!r.volumes.length) {
    $("#volumes").replaceChildren(el("p", { class: "muted" }, "No Kobo found. Check the cable, and tap Connect on the Kobo."));
    return;
  }
  $("#volumes").replaceChildren(...r.volumes.map((v) => {
    const ip = el("select", {}, ...r.addresses.map((a) => el("option", { value: a }, a)));
    return el("div", { class: "vol" },
      el("strong", {}, `Kobo ${v.model}`), el("span", { class: "muted" }, ` · serial ${v.serial} · firmware ${v.firmware} · ${v.root}`),
      el("div", { class: "row-actions" }, el("span", {}, "This computer's address on the Kobo's network: "), ip,
        el("button", { type: "button", class: "primary", onclick: async (e) => {
          e.target.disabled = true;
          try {
            const res = await api("POST", "/api/pair", { volume: v.root, ip: ip.value });
            $("#volumes").replaceChildren(el("div", { class: "notice" },
              el("strong", {}, "Paired. "), "Eject the Kobo, wait for the Home screen, then tap Sync.",
              ...(res.warnings || []).map((w) => el("div", { class: "muted" }, w))));
            scheduleRefresh();
          } catch (err) { toast(err.message); e.target.disabled = false; }
        } }, "Pair")));
  }));
}

document.addEventListener("DOMContentLoaded", () => {
  const drop = $("#drop");
  drop.addEventListener("dragover", (e) => { e.preventDefault(); drop.classList.add("over"); });
  drop.addEventListener("dragleave", () => drop.classList.remove("over"));
  drop.addEventListener("drop", (e) => { e.preventDefault(); drop.classList.remove("over"); upload([...e.dataTransfer.files]); });
  $("#file-input").addEventListener("change", (e) => upload([...e.target.files]));
  $("#filter").addEventListener("input", () => state && renderBooks());
  $("#find-kobo").addEventListener("click", findKobo);
  $("#detail").addEventListener("close", () => { currentBook = null; });
  const es = new EventSource("/api/events");
  es.onmessage = scheduleRefresh;
  refresh();
  setInterval(refresh, 60000);
});
