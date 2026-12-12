// Real-data beginner flow for plug-and-play Autopilot, driven by real input
// (Playwright click / press / pressSequentially) on WebKit and Chrome at
// iPhone, iPad and desktop sizes, against an isolated loopback instance
// started with CF_DISCOVERY_CONFIG (real read-only TMDB, MDBList and Simkl)
// and fixture acquisition (nothing is ever downloaded). Backend state is
// checked through a separate API session; each run resets sources and
// presets first. Provider traffic is read-only and small (about 25 TMDB
// requests and 1 MDBList request per run).
//
//   PW_CORE=/path/to/node_modules/playwright-core \
//   node real-discovery.mjs http://127.0.0.1:8194 <password-file> <outdir> <setup-log>
import assert from "node:assert/strict";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { pathToFileURL } from "node:url";

const [base, pwFile, out, setupLog] = process.argv.slice(2);
assert.match(base, /^http:\/\/127\.0\.0\.1:819[2-9]$/, "isolated loopback test instance only");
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
  assert.ok(token, "setup token not found in the test instance log");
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
const thrillers = (await api("GET", "/autopilot/curator?q=thrill&media=movie")).json?.[0];
assert.ok(thrillers, "no thriller collection");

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
let lastRun = "";
for (const e of Object.keys(engines)) for (const s of Object.keys(sizes)) if (!only.length || only.includes(`${e}-${s}`)) lastRun = `${e}-${s}`;

