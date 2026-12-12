// Real-input checks for the five-section forge interface (Home, Library,
// Discover, Activity, Settings) against the isolated showcase demo. Taps on
// touch profiles, clicks on desktop, typed text everywhere. Every change is
// confirmed through a separate API session and put back at the end.
//
//   PW_CORE=/path/to/node_modules/playwright-core/index.mjs \
//   node forge.mjs <tailnet-base> <password-file> <outdir> <webkit|chrome> <iphone|ipad|desktop>
//
// Synthetic demo only: fictional titles and simulated services. The password
// is read from an owner-only file and never printed. Native <select> pickers
// cannot be opened by automation, so choices there use selectOption.
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";

const [base, pwFile, out, engine, size] = process.argv.slice(2);
if (!/^https:\/\/[a-z0-9-]+\.tail[0-9a-f]+\.ts\.net:\d{4}$/.test(base)) throw new Error("tailnet base required");
const { webkit, chromium, devices } = await import(process.env.PW_CORE ?? "playwright-core");
const password = readFileSync(pwFile, "utf8").trim();
mkdirSync(out, { recursive: true });
const tag = `${engine}-${size}`;
const results = [];
const check = (name, ok, detail = "") => { results.push({ name, ok: !!ok, detail: String(detail) }); console.log(`${ok ? "PASS" : "FAIL"} ${tag} ${name}${detail ? " — " + detail : ""}`); };

let cookie = "", csrf = "";
async function api(method, path, body) {
  const r = await fetch(base + "/api/v1" + path, { method, headers: { "Content-Type": "application/json", Origin: base, ...(cookie && { Cookie: cookie }), ...(csrf && { "X-CSRF-Token": csrf }) }, body: body === undefined ? undefined : JSON.stringify(body) });
  for (const h of r.headers.getSetCookie()) cookie = h.split(";")[0];
  const t = await r.text(); let j; try { j = JSON.parse(t); } catch { j = null; }
  return { status: r.status, json: j };
}
csrf = (await api("POST", "/session", { username: "demo-operator", password })).json.csrf;
const orig = {
  prefs: (await api("GET", "/preferences")).json,
  mode: (await api("GET", "/autopilot")).json.mode,
  movies: (await api("GET", "/movies")).json,
  wolves: (await api("GET", "/series/920003")).json?.monitoring,
  exclusions: (await api("GET", "/discovery/exclusions")).json ?? [],
};

const profiles = {
  iphone: { ...devices["iPhone 13"] },
  ipad: { ...devices["iPad (gen 7)"] },
  desktop: { viewport: { width: 1366, height: 900 }, deviceScaleFactor: 1, isMobile: false, hasTouch: false },
};
const touch = size !== "desktop";
const phone = size === "iphone";
const browser = engine === "webkit" ? await webkit.launch() : await chromium.launch({ channel: "chrome", headless: true });
const ctx = await browser.newContext({ ...profiles[size], ...(engine === "chrome" && size !== "desktop" ? { isMobile: true } : {}) });
const page = await ctx.newPage();
const errors = [];
page.on("pageerror", (e) => errors.push(e.message));
const shot = (name, full = false) => page.screenshot({ path: join(out, `${tag}-${name}.png`), fullPage: full });
const press = async (loc) => { await loc.scrollIntoViewIfNeeded(); if (touch) await loc.tap(); else await loc.click(); await page.waitForTimeout(250); };
const type = (loc, text) => loc.pressSequentially(text, { delay: 25 });
const h1 = () => page.locator("main h1").first();
const settle = async () => { await h1().waitFor(); await page.waitForTimeout(700); };
const button = (name) => page.getByRole("button", { name, exact: true });
const primary = () => page.getByRole("navigation", { name: "Primary" }).getByRole("link");
const noSideScroll = async (where) => {
  const [sw, iw] = await page.evaluate(() => [document.documentElement.scrollWidth, window.innerWidth]);
  check(`no sideways scroll on ${where}`, sw <= iw + 1, `${sw} > ${iw}`);
};
const goSection = async (name) => {
  const link = page.getByRole("navigation", { name: "Primary" }).getByRole("link", { name: new RegExp(`^${name}`) }).first();
  await press(link);
  await settle();
};
let rejected = null;

