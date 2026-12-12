// Beginner-flow acceptance for plug-and-play Autopilot, driven by real input
// (Playwright click / press / pressSequentially) on WebKit and Chrome at
// iPhone, iPad and desktop sizes. Runs only against an isolated loopback
// fixture demo with the showcase catalog; backend state is checked through
// a separate API session. Each run resets sources and presets first.
//
//   PW_CORE=/path/to/node_modules/playwright-core \
//   node autopilot-sources.mjs http://127.0.0.1:8192 <password-file> <outdir> [setup-log]
import assert from "node:assert/strict";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { pathToFileURL } from "node:url";

const [base, pwFile, out, setupLog] = process.argv.slice(2);
assert.match(base, /^(http:\/\/127\.0\.0\.1:819[2-9]|https:\/\/[a-z0-9-]+\.tail[0-9a-f]+\.ts\.net:919[2-9])$/, "isolated Autopilot alpha demo only");
const pw = await import(pathToFileURL(join(process.env.PW_CORE, "index.js")).href);
const { webkit, chromium } = pw.default ?? pw;
const password = readFileSync(pwFile, "utf8").trim();
const username = "forge-tester";
mkdirSync(out, { recursive: true });
const results = [];
const check = (name, ok, detail = "") => {
  results.push({ name, ok: !!ok, detail });
  console.log(`${ok ? "PASS" : "FAIL"} ${name}${detail ? " — " + detail : ""}`);
};

/* ---------- API session (state checks and reset only) ---------- */
let cookie = "", csrf = "";
async function api(method, path, body) {
  const r = await fetch(base + "/api/v1" + path, { method, headers: { "Content-Type": "application/json", Origin: base,
    ...(cookie && { Cookie: cookie }), ...(csrf && { "X-CSRF-Token": csrf }) }, body: body === undefined ? undefined : JSON.stringify(body) });
  for (const h of r.headers.getSetCookie()) cookie = h.split(";")[0];
  const t = await r.text(); let j; try { j = JSON.parse(t); } catch { j = null; }
  return { status: r.status, json: j };
}
const status = (await api("GET", "/status")).json;
if (!status.configured) {
  const token = /setup token (\S+)/.exec(readFileSync(setupLog, "utf8"))?.[1];
  assert.ok(token, "setup token not found in the demo log");
  assert.equal((await api("POST", "/setup", { token, username, password })).status, 201);
}
const session = await api("POST", "/session", { username, password });
assert.equal(session.status, 200, "API sign-in failed");
csrf = session.json.csrf;

async function reset() {
  for (const a of (await api("GET", "/autopilot/library-presets/history")).json ?? []) {
    if (!a.rolled_back_at) await api("POST", `/autopilot/library-presets/history/${a.id}/rollback`);
  }
  for (const s of (await api("GET", "/autopilot/sources")).json ?? []) await api("DELETE", `/autopilot/sources/${s.feed.key}`);
}
const sources = async () => (await api("GET", "/autopilot/sources")).json ?? [];
const source = async (key) => (await sources()).find((s) => s.feed.key === key);

/* ---------- browser runs ---------- */
const sizes = {
  iphone: { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true, deviceScaleFactor: 3 },
  ipad: { viewport: { width: 820, height: 1180 }, isMobile: true, hasTouch: true, deviceScaleFactor: 2 },
  desktop: { viewport: { width: 1440, height: 900 } },
};
const engines = {
  webkit: () => webkit.launch(),
  chrome: () => chromium.launch({ executablePath: "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome", args: ["--disable-background-networking", "--no-first-run"] }),
};
const only = (process.env.RUNS ?? "").split(",").filter(Boolean);