// Posters must come from image.tmdb.org and actually load under the CSP.
const postersLoaded = (page, scope) => page.waitForFunction((sel) => {
  const imgs = [...document.querySelectorAll(`${sel} .fg-title-strip img`)];
  // Loaded and actually visible: a rendered poster is at least 100px tall.
  return imgs.length > 0 && imgs.every((i) => i.src.startsWith("https://image.tmdb.org/t/p/w185/")) &&
    imgs.some((i) => i.complete && i.naturalWidth > 0 && i.getBoundingClientRect().height >= 100);
}, scope, { timeout: 15000 });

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
      page.setDefaultTimeout(12000);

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
      await step("connections say what is real", async () => {
        const conn = page.locator("details.fg-providers", { hasText: "Connections and supported sources" });
        await conn.locator("summary").click();
        const state = async (name) => (await conn.locator("li", { has: page.locator("strong", { hasText: new RegExp(`^${name}$`) }) }).locator(".cf-tag").first().innerText()).trim();
        for (const [name, want] of [["TMDB", "Connected"], ["Curator", "Connected"], ["MDBList", "Connected"], ["Simkl", "Connected"], ["Trakt", "Needs setup"], ["IMDb", "Not supported"]]) {
          assert.equal(await state(name), want, `${name} state`);
        }
        await conn.getByText(/live read-only check on 2026-12-09/).first().waitFor();
        assert.equal(await page.locator(".cf-tag", { hasText: /^Simulated$/ }).count(), 0, "a Simulated tag is shown with real providers");
        await shot("connections");
        await conn.locator("summary").click();
      });
      await step("no horizontal overflow", async () => {
        assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth + 1), false);
        await shot("autopilot-top");
      });
      await step("apply the Founder preset from its preview", async () => {
        await page.getByRole("button", { name: "Preview Founder preset" }).click();
        const dialog = page.getByRole("dialog");
        await dialog.getByText("1080p → 2160p → 720p").waitFor();
        await dialog.getByText("CAM, telesync, DVD and 3D releases", { exact: true }).waitFor();
        await dialog.getByRole("button", { name: "Use Founder" }).click();
        await dialog.waitFor({ state: "detached" });
        const s = await sources();
        assert.equal(s.length, 4);
        assert.ok(s.every((x) => x.profile === "founder-hq" && x.state === "ready"), JSON.stringify(s.map((x) => [x.feed.key, x.state])));
        await page.getByText("In use").first().waitFor();
      });
      await step("streaming services come from TMDB for the region", async () => {
        await page.locator("#svc-region").selectOption("GB");
        const gb = page.getByRole("list", { name: "Streaming services in GB" });
        await gb.waitFor();
        await gb.locator("li", { hasText: "Hulu" }).getByText("Not available in GB").waitFor();
        await gb.getByRole("switch", { name: "Netflix movies" }).click();
        await page.waitForTimeout(500);
        assert.ok((await source("svc-netflix-gb-movies"))?.feed.enabled, "Netflix GB movies not subscribed");
        await gb.scrollIntoViewIfNeeded();
        await shot("services-gb");
        await page.locator("#svc-region").selectOption("JP");
        const jp = page.getByRole("list", { name: "Streaming services in JP" });
        await jp.locator("li", { hasText: "Peacock" }).getByText("Not available in JP").waitFor();
        await page.locator("#svc-region").selectOption("US");
        await page.getByRole("list", { name: "Streaming services in US" }).locator("li", { hasText: "Peacock" }).getByRole("switch", { name: "Peacock movies" }).waitFor();
      });
      await step("Simkl and Trakt charts show their real state", async () => {
        const sec = page.locator("section", { has: page.getByRole("heading", { name: "Popular and trending" }) });
        await sec.getByRole("radio", { name: "Series" }).click();
        await sec.locator("li", { hasText: "Simkl Trending series" }).first().getByText("Connected").waitFor();
        await sec.locator("li", { hasText: "Trakt trending series" }).first().getByText("Needs setup").waitFor();
        await sec.getByRole("switch", { name: /Follow Simkl Trending series/ }).first().click();
        await page.waitForTimeout(500);
        assert.ok((await sources()).some((x) => x.feed.kind === "simkl.trending" && x.feed.media === "series" && x.feed.enabled), "Simkl series not followed");
      });
      await step("preview a Curator collection with real TMDB posters", async () => {
        const q = page.locator("#curator-q");
        await q.click();
        await q.pressSequentially("thrill");
        const card = page.locator("li.fg-curator", { hasText: thrillers.title });
        await card.getByRole("button", { name: `Preview titles in ${thrillers.title}` }).click();
        await card.getByRole("list", { name: `Titles in ${thrillers.title}` }).waitFor();
        await postersLoaded(page, "li.fg-curator");
        await card.getByText("Posters and details from TMDB.").waitFor();
        await card.scrollIntoViewIfNeeded();
        await shot("curator-posters");
        await card.getByRole("button", { name: `Follow ${thrillers.title}` }).click();
        await page.waitForTimeout(500);
        assert.ok((await source(`curator-${thrillers.key}`))?.feed.enabled, "collection not followed");
      });
      const paste = async (address) => {
        const u = page.locator("#list-url");
        await u.click();
        await page.keyboard.press(engineName === "webkit" ? "Meta+A" : "ControlOrMeta+A");
        await page.keyboard.press("Backspace");
        await u.pressSequentially(address);
        await page.getByRole("button", { name: "Check list" }).click();
      };
      await step("an IMDb list is explained, not scraped", async () => {
        await paste("https://www.imdb.com/list/ls055592025/");
        const pv = page.locator(".fg-url-preview");
        await pv.getByText("Not supported").waitFor();
        await pv.getByText(/does not scrape/).waitFor();
        assert.equal(await page.getByRole("button", { name: "Add this list" }).count(), 0);
      });
      await step("paste, preview and add a public TMDB list", async () => {
        await paste("https://www.themoviedb.org/list/8706088");
        await page.getByRole("list", { name: "First titles in this list" }).waitFor();
        await postersLoaded(page, ".fg-url-preview");
        await page.locator(".fg-url-preview").scrollIntoViewIfNeeded();
        await shot("tmdb-list-preview");
        await page.getByRole("button", { name: "Add this list" }).click();
        await page.waitForTimeout(500);
        assert.ok(await source("tmdb-8706088-m"), "TMDB list not added");
      });
      await step("paste, preview and add a public MDBList list", async () => {
        await paste("https://mdblist.com/lists/linaspurinis/top-watched-movies-of-the-week");
        const pv = page.locator(".fg-url-preview");
        await pv.getByText("Connected").waitFor();
        const strip = page.getByRole("list", { name: "First titles in this list" });
        await strip.waitFor();
        assert.ok((await strip.locator("li").count()) >= 5, "MDBList preview has too few titles");
        await shot("mdblist-preview");
        await page.getByRole("button", { name: "Add this list" }).click();
        await page.waitForTimeout(500);
        assert.ok((await sources()).some((x) => x.feed.kind === "mdblist.list"), "MDBList list not added");
      });
      await step("one discovery preview reads every real source with provenance", async () => {
        const rep = (await api("POST", "/discovery/preview")).json;
        const feeds = rep.sources.filter((s) => s.source.startsWith("feed:"));
        assert.ok(feeds.length >= 8, `only ${feeds.length} feeds read`);
        assert.ok(feeds.every((s) => !s.error && s.items > 0), JSON.stringify(feeds));
        // Titles that came only from the real feeds must be real TMDB titles
        // (the fixture instance also has its own built-in lists).
        const fromFeeds = rep.decisions.filter((d) => (d.sources ?? []).length && d.sources.every((p) => p.source.startsWith("feed:")));
        assert.ok(fromFeeds.length >= 40, `only ${fromFeeds.length} titles from feeds`);
        // Real TMDB IDs can coincide with the fixture catalog's IDs; the
        // titles must still be the real ones, never the synthetic names.
        const fictional = fromFeeds.filter((d) => /^Fixture /.test(d.title));
        assert.equal(fictional.length, 0, `fixture titles from real feeds: ${fictional.map((d) => d.title).join(", ")}`);
        const shared = fromFeeds.filter((d) => d.sources.length > 1).length;
        check(`${run}: provenance`, true, `${fromFeeds.length} titles from feeds, ${shared} found by more than one source; other sources: ${rep.sources.filter((s) => !s.source.startsWith("feed:")).map((s) => s.source).join(", ") || "none"}`);
      });
      if (run === lastRun) {
        await step("an autonomous discovery run adds real titles without downloading", async () => {
          const before = new Set(((await api("GET", "/movies")).json ?? []).map((m) => m.tmdb_id));
          const sw = await api("PUT", "/autopilot/mode", { mode: "autonomous", confirm: true });
          assert.ok([200, 204].includes(sw.status), `could not switch to autonomous: ${sw.status} ${JSON.stringify(sw.json)}`);
          try {
            const rep = (await api("POST", "/discovery/run")).json;
            assert.ok(rep.unique_candidates > 0, "no candidates");
            const admitted = rep.decisions.filter((d) => d.outcome === "admitted");
            assert.ok(admitted.length > 0, `nothing admitted: ${JSON.stringify(rep.counts)}`);
            await page.waitForTimeout(4000);
            const movies = (await api("GET", "/movies")).json ?? [];
            const added = movies.filter((m) => !before.has(m.tmdb_id));
            assert.ok(added.length > 0, "admitted movies not in the library");
            assert.ok(added.every((m) => !/^Fixture /.test(m.title)), "a fixture title was added");
            const queue = JSON.stringify((await api("GET", "/queue")).json ?? []);
            assert.ok(!added.some((m) => queue.includes(`"${m.title}"`)), "a real title reached the download queue");
            check(`${run}: discovery run counts`, true, `${JSON.stringify(rep.counts)}; added ${added.length} movies, e.g. ${added.slice(0, 3).map((m) => m.title).join("; ")}`);
          } finally {
            await api("PUT", "/autopilot/mode", { mode: "shadow" });
          }
        });
      }
      await step("undo the Founder preset, keeping later edits", async () => {
        await page.getByText("Preset history").click();
        await page.getByRole("button", { name: /^Undo founder preset/ }).click();
        await page.waitForTimeout(600);
        const s = await sources();
        assert.ok(!s.some((x) => x.feed.origin.startsWith("preset:")), "founder sources survived undo");
        assert.ok(s.some((x) => x.feed.key === "svc-netflix-gb-movies"), "operator source lost on undo");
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
