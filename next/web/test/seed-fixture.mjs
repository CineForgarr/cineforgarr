// Seed a new, isolated operator through the same guarded API as the web UI.
// No provider, password, browser cookie, or setup token is written or printed here.
import { readFileSync } from "node:fs";

const base = new URL(process.argv[2] ?? "http://127.0.0.1:8185");
if (base.protocol !== "http:" || base.hostname !== "127.0.0.1" || base.pathname !== "/" || base.username || base.password || base.search || base.hash) {
  throw new Error("Use a literal loopback operator base URL");
}
const password = process.env.CF_DEMO_PASSWORD;
if (!password || password.length < 12) throw new Error("Provide an isolated demo password via CF_DEMO_PASSWORD");
const username = "demo-operator";
let csrf = "";
const cookies = new Map();
async function call(method, path, body, expected = 200) {
  const response = await fetch(new URL("/api/v1" + path, base), {
    method,
    redirect: "error",
    headers: {
      "Content-Type": "application/json",
      ...(cookies.size ? { Cookie: [...cookies.values()].join("; ") } : {}),
      ...(csrf ? { "X-CSRF-Token": csrf } : {}),
    },
    body: body === undefined ? undefined : JSON.stringify(body),
    signal: AbortSignal.timeout(5000),
  });
  if (response.status !== expected) throw new Error(`${method} ${path}: expected ${expected}, received ${response.status}`);
  for (const header of response.headers.getSetCookie()) {
    const pair = header.split(";")[0];
    cookies.set(pair.split("=")[0], pair);
  }
  return response.status === 204 ? undefined : response.json();
}

const status = await call("GET", "/status");
if (status.configured || !status.fixture_acquisition) throw new Error("Seed only a new, explicitly enabled synthetic runtime");
const token = readFileSync(0, "utf8").trim();
if (!token) throw new Error("Pass the fresh local setup token on stdin");
await call("POST", "/setup", { token, username, password }, 201);
({ csrf } = await call("POST", "/session", { username, password }));
await call("POST", "/indexers", {
  key: "demo-newznab", label: "Synthetic Newznab", endpoint: new URL("/fixtures/newznab", base).href,
  credential: "synthetic-only", daily_request_limit: 50, movie_search: true, tv_search: true,
}, 201);
const probe = await call("POST", "/indexers/demo-newznab/test");
if (probe.outcome !== "ok") throw new Error("Synthetic indexer probe failed");
await call("POST", "/indexers/demo-newznab/enabled", { enabled: true }, 204);
for (const id of [900001, 900004]) await call("POST", "/movies", { id, profile: "fixture-hd", monitored: id === 900001 }, 201);
for (const id of [900002, 900003]) await call("POST", "/series", { id, profile: "fixture-hd", monitoring: { mode: id === 900002 ? "all" : "none", include_specials: false } }, 201);
await call("PUT", "/discovery/lists/demo-picks", { document: "movie,900001,Fixture Forge Movie,2024\nseries,900003,Fixture Citadel Series\n" });
await call("PUT", "/discovery/rules/demo-picks", {
  key: "demo-picks", label: "Synthetic watch list", enabled: true, priority: 10, media: "movie", sources: ["list:demo-picks"],
  max_per_day: 2, max_per_week: 4, profile: "fixture-hd", root: "fixture",
});
await call("PUT", "/discovery/goals", { max_movies: 12, max_series: 8, max_admissions_per_day: 2 });
await call("POST", "/discovery/preview");
const draft = await call("PUT", "/onboarding/review", { confirm: true, plan: { mode: "autopilot", storage: "virtual", library: "fresh", discovery: "lists" } });
await call("POST", "/onboarding/activate", { confirm: true, revision: draft.review.revision, expected_mode: draft.mode });
await call("POST", "/autopilot/run");
await call("DELETE", "/session", undefined, 204);
console.log("Seeded isolated synthetic movies, series, indexer, discovery and Autopilot configuration.");
