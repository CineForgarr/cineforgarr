// Bootstrap a brand-new loopback-only showcase. Never point this at an
// existing demo. The caller supplies a fresh randomly generated test login.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

const [base, setupLog] = process.argv.slice(2);
assert.match(base, /^http:\/\/127\.0\.0\.1:\d+$/);
const password = process.env.FORGE_DEMO_TEST_PASSWORD;
assert.ok(password?.length >= 16, "Supply a newly generated demo-only test password");
let cookie = "", csrf = "";
async function call(method, path, body, expected = 200) {
  const r = await fetch(base + "/api/v1" + path, {
    method, headers: { "Content-Type": "application/json", Origin: base, ...(cookie && { Cookie: cookie }), ...(csrf && { "X-CSRF-Token": csrf }) },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  assert.equal(r.status, expected, `${method} ${path}`);
  const headers = r.headers.getSetCookie();
  if (headers.length) cookie = headers[0].split(";")[0];
  return r.status === 204 ? undefined : r.json();
}
const status = await call("GET", "/status");
assert.equal(status.configured, false, "Refusing to modify an existing deployment");
const token = readFileSync(setupLog, "utf8").match(/enter setup token (\S+)/)?.[1];
assert.ok(token, "No bootstrap token for the new test deployment");
const login = { username: "forge-review", password };
await call("POST", "/setup", { ...login, token }, 201);
csrf = (await call("POST", "/session", login)).csrf;
assert.equal((await call("GET", "/status")).fixture_acquisition, true);
for (let index = 1; index <= 6; index++) {
  await call("POST", "/movies", { id: 910000 + index, profile: "fixture-hd", monitored: false }, 201);
}
for (let index = 1; index <= 3; index++) {
  await call("POST", "/series", { id: 920000 + index, profile: "fixture-hd", monitoring: { mode: "none" } }, 201);
}
const titles = [
  ["movie", 910001, "The Ashen Crown", 2024, 7.8, 650],
  ["movie", 910007, "High Desert", 2024, 7.6, 620],
  ["movie", 910008, "Hollow Pines", 2023, 7.1, 470],
  ["movie", 910009, "Lantern Street", 2024, 7.9, 880],
  ["movie", 910010, "The Last Cartographer", 2025, 6.0, 220],
  ["series", 920004, "Harbor Lights", 2024, 8.1, 400],
  ["series", 920005, "Northline", 2024, 7.2, 210],
];
await call("PUT", "/discovery/lists/forge-picks", { document: JSON.stringify(titles.map(([media, tmdb_id, title, year, rating, votes]) =>
  ({ media, tmdb_id, title, year, rating, votes }))) });
const defaultRule = { profile: "fixture-hd", root: "fixture", sources: ["list:forge-picks"], max_per_day: 4, max_per_week: 10, priority: 10 };
for (const rule of [
  { key: "weekend-movies", label: "Weekend movie picks", media: "movie", min_rating: 7, enabled: true },
  { key: "ongoing-series", label: "New episodes to follow", media: "series", series_monitor: "future", enabled: true },
  { key: "rewatch", label: "Rewatch collection", media: "movie", enabled: false },
]) await call("PUT", "/discovery/rules/" + rule.key, { ...defaultRule, ...rule });
await call("PUT", "/autopilot/mode", { mode: "assisted", confirm: true }, 204);
await call("POST", "/discovery/run");
const proposals = await call("GET", "/autopilot/proposals");
assert.ok(proposals.length >= 2, "Fixture must have multiple reviewable proposals");
console.log(`Seeded 9 library titles, 3 rules and ${proposals.length} reviewable proposals.`);
