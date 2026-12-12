/* Only public offline artwork/text is stored. Never intercept API calls,
   mutations or cross-origin traffic; never cache an operator response. */
const cacheName = "cineforgarr-offline-v1";
const fallback = "/offline.html";

self.addEventListener("install", (event) => {
  event.waitUntil(caches.open(cacheName).then((cache) => cache.addAll([fallback, "/offline.css"])));
});

self.addEventListener("activate", (event) => {
  event.waitUntil(caches.keys().then((names) => Promise.all(
    names.filter((name) => name.startsWith("cineforgarr-offline-") && name !== cacheName).map((name) => caches.delete(name)),
  )));
});

self.addEventListener("fetch", (event) => {
  const { request } = event;
  if (request.method !== "GET") return;
  const url = new URL(request.url);
  if (url.origin !== self.location.origin) return;
  if (url.pathname === "/offline.css" && url.search === "" && request.destination === "style") {
    event.respondWith(caches.open(cacheName).then((cache) => cache.match("/offline.css")).then((value) => value ?? fetch(request)));
    return;
  }
  if (request.mode !== "navigate" || url.pathname === "/api" || url.pathname.startsWith("/api/")) return;
  event.respondWith(fetch(request).catch(async () =>
    (await caches.open(cacheName)).match(fallback).then((value) => value ?? Response.error()),
  ));
});