try {
  // --- Sign in, land on Home -------------------------------------------------
  await page.goto(base + "/");
  await page.locator("#user").waitFor();
  await press(page.locator("#user")); await type(page.locator("#user"), "demo-operator");
  await press(page.locator("#pw")); await type(page.locator("#pw"), password);
  await press(button("Sign in"));
  await settle();
  await api("PUT", "/preferences", { ...orig.prefs, advanced: false });
  check("sign in lands on Home", /^Good (morning|afternoon|evening|night)/.test(await h1().textContent()), await h1().textContent());
  const sections = (await primary().allTextContents()).map((t) => t.replace(/\d+$/, "").trim());
  check("five sections in the primary navigation", ["Home", "Library", "Discover", "Activity", "Settings"].every((s) => sections.some((x) => x.startsWith(s))) && sections.length === 5, sections.join(", "));
  check("demo is labelled fictional and simulated", await page.getByText(/Fictional titles and simulated services/).isVisible());
  check("Home shows Needs you", await page.getByRole("heading", { name: "Needs you" }).isVisible());
  check("Home shows Recently added posters", (await page.locator(".fg-rail .cf-poster").count()) > 3);
  await shot("home");
  if (!phone) await shot("home-full", true);
  await noSideScroll("Home");

  if (phone) {
    const boxes = await primary().evaluateAll((as) => as.map((a) => { const r = a.getBoundingClientRect(); return [Math.round(r.width), Math.round(r.height)]; }));
    check("bottom tabs are at least 48px", boxes.every(([w, h]) => w >= 48 && h >= 48), JSON.stringify(boxes));
  }

  // --- Library: filters, search, sort ----------------------------------------
  await goSection("Library");
  check("Library opens from the navigation", (await h1().textContent()) === "Library");
  const cards = page.locator(".fg-grid .cf-poster");
  const total = await cards.count();
  check("library shows about sixty posters", total >= 55, total);
  check("no bulk controls before Select", !(await page.locator(".fg-bulkbar").count()) && !(await page.locator(".fg-card__check").count()));
  await shot("library");
  await noSideScroll("Library");
  await press(page.getByRole("radio", { name: "TV" }));
  const tv = await cards.count();
  check("TV filter shows only series", tv >= 18 && tv < total && page.url().includes("type=series"), `${tv} / ${page.url()}`);
  await press(page.getByRole("radio", { name: "Movies" }));
  const mv = await cards.count();
  check("Movies filter shows only movies", mv >= 38 && mv + tv === total, mv);
  await press(page.getByRole("radio", { name: "All" }));
  const search = page.getByRole("searchbox", { name: "Search your library" });
  await press(search); await type(search, "wolves");
  await page.waitForTimeout(400);
  check("typing filters the library", (await cards.count()) === 1 && (await cards.first().textContent()).includes("Kingdom of Wolves"), await cards.count());
  await search.fill("");
  await page.getByRole("combobox", { name: "Sort" }).selectOption("title-desc");
  await page.waitForTimeout(300);
  const firstTwo = await page.locator(".fg-card__title").evaluateAll((els) => els.slice(0, 2).map((e) => e.textContent));
  check("sort Z–A puts later titles first", firstTwo[0].localeCompare(firstTwo[1]) >= 0, firstTwo.join(" / "));
  await page.getByRole("combobox", { name: "Sort" }).selectOption("title");
  const chipDl = page.getByRole("group", { name: "Filter by status" }).getByRole("button", { name: /Downloading/ });
  if (await chipDl.count()) {
    await press(chipDl);
    const n = await cards.count();
    check("status chip narrows to downloads", n >= 1 && n < total, n);
    await press(page.getByRole("group", { name: "Filter by status" }).getByRole("button", { name: /^All/ }));
  }

  // --- Library: selection-only bulk actions -----------------------------------
  await press(button("Select"));
  check("Select reveals the bulk bar", await page.getByRole("region", { name: "Selected titles" }).isVisible());
  const picks = ["The Ashen Crown", "Duskborne"];
  for (const t of picks) await press(page.getByRole("button", { name: `Select ${t}` }));
  check("tapping posters selects them", (await page.locator(".fg-bulkbar__count").textContent()).startsWith("2"), await page.locator(".fg-bulkbar__count").textContent());
  await shot("library-select");
  const ids = orig.movies.filter((m) => picks.includes(m.title)).map((m) => m.tmdb_id);
  await press(button("Stop monitoring"));
  await page.waitForTimeout(800);
  let now = (await api("GET", "/movies")).json;
  check("Stop monitoring saved for the selection only", ids.length === 2 && ids.every((id) => !now.find((m) => m.tmdb_id === id).monitored) && now.filter((m) => !m.monitored).length === orig.movies.filter((m) => !m.monitored).length + 2, ids);
  await press(button("Monitor"));
  await page.waitForTimeout(800);
  now = (await api("GET", "/movies")).json;
  check("Monitor puts them back", ids.every((id) => now.find((m) => m.tmdb_id === id).monitored));
  await press(button("Change quality"));
  await page.getByRole("dialog").waitFor();
  await press(page.getByRole("dialog").getByText("Space saver 720p"));
  await shot("library-quality");
  await press(page.getByRole("dialog").getByRole("button", { name: "Change quality" }));
  await page.waitForTimeout(800);
  now = (await api("GET", "/movies")).json;
  check("bulk quality change saved", ids.every((id) => now.find((m) => m.tmdb_id === id).profile === "space-saver"));
  await press(button("Remove…"));
  check("remove asks first and keeps files", await page.getByRole("dialog").getByText("Files are not deleted").isVisible());
  await press(page.getByRole("dialog").getByRole("button", { name: "Cancel" }));
  await press(button("Done"));
  check("Done hides the bulk bar", !(await page.locator(".fg-bulkbar").count()));

  // --- Movie detail -----------------------------------------------------------
  await press(page.getByRole("button", { name: /^The Ashen Crown\. .*Open details$/ }));
  await settle();
  check("poster opens the movie page", (await h1().textContent()) === "The Ashen Crown");
  check("movie page shows history", await page.getByRole("heading", { name: "History" }).isVisible());
  await shot("movie");
  await noSideScroll("movie page");
  await press(page.locator(".fg-back"));
  await settle();
  check("Back returns to the library", (await h1().textContent()) === "Library");

  // --- Series detail: seasons and episodes -------------------------------------
  await press(page.getByRole("button", { name: /^Kingdom of Wolves\. .*Open details$/ }));
  await settle();
  check("series page lists seasons", (await page.locator(".fg-season").count()) === 3, await page.locator(".fg-season").count());
  const s2 = page.locator(".fg-season").nth(1);
  // The first incomplete season opens by itself; collapse then expand to test both.
  const s2toggle = s2.locator(".fg-season__toggle");
  if ((await s2toggle.getAttribute("aria-expanded")) === "true") {
    await press(s2toggle);
    check("season collapses", (await s2.locator(".fg-episode").count()) === 0);
  }
  await press(s2toggle);
  check("season expands to its episodes", (await s2.locator(".fg-episode").count()) === 8, await s2.locator(".fg-episode").count());
  await shot("series");
  const s2switch = s2.getByRole("switch", { name: "Monitor season 2" });
  const before = await s2switch.getAttribute("aria-checked");
  await press(s2switch);
  await page.waitForTimeout(800);
  const mon = (await api("GET", "/series/920003")).json.monitoring;
  check("season switch saves monitoring", mon.mode === "seasons" && mon.seasons.includes(2) === (before === "false"), JSON.stringify(mon));
  const ep = s2.getByRole("switch", { name: "Monitor episode 3" });
  const epBefore = await ep.getAttribute("aria-checked");
  await press(ep);
  await page.waitForTimeout(800);
  const mon2 = (await api("GET", "/series/920003")).json;
  const e3 = mon2.episode_list.find((e) => e.season === 2 && e.episode === 3);
  check("episode switch saves monitoring", mon2.monitoring.mode === "episodes" && String(e3.monitored) !== epBefore, JSON.stringify({ mode: mon2.monitoring.mode, m: e3.monitored }));
  await noSideScroll("series page");
  await api("PUT", "/series/920003/monitoring", orig.wolves);

  // --- Add a title ---------------------------------------------------------------
  await press(page.getByRole("link", { name: "Add a title" }).first());
  await settle();
  // Removal is permanent in the backend, so titles added here are kept: one
  // movie (WebKit desktop) and one series (Chrome iPhone). WebKit iPad tries a
  // title removed earlier and expects a plain explanation. Others cancel.
  const target = { "webkit-desktop": ["Gilt", "Gilt Edge", "movie", 910044], "chrome-iphone": ["Coldharbour", "Coldharbour", "series", 920022], "webkit-ipad": ["Fixture Lantern", "Fixture Lantern Movie", "movie", 900007] }[tag] ?? ["Lantern", "The Lanternkeeper", "movie", 0];
  const [query, name, kind, addId] = target;
  const q = page.getByRole("searchbox", { name: "Movie or series name" });
  await press(q); await type(q, query);
  await press(button("Search"));
  await page.getByRole("list", { name: "Search results" }).waitFor();
  await page.waitForTimeout(500);
  const hit = page.getByRole("button", { name: new RegExp(`^(Choose )?${name}[,. ]`) }).first();
  check("search finds the title", await hit.count(), name);
  await shot("add-results");
  if (await hit.isEnabled()) {
    await press(hit);
    await page.locator("#add-confirm").waitFor();
    check("confirm shows a plain summary", (await page.locator(".fg-confirm__summary").textContent()).length > 10);
    await press(page.locator(".fg-more summary"));
    check("More options opens quality and storage", await page.locator(".fg-more select").first().isVisible());
    await shot("add-confirm");
    if (addId === 900007) {
      await press(button("Add to library"));
      await page.waitForTimeout(800);
      check("re-adding a removed title explains why it can't", await page.getByRole("alert").filter({ hasText: /removed from your library earlier/ }).isVisible());
    } else if (addId) {
      await press(button("Add to library"));
      await settle();
      const lib = (await api("GET", kind === "movie" ? "/movies" : "/series")).json;
      check("Add to library saves and opens the title", lib.some((m) => m.tmdb_id === addId) && (await h1().textContent()) === name, await h1().textContent());
    } else {
      await press(page.locator("#add-confirm").getByRole("button", { name: "Cancel" }));
      check("Cancel closes the confirm panel", !(await page.locator("#add-confirm").count()));
    }
  } else check("title already in the library is marked", (await hit.getAttribute("aria-label")).includes("already in your library"));

  // --- Discover -------------------------------------------------------------------
  await goSection("Discover");
  check("Discover opens from the navigation", (await h1().textContent()).startsWith("Find what to watch"));
  const props = (await api("GET", "/autopilot/proposals")).json;
  check("suggestions waiting for approval are shown", (await page.locator(".fg-suggest").count()) === props.length && props.length > 0, `${await page.locator(".fg-suggest").count()} / ${props.length}`);
  check("rules are summarised, not expanded", await page.getByRole("link", { name: "Manage rules" }).isVisible() && !(await page.locator(".fg-rules input, .fg-rules select").count()));
  check("rails show list posters", (await page.locator(".fg-shelf .cf-poster").count()) >= 6);
  await shot("discover");
  if (!phone) await shot("discover-full", true);
  await noSideScroll("Discover");
  const open = props.filter((p) => !p.approved);
  if (open.length > 1 && tag === "webkit-iphone") {
    const p = open[open.length - 1];
    await press(page.getByRole("button", { name: `Not interested in ${p.title}` }));
    await page.waitForTimeout(800);
    rejected = p;
    check("Not interested records an exclusion", (await api("GET", "/discovery/exclusions")).json.some((x) => x.tmdb_id === p.tmdb_id));
  }
  if (open.length && tag === "webkit-desktop") {
    const p = open[0];
    await press(page.getByRole("button", { name: `Add ${p.title}` }));
    await page.waitForTimeout(1200);
    const after = (await api("GET", "/autopilot/proposals")).json.find((x) => x.tmdb_id === p.tmdb_id);
    const card = page.locator(".fg-suggest").filter({ hasText: p.title });
    check("approving a suggestion records the approval", after?.approved === true, p.title);
    check("approved card says when it joins the library", await card.getByText(/next list check/).isVisible());
  }

  // --- Activity -----------------------------------------------------------------
  await goSection("Activity");
  check("Activity opens on Downloads", (await page.getByRole("tab", { name: /Downloads/ }).getAttribute("aria-selected")) === "true");
  await shot("activity");
  await press(page.getByRole("tab", { name: /History/ }));
  await page.locator(".fg-day").first().waitFor({ timeout: 15000 }).catch(() => {});
  check("History groups events by day", (await page.locator(".fg-day").count()) >= 1, await page.locator(".fg-day").count());
  await shot("activity-history");
  await press(page.getByRole("tab", { name: /Problems/ }));
  check("Problems tab opens", page.url().includes("tab=problems"));
  await noSideScroll("Activity");

  // --- Settings -----------------------------------------------------------------
  await goSection("Settings");
  check("services are grouped with simulated labels", (await page.locator(".fg-simulated").count()) >= 2 && await page.getByText(/not connected/i).first().isVisible());
  await shot("settings");
  if (!phone) await shot("settings-full", true);
  await noSideScroll("Settings");
  const manual = page.getByRole("radiogroup", { name: "Operating mode" }).getByRole("radio", { name: /^Manual/ });
  await press(manual);
  await page.getByRole("dialog").waitFor();
  check("changing mode asks to confirm", (await page.getByRole("dialog").textContent()).includes("Switch to Manual"));
  await shot("settings-mode");
  await press(page.getByRole("dialog").getByRole("button", { name: "Cancel" }));
  check("cancel leaves the mode unchanged", (await api("GET", "/autopilot")).json.mode === orig.mode);
  const adv = page.getByRole("switch", { name: /Advanced/ });
  check("Advanced is off by default", (await adv.getAttribute("aria-checked")) === "false" && !(await page.locator(".fg-expert").count()));
  await press(adv);
  await page.waitForTimeout(800);
  check("Advanced shows expert settings", await page.locator(".fg-expert").first().isVisible() && (await api("GET", "/preferences")).json.advanced === true);
  await goSection("Library");
  check("Advanced adds the table view", await page.getByRole("radio", { name: "Table" }).isVisible());
  await press(page.getByRole("radio", { name: "Table" }));
  check("table view lists titles", (await page.locator(".cf-table tbody tr").count()) >= 55);
  await shot("library-table");
  await goSection("Settings");
  await press(page.getByRole("switch", { name: /Advanced/ }));
  await page.waitForTimeout(800);
  check("Advanced switches back off", (await api("GET", "/preferences")).json.advanced === false);

  // --- Back home ----------------------------------------------------------------
  await goSection("Home");
  check("Home is reachable again", /^Good/.test(await h1().textContent()));
  check("no uncaught page errors", errors.length === 0, errors.slice(0, 3).join(" | "));
} catch (err) {
  check("script error", false, String(err?.message ?? err).split("\n")[0]);
  await shot("error").catch(() => {});
} finally {
  await api("PUT", "/preferences", orig.prefs);
  if (orig.wolves) await api("PUT", "/series/920003/monitoring", orig.wolves);
  for (const m of orig.movies) {
    const cur = (await api("GET", `/movies/${m.tmdb_id}`)).json;
    if (cur && (cur.monitored !== m.monitored || cur.profile !== m.profile)) await api("PATCH", "/movies/bulk", { ids: [m.tmdb_id], monitored: m.monitored, profile: m.profile });
  }
  if (rejected && !orig.exclusions.some((x) => x.tmdb_id === rejected.tmdb_id)) await api("DELETE", `/discovery/exclusions/${rejected.media}/${rejected.tmdb_id}`);
  if ((await api("GET", "/autopilot")).json.mode !== orig.mode) await api("PUT", "/autopilot/mode", { mode: orig.mode, confirm: true });
  writeFileSync(join(out, `${tag}-results.json`), JSON.stringify(results, null, 2));
  await browser.close();
  const failed = results.filter((r) => !r.ok).length;
  console.log(`${tag}: ${results.length - failed}/${results.length} passed`);
}