for (const [engineName, launch] of Object.entries(engines)) {
  if (only.length && !only.some((r) => r.startsWith(engineName + "-"))) continue;
  const browser = await launch();
  try {
    for (const [sizeName, opts] of Object.entries(sizes)) {
      const run = `${engineName}-${sizeName}`;
      if (only.length && !only.includes(run)) continue;
      await reset();
      const ctx = await browser.newContext({ ...opts, baseURL: base, reducedMotion: "reduce" });
      const page = await ctx.newPage();
      const errors = [];
      let current = "";
      page.on("pageerror", (e) => errors.push(`[${current}] ${e}`));
      page.on("console", (m) => { if (m.type() === "error" && !/status of 40[49]/.test(m.text())) errors.push(`[${current}] ${m.text().slice(0, 90)}`); });
      // Playwright's WebKit screenshot injects a stylesheet that the app's
      // CSP refuses; only that message, raised by our own screenshot, is
      // discarded. Every other console error still fails the run.
      const shot = async (name) => {
        const before = errors.length;
        await page.screenshot({ path: join(out, `${run}-${name}.png`), fullPage: false, caret: "initial", animations: "allow" });
        await page.waitForTimeout(150);
        const added = errors.splice(before).filter((e) => !e.includes("Refused to apply a stylesheet because its hash"));
        errors.push(...added);
      };
      const step = async (name, fn) => {
        current = name;
        try { await fn(); check(`${run}: ${name}`, true); }
        catch (e) { check(`${run}: ${name}`, false, String(e.message ?? e).split("\n")[0]); await shot(`fail-${name.replace(/\W+/g, "-")}`).catch(() => {}); }
      };
      page.setDefaultTimeout(8000);

      await step("sign in with the keyboard", async () => {
        await page.goto("/");
        await page.locator("#user").click();
        await page.locator("#user").pressSequentially(username);
        await page.locator("#pw").click();
        await page.locator("#pw").pressSequentially(password);
        await page.keyboard.press("Enter");
        const nav = page.getByRole("navigation", { name: "Primary" }).filter({ visible: true }).getByRole("link", { name: /^Autopilot/ });
        await nav.first().waitFor();
        await nav.first().click();
        await page.getByRole("heading", { name: "Start from a library preset" }).waitFor();
      });
      await step("no horizontal overflow", async () => {
        const overflow = await page.evaluate(() => document.documentElement.scrollWidth > innerWidth + 1);
        assert.equal(overflow, false);
        await shot("autopilot-top");
      });
      await step("apply the Founder preset from its preview", async () => {
        await page.getByRole("button", { name: "Preview Founder preset" }).click();
        const dialog = page.getByRole("dialog");
        await dialog.getByText("1080p → 2160p → 720p").waitFor();
        await dialog.getByText("CAM, telesync, DVD and 3D releases", { exact: true }).waitFor();
        await dialog.getByText(/new sources with their own daily and weekly limits/).waitFor();
        await shot("founder-preview");
        await dialog.getByRole("button", { name: "Use Founder" }).click();
        await dialog.waitFor({ state: "detached" });
        const presets = (await api("GET", "/autopilot/library-presets")).json;
        assert.ok(presets.find((p) => p.key === "founder").active, "founder not active");
        const s = await sources();
        assert.equal(s.length, 4);
        assert.ok(s.every((x) => x.profile === "founder-hq" && x.state === "simulated"));
        await page.getByText("In use").first().waitFor();
      });
      await step("streaming services follow the region", async () => {
        await page.locator("#svc-region").selectOption("GB");
        const list = page.getByRole("list", { name: "Streaming services in GB" });
        await list.waitFor();
        await list.locator("li", { hasText: "Hulu" }).getByText("Not available in GB").waitFor();
        await list.getByRole("switch", { name: "BritBox movies" }).click();
        await page.waitForTimeout(400);
        const f = await source("svc-britbox-gb-movies");
        assert.ok(f?.feed.enabled, "BritBox movies not subscribed");
        assert.equal(await list.getByRole("switch", { name: "BritBox movies" }).getAttribute("aria-checked"), "true");
        await list.scrollIntoViewIfNeeded();
        await shot("services-gb");
      });
      await step("follow a series chart", async () => {
        const sec = page.locator("section", { has: page.getByRole("heading", { name: "Popular and trending" }) });
        await sec.getByRole("radio", { name: "Series" }).click();
        await sec.getByRole("switch", { name: "Follow Top rated series" }).click();
        await page.waitForTimeout(400);
        assert.ok((await source("tmdb-top-series"))?.feed.enabled, "top rated series not subscribed");
        await sec.getByText("Simkl Trending series").first().waitFor();
        await sec.locator("li", { hasText: "Simkl Trending series" }).getByText("Needs setup").waitFor();
      });
      await step("search and follow a Curator collection", async () => {
        const q = page.locator("#curator-q");
        await q.click();
        await q.pressSequentially("crime");
        await page.getByRole("button", { name: "Follow Crime stories" }).click();
        await page.waitForTimeout(400);
        assert.ok((await source("curator-crime-classics"))?.feed.enabled, "collection not followed");
        await page.locator("li", { hasText: "Crime stories" }).getByText("Following").first().waitFor();
        await shot("curator");
      });
      await step("an IMDb list is explained, not scraped", async () => {
        const u = page.locator("#list-url");
        await u.click();
        await u.pressSequentially("https://www.imdb.com/list/ls055592025/");
        await page.getByRole("button", { name: "Check list" }).click();
        const pv = page.locator(".fg-url-preview");
        await pv.getByText("Not supported").waitFor();
        await pv.getByText(/does not scrape/).waitFor();
        assert.equal(await page.getByRole("button", { name: "Add this list" }).count(), 0);
      });
      await step("paste, preview and add a TMDB list", async () => {
        const u = page.locator("#list-url");
        await u.click();
        await page.keyboard.press(engineName === "webkit" ? "Meta+A" : "ControlOrMeta+A");
        await page.keyboard.press("Backspace");
        await u.pressSequentially("https://www.themoviedb.org/list/8100001-forge-picks");
        await page.getByRole("button", { name: "Check list" }).click();
        await page.getByText("First titles in this list:").waitFor();
        await shot("list-preview");
        await page.getByRole("button", { name: "Add this list" }).click();
        await page.waitForTimeout(400);
        assert.ok(await source("tmdb-8100001-m"), "pasted list not added");
      });
      await step("edit a source's limits", async () => {
        await page.getByRole("button", { name: "Settings for Top rated series" }).click();
        const form = page.getByRole("form", { name: "Settings for Top rated series" });
        const perDay = form.getByLabel("New titles per day");
        await perDay.click();
        await page.keyboard.press(engineName === "webkit" ? "Meta+A" : "ControlOrMeta+A");
        await page.keyboard.press("Backspace");
        await perDay.pressSequentially("1");
        const perWeek = form.getByLabel("New titles per week");
        await perWeek.click();
        await page.keyboard.press(engineName === "webkit" ? "Meta+A" : "ControlOrMeta+A");
        await page.keyboard.press("Backspace");
        await perWeek.pressSequentially("2");
        await shot("source-settings");
        await form.getByRole("button", { name: "Save" }).click();
        await form.waitFor({ state: "detached" });
        const f = await source("tmdb-top-series");
        assert.equal(f.feed.max_per_day, 1);
        assert.equal(f.feed.max_per_week, 2);
      });
      await step("remove a source but keep its titles", async () => {
        const before = (await api("GET", "/movies")).json.length;
        await page.getByRole("button", { name: /^Remove TMDB list 8100001/ }).click();
        const dialog = page.getByRole("dialog");
        await dialog.getByText("Titles it already added stay in your library").waitFor();
        await dialog.getByRole("button", { name: "Remove source" }).click();
        await dialog.waitFor({ state: "detached" });
        assert.equal(await source("tmdb-8100001-m"), undefined);
        assert.equal((await api("GET", "/movies")).json.length, before);
      });
      await step("one discovery preview reads every source with provenance", async () => {
        const rep = (await api("POST", "/discovery/preview")).json;
        const feeds = rep.sources.filter((s) => s.source.startsWith("feed:"));
        assert.ok(feeds.length >= 6, `only ${feeds.length} feeds read`);
        assert.ok(feeds.every((s) => !s.error && s.items > 0), JSON.stringify(feeds));
        assert.ok(rep.decisions.some((d) => (d.sources ?? []).length > 1), "no title carried provenance from two sources");
      });
      await step("undo the Founder preset, keeping later edits", async () => {
        await page.getByText("Preset history").click();
        await page.getByRole("button", { name: /^Undo founder preset/ }).click();
        await page.waitForTimeout(500);
        const s = await sources();
        assert.ok(!s.some((x) => x.feed.origin.startsWith("preset:")), "founder sources survived undo");
        assert.ok(s.some((x) => x.feed.key === "svc-britbox-gb-movies"), "operator source lost on undo");
        const presets = (await api("GET", "/autopilot/library-presets")).json;
        assert.ok(!presets.some((p) => p.active));
        await shot("after-undo");
      });
      await step("no script errors", async () => { assert.equal(errors.length, 0, errors.join(" | ").replace(/\n/g, " ")); });
      await ctx.close();
    }
  } finally {
    await browser.close();
  }
}
await reset();
writeFileSync(join(out, "results.json"), JSON.stringify(results, null, 2));
const failed = results.filter((r) => !r.ok);
console.log(`\n${results.length - failed.length}/${results.length} checks passed`);
process.exit(failed.length ? 1 : 0);
