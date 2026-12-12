// Behavioural tests driven by REAL input events (CDP Input.* touch, mouse and
// key events, insertText), on the tailnet demo. No programmatic value
// setters. Backend state is checked through a separate API session.
// Every changed setting is restored at the end. Synthetic data only; the
// password is read from an owner-only file and never printed.
//   node real-input.mjs <base> <password-file> <outdir> <mobile|desktop>
import { spawn } from "node:child_process";
import { mkdirSync, readFileSync, writeFileSync, mkdtempSync } from "node:fs";
import { join } from "node:path";
import { tmpdir } from "node:os";
const [base, pwFile, out, viewport] = process.argv.slice(2);
if (!/^https:\/\/[a-z0-9-]+\.tail[0-9a-f]+\.ts\.net:9187$/.test(base)) throw new Error("tailnet base required");
const mobile = viewport === "mobile";
const password = readFileSync(pwFile, "utf8").trim();
mkdirSync(out, { recursive: true });
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const results = [];
const check = (name, ok, detail = "") => { results.push({ name, ok: !!ok, detail }); console.log(`${ok ? "PASS" : "FAIL"} ${name}${detail ? " — " + detail : ""}`); };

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
};

const profile = mkdtempSync(join(tmpdir(), "cf-real-input-"));
const chrome = spawn("/Applications/Google Chrome.app/Contents/MacOS/Google Chrome", [
  "--headless=new", "--disable-background-networking", "--no-first-run", "--disable-sync", "--disable-extensions",
  "--remote-debugging-pipe", `--user-data-dir=${profile}`, "about:blank",
], { stdio: ["ignore", "ignore", "ignore", "pipe", "pipe"] });
let n = 0, buf = "";
const pending = new Map(), listeners = [];
chrome.stdio[4].setEncoding("utf8").on("data", (d) => {
  buf += d;
  const parts = buf.split("\0"); buf = parts.pop();
  for (const p of parts) {
    const m = JSON.parse(p);
    if (m.id && pending.has(m.id)) { const { res, rej } = pending.get(m.id); pending.delete(m.id); m.error ? rej(Error(m.error.message)) : res(m.result); }
    else if (m.method) for (const l of listeners) l(m);
  }
});
const cmd = (method, params = {}, sessionId) => new Promise((res, rej) => {
  const id = ++n; pending.set(id, { res, rej });
  chrome.stdio[3].write(JSON.stringify({ id, method, params, sessionId }) + "\0");
  setTimeout(() => { if (pending.has(id)) { pending.delete(id); rej(Error(method + " timed out")); } }, 20000);
});

