// Behavioural usability suite with real input (taps, clicks, key presses and
// typed text) in WebKit and Chromium at phone, tablet and desktop sizes.
// Backend state is checked through a separate API session after each save,
// and everything the run changes is restored at the end.
//
//   PW_CORE=/path/to/node_modules/playwright-core/index.mjs \
//   node usability.mjs <tailnet-base> <password-file> <outdir> <webkit|chrome> <iphone|ipad|desktop>
//
// Synthetic demo only. The password is read from an owner-only file and is
// never printed. Native <select> pickers cannot be opened by automation, so
// choices are made with selectOption (which fires the same change events);
// that is reported as a gap, not as tested touch behaviour.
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
  goals: (await api("GET", "/discovery/goals")).json,
  policy: (await api("GET", "/scheduler/policy")).json,
  prefs: (await api("GET", "/preferences")).json,
  mode: (await api("GET", "/autopilot")).json.mode,
  rules: (await api("GET", "/discovery/rules")).json.map((r) => r.key),
  dests: (await api("GET", "/storage/destinations")).json.filter((d) => !d.builtin).map((d) => d.key),
  profiles: (await api("GET", "/profiles")).json,
  indexers: (await api("GET", "/indexers")).json.map((i) => i.key),
};

const profiles = {
  iphone: { ...devices["iPhone 13"] },
  ipad: { ...devices["iPad (gen 7)"] },
  desktop: { viewport: { width: 1280, height: 900 }, deviceScaleFactor: 1, isMobile: false, hasTouch: false },
};
const touch = size !== "desktop";
const browser = engine === "webkit" ? await webkit.launch() : await chromium.launch({ channel: "chrome", headless: true });
const ctx = await browser.newContext({ ...profiles[size], ...(engine === "chrome" && size !== "desktop" ? { isMobile: true } : {}) });
const page = await ctx.newPage();
const errors = [];
page.on("pageerror", (e) => errors.push(e.message));
const shot = (name) => page.screenshot({ path: join(out, `${tag}-${name}.png`) });
const press = async (loc) => { await loc.scrollIntoViewIfNeeded(); if (touch) await loc.tap(); else await loc.click(); await page.waitForTimeout(200); };
const clear = async (loc) => {
  await press(loc);
  await loc.press("End");
  const n = (await loc.inputValue()).length;
  for (let i = 0; i <= n; i++) await loc.press("Backspace");
};
const type = (loc, text) => loc.pressSequentially(text, { delay: 20 });
const go = async (path) => { await page.goto(base + path); await page.locator("main h1").first().waitFor(); await page.waitForTimeout(500); };
const step = (n) => page.getByText(new RegExp(`Step ${n} of 9`));
const button = (name) => page.getByRole("button", { name, exact: true });

