import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import test from "node:test";
import vm from "node:vm";

const get = (file) => readFile(new URL(`../public/${file}`, import.meta.url));
const source = (await get("worker.js")).toString();
const origin = "https://cineforgarr.test";

function harness(offline = false) {
  const listeners = new Map();
  const touched = [];
  const storage = {
    addAll(paths) { touched.push(["precache", [...paths]]); },
    match(path) {
      touched.push(["read", path]);
      return Promise.resolve(new Response(path === "/offline.html" ? "Public fallback" : "Public stylesheet"));
    },
  };
  vm.runInNewContext(source, {
    URL,
    Response,
    self: { location: { origin }, addEventListener: (key, value) => listeners.set(key, value) },
    caches: {
      open: async () => storage,
      keys: async () => ["cineforgarr-offline-v0", "cineforgarr-offline-v1", "other-app"],
      delete: async (name) => touched.push(["delete", name]),
    },
    fetch: async ({ url }) => {
      touched.push(["network", url]);
      if (offline) throw new Error("offline");
      return new Response("Origin response");
    },
  });
  const lifecycle = (phase) => {
    let work;
    listeners.get(phase)({ waitUntil: (promise) => { work = promise; } });
    return work;
  };
  const request = (url, mode = "navigate", method = "GET", destination = "") => {
    let work;
    listeners.get("fetch")({
      request: { url, mode, method, destination },
      respondWith: (promise) => { work = promise; },
    });
    return work;
  };
  return { lifecycle, request, touched };
}

test("install stores only the public offline page and stylesheet", async () => {
  const h = harness();
  await h.lifecycle("install");
  await h.lifecycle("activate");
  assert.deepEqual(h.touched, [
    ["precache", ["/offline.html", "/offline.css"]],
    ["delete", "cineforgarr-offline-v0"],
  ]);
});

test("API, mutations, operator subresources and cross-origin requests are never intercepted", () => {
  const h = harness(true);
  assert.equal(h.request(`${origin}/api`), undefined);
  assert.equal(h.request(`${origin}/api/v1/status`), undefined);
  assert.equal(h.request(`${origin}/movies`, "navigate", "POST"), undefined);
  assert.equal(h.request(`${origin}/assets/app.js`, "cors"), undefined);
  assert.equal(h.request("https://other.test/movies"), undefined);
  assert.deepEqual(h.touched, []);
});

test("navigation is network first and falls back without storing operator responses", async () => {
  const online = harness();
  assert.equal(await (await online.request(`${origin}/movies/42`)).text(), "Origin response");
  assert.deepEqual(online.touched, [["network", `${origin}/movies/42`]]);
  const offline = harness(true);
  assert.equal(await (await offline.request(`${origin}/movies/42`)).text(), "Public fallback");
  assert.equal(await (await offline.request(`${origin}/offline.css`, "no-cors", "GET", "style")).text(), "Public stylesheet");
  assert.deepEqual(offline.touched, [["network", `${origin}/movies/42`], ["read", "/offline.html"], ["read", "/offline.css"]]);
});

test("manifest points to correctly sized bundled PNGs", async () => {
  const manifest = JSON.parse((await get("manifest.webmanifest")).toString());
  assert.equal(manifest.scope, "/");
  assert.equal(manifest.start_url, "/");
  assert.equal(manifest.display, "standalone");
  assert.deepEqual(manifest.icons.map(({ sizes }) => sizes), ["192x192", "512x512"]);
  for (const icon of manifest.icons) {
    const bytes = await get(icon.src.slice(1));
    assert.equal(bytes.toString("ascii", 12, 16), "IHDR");
    assert.equal(`${bytes.readUInt32BE(16)}x${bytes.readUInt32BE(20)}`, icon.sizes);
  }
});
