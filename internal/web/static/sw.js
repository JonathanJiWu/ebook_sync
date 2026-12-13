"use strict";
// The service worker of ebook_sync online. It does one thing. Once the app
// is installed on a phone, a book shared with it from another app (Share,
// then ebook_sync) arrives as a form posted to /share: the worker keeps the
// files in the browser's cache storage and opens the app, which adds them
// as it adds any book, with its own signed-in requests. Every other request
// goes to the server as if there were no service worker: nothing is kept
// for offline use.

const SHARE_CACHE = "ebsync-share";

self.addEventListener("install", () => self.skipWaiting());
self.addEventListener("activate", (e) => e.waitUntil(self.clients.claim()));

self.addEventListener("fetch", (e) => {
  const url = new URL(e.request.url);
  if (e.request.method === "POST" && url.origin === self.location.origin && url.pathname === "/share") {
    e.respondWith(keepShared(e.request));
  }
});

// keepShared keeps the shared files, and opens the app at /?share=ID. It
// opens /?share=none when no file came, and /?share=failed when they could
// not be kept: the app then says so.
async function keepShared(req) {
  let cache = null;
  const kept = [];
  try {
    const files = (await req.formData()).getAll("books").filter((f) => f instanceof File);
    if (!files.length) return Response.redirect("/?share=none", 303);
    cache = await caches.open(SHARE_CACHE);
    const id = `${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`;
    for (const [i, f] of files.entries()) {
      const key = `/share/${id}/${i}`;
      await cache.put(key, new Response(f, {
        headers: { "Content-Type": f.type || "application/octet-stream", "X-Filename": encodeURIComponent(f.name || "book") },
      }));
      kept.push(key);
    }
    return Response.redirect(`/?share=${id}`, 303);
  } catch {
    // Part of a share is not kept: the app asks to share it all again.
    for (const key of kept) await cache.delete(key).catch(() => {});
    return Response.redirect("/?share=failed", 303);
  }
}