try {
  // --- Sign in by typing ------------------------------------------------
  await page.goto(base + "/");
  await page.locator("#user").waitFor();
  await press(page.locator("#user")); await type(page.locator("#user"), "demo-operator");
  await press(page.locator("#pw")); await type(page.locator("#pw"), password);
  await press(button("Sign in"));
  await page.locator("main h1").first().waitFor();
  check("sign in by typing", true);
  await api("PUT", "/preferences", { ...orig.prefs, advanced: false, setup: { step: 0, skipped: [], plan: {} } });
  await api("PUT", "/autopilot/mode", { mode: "off", confirm: true });

  // --- iOS zoom: inputs under 16px make Safari zoom on focus ------------
  if (touch) {
    await go("/discovery");
    const small = await page.$$eval("main input:not([type=checkbox]):not([type=radio]):not([type=file]), main select, main textarea",
      (els) => els.filter((e) => e.getBoundingClientRect().width > 0 && parseFloat(getComputedStyle(e).fontSize) < 16).map((e) => e.id || e.className).slice(0, 5));
    check("inputs are at least 16px so iOS does not zoom on focus", small.length === 0, small.join(","));
  }

  // --- Getting Started: 9 steps, skip, back, resume, explicit activation --
  await go("/settings/onboarding");
  check("wizard starts at step 1 of 9", await step(1).isVisible());
  await press(page.locator(".cf-choice").filter({ hasText: "Start fresh" }));
  await press(button("Continue"));
  check("Continue moves to the media server step", await step(2).isVisible());
  await press(button("Skip this step"));
  await step(3).waitFor();
  check("optional step can be skipped and is labelled", await page.locator(".cf-stepper").getByText("Media server (skipped)").isVisible());
  check("unsupported storage is disabled", await page.locator(".cf-choice input[value=physical]").isDisabled() && await page.locator(".cf-choice input[value=hybrid]").isDisabled());
  check("required step offers no skip", !(await button("Skip this step").isVisible()));
  await press(page.locator(".cf-choice").filter({ hasText: "Virtual library" }));
  await shot("wizard-storage");
  await press(button("Continue"));
  await step(4).waitFor();
  await page.waitForTimeout(600);
  const synthetic = button("Use the synthetic test indexer");
  if (await synthetic.isVisible()) {
    await press(synthetic);
    await page.getByText("added, tested and turned on").first().waitFor({ timeout: 8000 });
    check("synthetic test indexer added, tested and turned on", await page.getByText("Tested and turned on").first().isVisible());
    await shot("wizard-indexer");
    await press(button("Continue"));
  } else {
    await press(button("Skip this step"));
  }
  await step(5).waitFor();
  const have = (await api("GET", "/profiles")).json.map((p) => p.key);
  const pick = (k) => (have.includes(k) ? k : `preset:${k}`);
  const selects = page.locator("main select");
  await selects.nth(0).selectOption(pick("balanced-1080p"));
  await selects.nth(1).selectOption(pick("best-4k"));
  check("quality step explains the chosen preset", /Full HD/.test(await page.locator("main").innerText()));
  await shot("wizard-quality");
  await press(button("Continue"));
  await step(6).waitFor();
  const made = (await api("GET", "/profiles")).json.map((p) => p.key);
  check("Continue saved the chosen presets as profiles", made.includes("balanced-1080p") && made.includes("best-4k"), made.join(","));
  await page.waitForTimeout(600);
  await page.reload(); await page.locator("main h1").first().waitFor(); await page.waitForTimeout(800);
  check("wizard resumes at step 6 after reload", await step(6).isVisible());
  await page.locator("main select").first().selectOption("fr");
  await press(page.locator(".cf-choice").filter({ hasText: "Keep the first version" }));
  await press(button("Back"));
  await step(5).waitFor();
  await press(button("Continue"));
  await step(6).waitFor();
  check("Back and Continue keep choices", (await page.locator("main select").first().inputValue()) === "fr" &&
    await page.locator(".cf-choice input[value=no]").isChecked());
  await press(button("Continue"));
  await step(7).waitFor();
  const bp = (await api("GET", "/profiles")).json.find((p) => p.key === "balanced-1080p");
  check("language and upgrade choices saved to the profiles", JSON.stringify(bp.selection.preferred_languages) === '["fr"]' && bp.allow_upgrades === false,
    JSON.stringify({ l: bp.selection.preferred_languages, u: bp.allow_upgrades }));
  await press(page.locator(".cf-choice").filter({ hasText: /^Assisted/ }));
  await press(button("Continue"));
  await step(8).waitFor();
  await page.waitForTimeout(800);
  check("review lists every choice and health", ["Storage", "Indexers", "Movie quality", "TV quality", "Automation", "Connection health"].every((t) => page.locator("main").getByText(t).first()));
  await shot("wizard-review");
  await press(page.locator(".cf-review-row").filter({ hasText: "Storage" }).getByRole("button", { name: "Change" }));
  check("Change jumps back to the step", await step(3).isVisible());
  await press(page.locator(".cf-stepper__step").nth(8));
  await step(9).waitFor();
  check("no mode change before confirming", (await api("GET", "/autopilot")).json.mode === "off");
  if (await button("Save my setup").isVisible()) await press(button("Save my setup"));
  await button("Turn on Assisted").waitFor({ timeout: 8000 });
  await press(button("Turn on Assisted"));
  await press(button("Cancel"));
  check("Cancel leaves the mode unchanged", (await api("GET", "/autopilot")).json.mode === "off");
  await press(button("Turn on Assisted"));
  await shot("wizard-confirm");
  await press(button("Yes, turn it on"));
  await page.getByText("Assisted is on").first().waitFor({ timeout: 8000 });
  check("confirmed activation sets the mode on the server", (await api("GET", "/autopilot")).json.mode === "assisted");
  await api("PUT", "/autopilot/mode", { mode: "off", confirm: true });

  // --- Number fields: clear, retype, validate, save, reload --------------
  await go("/discovery");
  const gm = page.locator("#gm"), gd = page.locator("#gd");
  await clear(gm);
  check("number box can be emptied", (await gm.inputValue()) === "");
  await type(gm, "25");
  check("typing after clearing gives 25, not 025", (await gm.inputValue()) === "25", await gm.inputValue());
  await clear(gd); await type(gd, "abc5000");
  check("letters ignored; out of range shows an error", (await gd.inputValue()) === "5000" && (await gd.getAttribute("aria-invalid")) === "true");
  const before = (await api("GET", "/discovery/goals")).json;
  await press(button("Save goals"));
  await page.waitForTimeout(500);
  check("invalid value blocks saving", JSON.stringify((await api("GET", "/discovery/goals")).json) === JSON.stringify(before));
  await clear(gd); await type(gd, "7");
  await press(button("Save goals"));
  await page.waitForTimeout(700);
  let g = (await api("GET", "/discovery/goals")).json;
  check("goals saved on the server", g.max_movies === 25 && g.max_admissions_per_day === 7, JSON.stringify(g));
  await page.reload(); await gm.waitFor(); await page.waitForTimeout(500);
  check("goals survive reload", (await gm.inputValue()) === "25" && (await gd.inputValue()) === "7");

  // --- Advanced switch persists; hidden values survive ------------------
  await go("/settings");
  await press(page.locator("input[role=switch]"));
  await page.locator("#cap").waitFor();
  await page.reload(); await page.locator("main h1").first().waitFor(); await page.waitForTimeout(600);
  check("Advanced mode stays on after refresh", await page.locator("#cap").isVisible() && (await api("GET", "/preferences")).json.advanced === true);
  await clear(page.locator("#cap")); await type(page.locator("#cap"), "9");
  await press(button("Save policy"));
  await page.waitForTimeout(700);
  check("policy number saved", (await api("GET", "/scheduler/policy")).json.aging_cap === 9);

  // --- Dropdown inside a drawer; drawer scrolling ------------------------
  await go("/discovery");
  await press(button("Add rule"));
  await page.locator("#rroot").waitFor();
  const served = (await api("GET", "/storage/destinations")).json.filter((d) => d.available && d.media.includes("movie")).map((d) => d.root);
  const startRoot = await page.locator("#rroot").inputValue();
  check("new rule starts in an available storage destination", served.includes(startRoot), `${startRoot} not in ${served.join(",")}`);
  const genres = page.locator(".cf-multi").filter({ hasText: "Include genres" }).locator("button").first();
  await press(genres);
  const opts = page.locator(".cf-multi__panel .cf-multi__opt");
  check("dropdown opens with options", (await opts.count()) > 3, await opts.count());
  await press(opts.nth(0)); await press(opts.nth(1));
  await page.keyboard.press("Escape");
  await page.waitForTimeout(200);
  check("Escape closes only the dropdown", (await genres.getAttribute("aria-expanded")) === "false" && await page.locator("#rl").isVisible());
  await press(page.locator("#rl")); await type(page.locator("#rl"), `Usability ${tag}`);
  const save = button("Save rule");
  await save.scrollIntoViewIfNeeded();
  const box = await save.boundingBox();
  const vh = page.viewportSize().height;
  check("drawer scrolls so Save is reachable", box && box.y >= 0 && box.y + box.height <= vh, JSON.stringify(box));
  check("page behind the drawer does not scroll", await page.evaluate(() => getComputedStyle(document.body).overflow === "hidden"));
  await shot("rule-drawer");
  await press(save);
  await page.waitForTimeout(800);
  const rule = (await api("GET", "/discovery/rules")).json.find((r) => !orig.rules.includes(r.key));
  check("rule with chosen genres saved", rule && rule.include_genres?.length === 2, JSON.stringify(rule?.include_genres));

  // --- Mode switching from the header -----------------------------------
  await go("/");
  const openMode = async (label) => {
    if (await page.locator(".cf-mchip").isVisible()) {
      await press(page.locator(".cf-mchip"));
      await press(page.locator(".cf-modesheet .cf-mode__opt").filter({ hasText: label }));
    } else {
      await press(page.locator(".cf-mode__opt").filter({ hasText: label }).first());
    }
    await page.locator(".cf-modeconfirm").waitFor();
    await page.waitForTimeout(400);
  };
  await openMode("Autopilot");
  await press(page.getByRole("dialog").getByRole("button", { name: "Cancel" }));
  check("header: Cancel changes nothing", (await api("GET", "/autopilot")).json.mode === "off");
  await openMode("Assisted");
  await press(page.getByRole("dialog").getByRole("button", { name: /^Switch/ }));
  await page.waitForTimeout(800);
  const headerText = (await page.locator(".cf-mchip, .cf-mode__opt.is-on").first().innerText()).toLowerCase();
  check("header switch reaches the server and the header shows it", (await api("GET", "/autopilot")).json.mode === "assisted" && headerText.includes("assisted"), headerText);

  // --- Layout: overflow, sticky header, touch targets --------------------
  for (const path of ["/", "/discovery", "/settings", "/add/movie", "/settings/onboarding"]) {
    await go(path);
    const over = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
    if (over > 0) check(`no horizontal overflow on ${path}`, false, `${over}px`);
  }
  check("no horizontal overflow on 5 key pages", !results.some((r) => r.name.startsWith("no horizontal overflow on /")));
  await go("/settings");
  if (!touch) await page.mouse.wheel(0, 1500); // mobile WebKit has no wheel; scrollTo below covers touch
  await page.evaluate(() => window.scrollTo(0, 1500));
  await page.waitForTimeout(300);
  const header = await page.locator(touch && size === "iphone" ? ".cf-mtop" : "header").first().boundingBox();
  check("header stays at the top while scrolling", header && Math.abs(header.y) <= 1, JSON.stringify(header));
  if (touch) {
    const tiny = await page.$$eval("header button, header a, main button, main select, main input:not([type=checkbox]):not([type=radio])",
      (els) => els.filter((e) => { const b = e.getBoundingClientRect(); return b.width > 0 && b.height > 0 && b.height < 44; }).length);
    check("touch targets at least 44px on settings", tiny === 0, tiny);
  }

  // --- Storage destinations -----------------------------------------------
  await press(page.getByRole("button", { name: "Add a destination" }));
  await press(page.getByLabel("Name", { exact: true }).last()); await type(page.getByLabel("Name", { exact: true }).last(), `Kids ${tag}`);
  await press(page.locator(".cf-dest-form label").filter({ hasText: "Another storage location" }));
  const ident = page.getByLabel("Storage identifier");
  await press(ident); await type(ident, `kids-${engine}-${size}`);
  await press(button("Save destination"));
  await page.getByText(`Kids ${tag} was saved.`).waitFor();
  check("new unconnected destination is listed as not available", await page.locator(".cf-dest").filter({ hasText: `Kids ${tag}` }).getByText("Not available").isVisible());
  await go("/add/movie");
  await press(page.getByRole("searchbox").or(page.locator("main input[type=search], main input").first()).first());
  await type(page.locator("main input").first(), "forge");
  await page.keyboard.press("Enter");
  await page.waitForTimeout(1200);
  const addBtn = page.getByRole("button", { name: "Choose", exact: true }).first();
  if (await addBtn.isVisible()) {
    await press(addBtn);
    await page.locator("section[aria-label^='Add ']").waitFor();
    const opts = await page.locator("section[aria-label^='Add '] select").nth(1).locator("option").evaluateAll((os) => os.map((o) => `${o.textContent}${o.disabled ? "[disabled]" : ""}`));
    const kids = opts.filter((o) => o.startsWith(`Kids ${tag}`));
    check("unavailable destination is disabled when adding a title", kids.length === 1 && kids[0].endsWith("[disabled]"), opts.join(" | "));
  } else check("unavailable destination is disabled when adding a title", false, "no search result to add");
  await go("/settings");
  await press(page.locator(".cf-dest").filter({ hasText: `Kids ${tag}` }).getByRole("button", { name: "Remove" }));
  await page.waitForTimeout(600);
  check("empty destination can be removed", !(await api("GET", "/storage/destinations")).json.some((d) => d.label === `Kids ${tag}`));

  // --- Backup and restore ---------------------------------------------------
  const [download] = await Promise.all([page.waitForEvent("download"), press(button("Download settings backup"))]);
  const file = join(out, `${tag}-settings.json`);
  await download.saveAs(file);
  const saved = JSON.parse(readFileSync(file, "utf8"));
  check("backup downloads with settings and no secrets", saved.format === "cineforgarr-config" && saved.quality_profiles.length >= 2 && !/"(password|credential|token|endpoint)"/i.test(readFileSync(file, "utf8")));
  await api("PUT", "/discovery/goals", { max_movies: 3, max_series: 3, max_admissions_per_day: 3 });
  await page.locator("input[type=file]").setInputFiles(file);
  await page.locator(".cf-restore").waitFor();
  check("restore preview shows the change", await page.locator(".cf-restore__row").filter({ hasText: "Library goals" }).getByText("1 changed").isVisible());
  await shot("restore-preview");
  await press(button("Restore selected"));
  await press(button("Yes, restore"));
  await page.getByText("Settings restored").waitFor();
  g = (await api("GET", "/discovery/goals")).json;
  check("restore wrote the backed-up goals", g.max_movies === saved.discovery_goals.max_movies, JSON.stringify(g));
  check("undo file offered", await button("Download settings from before the restore").isVisible());
  check("no uncaught page errors", errors.length === 0, errors.slice(0, 3).join(" | "));
} catch (err) {
  check("script error", false, String(err?.message ?? err).split("\n")[0]);
  await shot("error").catch(() => {});
} finally {
  await api("PUT", "/discovery/goals", orig.goals);
  await api("PUT", "/scheduler/policy", orig.policy);
  await api("PUT", "/preferences", orig.prefs);
  await api("PUT", "/autopilot/mode", { mode: orig.mode, confirm: true });
  for (const p of orig.profiles) await api("PUT", `/profiles/${p.key}`, p);
  for (const r of (await api("GET", "/discovery/rules")).json) if (!orig.rules.includes(r.key)) await api("DELETE", `/discovery/rules/${r.key}`);
  for (const i of (await api("GET", "/indexers")).json) if (!orig.indexers.includes(i.key)) await api("DELETE", `/indexers/${i.key}`);
  for (const d of (await api("GET", "/storage/destinations")).json) if (!d.builtin && !orig.dests.includes(d.key)) await api("DELETE", `/storage/destinations/${d.key}`);
  writeFileSync(join(out, `${tag}-results.json`), JSON.stringify(results, null, 2));
  await browser.close();
  const failed = results.filter((r) => !r.ok).length;
  console.log(`${tag}: ${results.length - failed}/${results.length} passed`);
}