try {
  const { targetId } = await cmd("Target.createTarget", { url: "about:blank" });
  const { sessionId } = await cmd("Target.attachToTarget", { targetId, flatten: true });
  const call = (m, p) => cmd(m, p, sessionId);
  await call("Runtime.enable"); await call("Page.enable");
  if (mobile) {
    await call("Emulation.setDeviceMetricsOverride", { width: 390, height: 844, deviceScaleFactor: 3, mobile: true });
    await call("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 5 });
    await call("Emulation.setUserAgentOverride", { userAgent: "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1" });
  } else {
    await call("Emulation.setDeviceMetricsOverride", { width: 1280, height: 900, deviceScaleFactor: 1, mobile: false });
  }
  const js = async (expression) => {
    const r = await call("Runtime.evaluate", { expression, returnByValue: true, awaitPromise: true });
    if (r.exceptionDetails) throw Error(r.exceptionDetails.text + " " + (r.exceptionDetails.exception?.description ?? ""));
    return r.result.value;
  };
  const wait = async (cond, tries = 60) => {
    for (let i = 0; i < tries; i++) { try { if (await js(cond)) return true; } catch {} await sleep(150); }
    return false;
  };
  // Finds an element, scrolls it into view and returns its centre.
  const at = async (sel) => {
    const r = await js(`(() => { const el = ${sel}; if (!el) return null; el.scrollIntoView({ block: "center" }); const b = el.getBoundingClientRect(); return { x: b.left + b.width / 2, y: b.top + b.height / 2, w: b.width, h: b.height }; })()`);
    if (!r) throw Error("not found: " + sel);
    await sleep(120);
    return js(`(() => { const b = (${sel}).getBoundingClientRect(); return { x: b.left + b.width / 2, y: b.top + b.height / 2, w: b.width, h: b.height }; })()`);
  };
  const tap = async (sel) => {
    const p = await at(sel);
    if (mobile) {
      await call("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [{ x: p.x, y: p.y }] });
      await sleep(40);
      await call("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
    } else {
      await call("Input.dispatchMouseEvent", { type: "mouseMoved", x: p.x, y: p.y });
      await call("Input.dispatchMouseEvent", { type: "mousePressed", x: p.x, y: p.y, button: "left", clickCount: 1 });
      await call("Input.dispatchMouseEvent", { type: "mouseReleased", x: p.x, y: p.y, button: "left", clickCount: 1 });
    }
    await sleep(250);
    return p;
  };
  const keyCodes = { Backspace: 8, Enter: 13, Escape: 27, End: 35, ArrowRight: 39, ArrowLeft: 37, ArrowDown: 40, Tab: 9, " ": 32 };
  const key = async (k) => {
    const base = { key: k, code: k === " " ? "Space" : k, windowsVirtualKeyCode: keyCodes[k], nativeVirtualKeyCode: keyCodes[k] };
    await call("Input.dispatchKeyEvent", { type: "rawKeyDown", ...base, ...(k === "Enter" && { text: "\r" }), ...(k === " " && { text: " " }) });
    if (k === "Enter" || k === " ") await call("Input.dispatchKeyEvent", { type: "char", ...base, text: k === "Enter" ? "\r" : " " });
    await call("Input.dispatchKeyEvent", { type: "keyUp", ...base });
    await sleep(60);
  };
  const type = async (text) => { await call("Input.insertText", { text }); await sleep(120); };
  // What an iPhone user does: tap the box, move to the end, delete everything.
  const clearByKeys = async (sel) => {
    await tap(sel);
    await key("End");
    const len = await js(`(${sel}).value.length`);
    for (let i = 0; i < len + 1; i++) await key("Backspace");
  };
  const val = (sel) => js(`(${sel}).value`);
  const shot = async (name) => {
    const s = await call("Page.captureScreenshot", { format: "png" });
    writeFileSync(join(out, `${viewport}-${name}.png`), Buffer.from(s.data, "base64"));
  };
  const go = async (path, ready) => {
    await call("Page.navigate", { url: base + path });
    await wait(`location.pathname===${JSON.stringify(path)} && !!document.querySelector("main h1")`);
    if (ready) await wait(ready);
    await sleep(400);
  };
  const $ = (q) => `document.querySelector(${JSON.stringify(q)})`;
  const byText = (q, text, root = "document") => `[...${root}.querySelectorAll(${JSON.stringify(q)})].find((e) => e.innerText.trim().startsWith(${JSON.stringify(text)}) && !e.disabled)`;

  // --- Sign in with real typing -------------------------------------------
  await call("Page.navigate", { url: base + "/" });
  await wait(`!!document.querySelector("#user") || !!document.querySelector("main h1")`);
  if (await js(`!!document.querySelector("#user")`)) {
    await tap($("#user")); await type("demo-operator");
    await tap($("#pw")); await type(password);
    await tap(byText("button", "Sign in"));
    check("sign-in by typing and tapping", await wait(`!!document.querySelector("main h1")`, 80));
  }
  // Start from known preferences: Advanced off.
  await api("PUT", "/preferences", { ...orig.prefs, advanced: false });

  // --- 1. Goals: clear, retype, reject bad input, save, reload ------------
  await go("/discovery", `!!document.querySelector("#gm")`);
  await clearByKeys($("#gm"));
  check("goals: box can be emptied by Backspace", (await val($("#gm"))) === "", JSON.stringify(await val($("#gm"))));
  await type("25");
  check("goals: typing after clearing gives exactly 25 (no leading 0)", (await val($("#gm"))) === "25", JSON.stringify(await val($("#gm"))));
  await clearByKeys($("#gd"));
  await type("abc");
  check("goals: letters are not accepted", (await val($("#gd"))) === "", JSON.stringify(await val($("#gd"))));
  await type("5000");
  check("goals: out-of-range shows an inline error", await js(`${$("#gd")}.getAttribute("aria-invalid")==="true" && /from 0 to 1000/.test(document.querySelector("main").innerText)`));
  await shot("goals-invalid");
  const before = (await api("GET", "/discovery/goals")).json;
  await tap(byText("button", "Save goals"));
  await sleep(600);
  check("goals: invalid value blocks saving", JSON.stringify((await api("GET", "/discovery/goals")).json) === JSON.stringify(before));
  await clearByKeys($("#gd"));
  await type("7");
  check("goals: error clears after a valid value", await js(`!${$("#gd")}.hasAttribute("aria-invalid")`));
  if (mobile) await tap(byText("button", "Save goals")); else { await tap($("#gd")); await key("Enter"); }
  await wait(`!!document.querySelector(".toast, [role=status]")`, 20);
  await sleep(500);
  let g = (await api("GET", "/discovery/goals")).json;
  check(`goals: ${mobile ? "tap Save" : "Enter key"} saves to the server`, g.max_movies === 25 && g.max_admissions_per_day === 7, JSON.stringify(g));
  await go("/discovery", `!!document.querySelector("#gm")`);
  check("goals: values survive reload", (await val($("#gm"))) === "25" && (await val($("#gd"))) === "7");
  await clearByKeys($("#gm"));
  await tap(byText("button", "Save goals"));
  await sleep(800);
  g = (await api("GET", "/discovery/goals")).json;
  check("goals: empty box saves as no limit (0)", g.max_movies === 0, JSON.stringify(g));
  await go("/discovery", `!!document.querySelector("#gm")`);
  check("goals: no limit reloads as an empty box", (await val($("#gm"))) === "" && (await js(`${$("#gm")}.placeholder`)) === "No limit");

  // --- 2. Advanced switch by tap, persisted ------------------------------
  await go("/settings", `!!document.querySelector("input[role=switch]")`);
  await tap(`document.querySelector("input[role=switch]")`);
  await wait(`!!document.querySelector("#cap")`, 40);
  check("advanced: tapping the switch shows expert fields", await js(`!!document.querySelector("#cap")`));
  check("advanced: saved on the server", (await api("GET", "/preferences")).json.advanced === true);

  // --- 3. A field holding 0 can be cleared and retyped -------------------
  await clearByKeys($("#emp"));
  check("zero field: Backspace empties the box (no stuck 0)", (await val($("#emp"))) === "", JSON.stringify(await val($("#emp"))));
  check("zero field: required field shows an error while empty", await js(`${$("#emp")}.getAttribute("aria-invalid")==="true"`));
  await type("12");
  check("zero field: typing gives 12, not 012", (await val($("#emp"))) === "12", JSON.stringify(await val($("#emp"))));
  await clearByKeys($("#cap"));
  await type("9");
  await shot("policy-advanced");
  await tap(byText("button", "Save policy"));
  await sleep(800);
  let pol = (await api("GET", "/scheduler/policy")).json;
  check("policy: saved values reach the server", pol.elevated_min_priority === 12 && pol.aging_cap === 9, `emp=${pol.elevated_min_priority} cap=${pol.aging_cap}`);

  // --- 4. Hidden settings survive a save in the simple view --------------
  await tap(`document.querySelector("input[role=switch]")`);
  await wait(`!document.querySelector("#cap")`, 40);
  check("advanced off: expert fields hidden", await js(`!document.querySelector("#cap")`));
  const loc = await js(`document.querySelector("#loc").value`);
  await tap(byText("button", "Save policy"));
  await sleep(800);
  pol = (await api("GET", "/scheduler/policy")).json;
  check("hidden settings preserved when saving the simple view", pol.elevated_min_priority === 12 && pol.aging_cap === 9 && pol.location === loc
    && JSON.stringify(pol.budgets) === JSON.stringify(orig.policy.budgets) && JSON.stringify(pol.windows) === JSON.stringify(orig.policy.windows), `cap=${pol.aging_cap}`);
  await api("PUT", "/preferences", { ...orig.prefs, advanced: true });

  // --- 5. Dropdown multi-select by touch/keyboard ------------------------
  await go("/discovery", `!!${byText("button", "Add rule")}`);
  await tap(byText("button", "Add rule"));
  await wait(`!!document.querySelector(".cf-multi__button")`, 40);
  const genreBtn = `[...document.querySelectorAll(".cf-multi")].find((m) => m.innerText.startsWith("Include genres")).querySelector("button")`;
  await tap(genreBtn);
  check("dropdown: tap opens a list", await js(`${genreBtn}.getAttribute("aria-expanded")==="true" && document.querySelectorAll(".cf-multi__panel .cf-multi__opt").length > 3`),
    `${await js(`document.querySelectorAll(".cf-multi__panel .cf-multi__opt").length`)} options`);
  const optH = await js(`document.querySelector(".cf-multi__panel .cf-multi__opt").getBoundingClientRect().height`);
  check("dropdown: options are at least 44px tall", optH >= 44, `${optH}px`);
  const first = await js(`document.querySelectorAll(".cf-multi__panel .cf-multi__opt")[0].innerText.trim()`);
  const second = await js(`document.querySelectorAll(".cf-multi__panel .cf-multi__opt")[1].innerText.trim()`);
  await tap(`document.querySelectorAll(".cf-multi__panel .cf-multi__opt")[0]`);
  await tap(`document.querySelectorAll(".cf-multi__panel .cf-multi__opt")[1]`);
  await shot("dropdown-open");
  check("dropdown: tapping rows selects them", (await js(`${genreBtn}.innerText.trim()`)) === `${first}, ${second}`, await js(`${genreBtn}.innerText.trim()`));
  await key("Escape");
  check("dropdown: Escape closes the list but not the drawer", await js(`${genreBtn}.getAttribute("aria-expanded")==="false" && !!document.querySelector(".cf-multi__button")`));
  check("dropdown: focus returns to the button", await js(`document.activeElement === ${genreBtn}`));
  await tap(genreBtn);
  await tap(byText(".cf-multi__panel button", "Done"));
  check("dropdown: Done closes the list", await js(`${genreBtn}.getAttribute("aria-expanded")==="false"`));
  const nameSel = $("#rl");
  await tap(nameSel);
  await type(`Input test ${viewport}`);
  await tap(byText("button", "Save rule"));
  await sleep(900);
  const ruleErr = await js(`[...document.querySelectorAll("[role=dialog] .error-text, [role=alert], .toast")].map((e) => e.innerText).join(" | ") + " invalid:" + [...document.querySelectorAll("[role=dialog] :invalid")].map((e) => e.id || e.outerHTML.slice(0, 80)).join(",")`);
  await shot("rule-after-save");
  const newRule = (await api("GET", "/discovery/rules")).json.find((r) => !orig.rules.includes(r.key));
  check("dropdown: saved genres reach the server", !!newRule && JSON.stringify(newRule.include_genres) === JSON.stringify([first, second]), JSON.stringify(newRule?.include_genres) + " " + ruleErr);
  if (newRule) await api("DELETE", `/discovery/rules/${encodeURIComponent(newRule.key)}`);

  // --- 6. Mode switching: confirm, cancel, success, failure --------------
  await api("PUT", "/autopilot/mode", { mode: "off", confirm: true });
  await go("/", `!!document.querySelector(".cf-mode__opt")`);
  const openMode = async (m) => {
    if (mobile) {
      await tap($(".cf-mchip"));
      await wait(`!!document.querySelector(".cf-modesheet .cf-mode__opt--${m}")`, 30);
      await tap(`document.querySelector(".cf-modesheet .cf-mode__opt--${m}")`);
    } else {
      await tap(`document.querySelector(".cf-mode__opt--${m}")`);
    }
    return wait(`!!document.querySelector(".cf-modeconfirm")`, 30);
  };
  check("mode: choosing Assisted opens a confirmation", await openMode("assisted"));
  await wait(`!document.querySelector(".cf-modeconfirm")?.innerText.includes("Checking")`, 30);
  await shot("mode-confirm");
  await tap(byText(".cf-modeconfirm button, [role=dialog] button", "Cancel"));
  await sleep(500);
  check("mode: Cancel changes nothing on the server", (await api("GET", "/autopilot")).json.mode === "off");
  await openMode("assisted");
  await wait(`!!${byText("[role=dialog] button", "Switch")}`, 30);
  await tap(byText("[role=dialog] button", "Switch"));
  await wait(`!document.querySelector(".cf-modeconfirm")`, 30);
  await sleep(600);
  check("mode: confirmed Assisted is set on the server", (await api("GET", "/autopilot")).json.mode === "assisted");
  check("mode: header reconciles with the server", await js(`(document.querySelector(".cf-mchip")?.innerText ?? document.querySelector(".cf-mode__opt.is-on")?.innerText ?? "").toLowerCase().includes("assisted")`));
  // Failure: intercept this one request and answer as a refusing server.
  await call("Fetch.enable", { patterns: [{ urlPattern: "*/api/v1/autopilot/mode", requestStage: "Request" }] });
  const onPause = (m) => {
    if (m.method !== "Fetch.requestPaused" || m.sessionId !== sessionId) return;
    const p = m.params;
    if (p.request.method === "PUT") call("Fetch.fulfillRequest", { requestId: p.requestId, responseCode: 409, responseHeaders: [{ name: "Content-Type", value: "application/json" }], body: Buffer.from(JSON.stringify({ error: "No supported storage is set up." })).toString("base64") });
    else call("Fetch.continueRequest", { requestId: p.requestId });
  };
  listeners.push(onPause);
  await openMode("autopilot");
  await wait(`!!${byText("[role=dialog] button", "Switch")}`, 30);
  await tap(byText("[role=dialog] button", "Switch"));
  check("mode: a refused switch shows why in the dialog", await wait(`/The mode was not changed/.test(document.querySelector("[role=dialog]")?.innerText ?? "")`, 30));
  await shot("mode-refused");
  listeners.splice(listeners.indexOf(onPause), 1);
  await call("Fetch.disable");
  await tap(byText("[role=dialog] button", "Cancel"));
  await sleep(500);
  check("mode: after refusal server and header still say Assisted", (await api("GET", "/autopilot")).json.mode === "assisted"
    && await js(`(document.querySelector(".cf-mchip")?.innerText ?? document.querySelector(".cf-mode__opt.is-on")?.innerText ?? "").toLowerCase().includes("assisted")`));
  if (!mobile) {
    await js(`document.querySelector(".cf-mode__opt.is-on").focus(), true`);
    await key("ArrowRight");
    await sleep(400);
    check("mode keyboard: arrow key moves focus without opening or switching", !(await js(`!!document.querySelector(".cf-modeconfirm")`)) && (await api("GET", "/autopilot")).json.mode === "assisted"
      && await js(`document.activeElement.classList.contains("cf-mode__opt--autopilot")`));
    await key("Enter");
    check("mode keyboard: Enter asks for confirmation", await wait(`!!document.querySelector(".cf-modeconfirm")`, 20));
    await key("Escape");
    await sleep(400);
    check("mode keyboard: Escape dismisses without change", !(await js(`!!document.querySelector(".cf-modeconfirm")`)) && (await api("GET", "/autopilot")).json.mode === "assisted");
  }
  // Mobile header layout
  if (mobile) {
    const over = await js(`document.documentElement.scrollWidth - window.innerWidth`);
    check("mobile header: no horizontal overflow", over <= 0, `${over}px`);
    const small = await js(`[...document.querySelectorAll(".cf-mtop button, .cf-mtop a")].filter((e) => { const b = e.getBoundingClientRect(); return b.width > 0 && (b.height < 44 || b.width < 44); }).map((e) => { const b = e.getBoundingClientRect(); return (e.getAttribute("aria-label") || e.innerText) + " " + Math.round(b.width) + "x" + Math.round(b.height); }).join(" | ")`);
    check("mobile header: every control is at least 44×44", small === "", small);
  }

  // --- 7. Setup wizard: skip, continue, resume after reload --------------
  await api("PUT", "/preferences", { ...orig.prefs, advanced: false, setup: { step: 0, skipped: [], plan: {} } });
  await go("/settings/onboarding", `/Step 1 of 6/.test(document.querySelector("main").innerText)`);
  check("wizard: starts at step 1 of 6", await js(`/Step 1 of 6/.test(document.querySelector("main").innerText)`));
  await shot("wizard-1");
  await tap(byText("button", "Skip this step"));
  check("wizard: Skip moves to step 2", await wait(`/Step 2 of 6/.test(document.querySelector("main").innerText)`, 20));
  check("wizard: unsupported storage is shown disabled", await js(`[...document.querySelectorAll(".cf-choice input")].some((i) => i.value === "physical" && i.disabled)`));
  await tap(`[...document.querySelectorAll(".cf-choice")].find((c) => c.querySelector("input[value=later]"))`);
  check("wizard: tapping a choice selects it", await js(`document.querySelector(".cf-choice input[value=later]").checked`));
  await shot("wizard-2");
  await tap(byText("button", "Continue"));
  await wait(`/Step 3 of 6/.test(document.querySelector("main").innerText)`, 20);
  await sleep(600);
  let pr = (await api("GET", "/preferences")).json;
  check("wizard: progress saved on the server", pr.setup.step === 2 && pr.setup.skipped.includes("connection") && pr.setup.plan.storage === "later", JSON.stringify(pr.setup));
  await go("/settings/onboarding", `/Step \\d of 6/.test(document.querySelector("main").innerText)`);
  check("wizard: resumes at step 3 after reload", await js(`/Step 3 of 6/.test(document.querySelector("main").innerText)`));
  check("wizard: skipped step is labelled", await js(`/Connect an indexer \\(skipped\\)/.test(document.querySelector(".cf-stepper").innerText)`));
  await tap(`document.querySelectorAll(".cf-stepper__step")[5]`);
  await wait(`/Step 6 of 6/.test(document.querySelector("main").innerText)`, 20);
  await wait(`!/Checking…/.test(document.querySelector("main").innerText)`, 30);
  await shot("wizard-review");
  check("wizard: review lists every choice", await js(`["Indexer", "Storage", "Titles", "Discovery", "Automation"].every((t) => document.querySelector(".cf-review").innerText.includes(t))`));
  check("wizard: unsupported plan cannot be turned on", await js(`!${byText("button", "Turn on")} && !${byText("button", "Yes, turn it on")}`) || await js(`!!${byText("button", "Save this setup")}`));
  check("wizard: no mode change from browsing the wizard", (await api("GET", "/autopilot")).json.mode === "assisted");
} catch (err) {
  check("script error", false, String(err.message ?? err));
} finally {
  // Restore everything this run touched.
  await api("PUT", "/discovery/goals", orig.goals);
  await api("PUT", "/scheduler/policy", orig.policy);
  await api("PUT", "/preferences", orig.prefs);
  await api("PUT", "/autopilot/mode", { mode: orig.mode, confirm: true });
  for (const r of (await api("GET", "/discovery/rules")).json) if (!orig.rules.includes(r.key)) await api("DELETE", `/discovery/rules/${encodeURIComponent(r.key)}`);
  const after = { goals: (await api("GET", "/discovery/goals")).json, mode: (await api("GET", "/autopilot")).json.mode, prefs: (await api("GET", "/preferences")).json };
  check("restored: goals, mode and preferences back to the starting values",
    JSON.stringify(after.goals) === JSON.stringify(orig.goals) && after.mode === orig.mode && JSON.stringify(after.prefs) === JSON.stringify(orig.prefs));
  writeFileSync(join(out, `${viewport}-results.json`), JSON.stringify(results, null, 2));
  chrome.kill();
  const failed = results.filter((r) => !r.ok).length;
  console.log(`${results.length - failed}/${results.length} passed`);
}
