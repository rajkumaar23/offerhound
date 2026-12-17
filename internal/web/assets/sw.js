/* offerhound service worker.
 *
 * BUMP VERSION on every UI deploy — it names the caches, and a changed
 * sw.js is what makes installed clients pick up the new shell.
 *
 * Strategy: app shell cache-first (instant open, works offline); API GETs
 * network-first with a cache fallback (stale data beats no data at the
 * register — the UI shows scrape/sync timestamps, so staleness stays
 * honest); everything else network-only.
 */
const VERSION = "v0.9.13";
const SHELL_CACHE = "oh-shell-" + VERSION;
const API_CACHE = "oh-api-" + VERSION;
const FONT_CACHE = "oh-fonts-" + VERSION;

const SHELL = [
  "/",
  "/assets/app.js",
  "/assets/app.css",
  "/assets/mascot.png",
  "/assets/manifest.webmanifest",
  "/assets/icon-192.png",
  "/assets/icon-512.png",
];

self.addEventListener("install", (e) => {
  e.waitUntil(
    caches.open(SHELL_CACHE).then((c) => c.addAll(SHELL)).then(() => self.skipWaiting())
  );
});

self.addEventListener("activate", (e) => {
  e.waitUntil(
    caches
      .keys()
      .then((keys) =>
        Promise.all(
          keys
            .filter((k) => ![SHELL_CACHE, API_CACHE, FONT_CACHE].includes(k))
            .map((k) => caches.delete(k))
        )
      )
      .then(() => self.clients.claim())
  );
});

async function cacheFirst(req, cacheName) {
  const cache = await caches.open(cacheName);
  const hit = await cache.match(req);
  if (hit) return hit;
  const res = await fetch(req);
  if (res.ok) cache.put(req, res.clone());
  return res;
}

async function networkFirst(req, cacheName) {
  const cache = await caches.open(cacheName);
  try {
    const res = await fetch(req);
    if (res.ok) cache.put(req, res.clone());
    return res;
  } catch (e) {
    const hit = await cache.match(req);
    if (hit) return hit;
    throw e;
  }
}

self.addEventListener("fetch", (e) => {
  const req = e.request;
  if (req.method !== "GET") return; // writes are never cached
  const url = new URL(req.url);
  if (url.origin !== self.location.origin) {
    // Google Fonts: cache-first so the UI keeps its type offline.
    if (/(fonts\.googleapis\.com|fonts\.gstatic\.com)/.test(url.host)) {
      e.respondWith(cacheFirst(req, FONT_CACHE));
    }
    return;
  }
  // Data the UI needs offline: search results + source/wallet metadata.
  // Ephemeral polling (/api/human*) is deliberately excluded.
  if (/^\/api\/(search|sources|banks|users)(\/|\?|$)/.test(url.pathname)) {
    e.respondWith(networkFirst(req, API_CACHE));
    return;
  }
  // App shell.
  e.respondWith(cacheFirst(req, SHELL_CACHE));
});