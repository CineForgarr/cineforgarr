// Chrome regression for the synthetic loopback demo. No package install,
// live provider, public host or existing demo is permitted.
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { mkdir, mkdtemp, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { tmpdir } from "node:os";

const [base, out] = process.argv.slice(2);
assert.match(base, /^http:\/\/(localhost|127\.0\.0\.1):8190$/);
assert.ok(out);
const password = process.env.FORGE_DEMO_TEST_PASSWORD;
assert.ok(password);
const profile = await mkdtemp(join(tmpdir(), "forge-chrome-"));
const child = spawn(process.env.CHROME ?? "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome", [
  "--headless=new", "--disable-gpu", "--no-first-run", "--no-default-browser-check", "--remote-debugging-port=0", `--user-data-dir=${profile}`, "about:blank",
], { stdio: "ignore" });
const delay = () => new Promise((resolve) => setTimeout(resolve, 65));
async function until(fn) {
  for (let i = 0; i < 125; i++) { try { const x = await fn(); if (x) return x; } catch {} await delay(); }
  throw new Error(`browser condition timed out: ${String(fn).slice(0, 170)}`);
}
let socket;
try {
  const port = await until(async () => Number((await readFile(join(profile, "DevToolsActivePort"), "utf8")).split("\n")[0]));
  const pages = await (await fetch(`http://127.0.0.1:${port}/json/list`)).json();
  socket = new WebSocket(pages.find((p) => p.type === "page").webSocketDebuggerUrl);
  const pending = new Map();
  const errors = [];
  let index = 0;
  socket.addEventListener("message", (msg) => {
    const data = JSON.parse(msg.data);
    if (data.method === "Runtime.exceptionThrown") errors.push(data.params.exceptionDetails.text);
    if (data.id && pending.has(data.id)) {
      const { resolve, reject } = pending.get(data.id);
      pending.delete(data.id);
      if (data.error) reject(new Error(data.error.message)); else resolve(data.result);
    }
  });
  await new Promise((resolve, reject) => { socket.addEventListener("open", resolve, { once: true }); socket.addEventListener("error", reject, { once: true }); });
  const cdp = (method, params = {}) => new Promise((resolve, reject) => { const id = ++index; pending.set(id, { resolve, reject }); socket.send(JSON.stringify({ id, method, params })); });
  const run = async (expression) => {
    const x = await cdp("Runtime.evaluate", { expression, returnByValue: true, awaitPromise: true });
    if (x.exceptionDetails) throw new Error(x.exceptionDetails.exception?.description ?? x.exceptionDetails.text);
    return x.result.value;
  };
  const call = (path) => run(`fetch('/api/v1${path}').then(r => { if (!r.ok) throw new Error(r.status); return r.json(); })`);
  const q = JSON.stringify;
  const visible = (sel) => until(() => run(`Boolean(document.querySelector(${q(sel)})?.offsetWidth)`));
  const findButton = (name, root = "main") => `[...document.querySelectorAll(${q(root + " button")})].find(b=>b.offsetWidth&&(b.textContent.trim()===${q(name)}||b.getAttribute("aria-label")===${q(name)}))`;
  const click = async (name, root) => {
    try { await until(() => run(`(() => { const b=${findButton(name, root)}; if (!b || b.disabled) return false; b.click(); return true; })()`)); }
    catch (error) { throw new Error(`could not click ${name}`, { cause: error }); }
  };
  const type = (sel, value) => run(`(() => { const i=document.querySelector(${q(sel)}); Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,"value").set.call(i,${q(value)});i.dispatchEvent(new Event("input",{bubbles:true})); })()`);
  const textSeen = (text, sel = "body") => until(() => run(`document.querySelector(${q(sel)})?.innerText.toLowerCase().includes(${q(text.toLowerCase())})`));
  const nav = (path) => cdp("Page.navigate", { url: base + path });
  const resize = (width, height) => cdp("Emulation.setDeviceMetricsOverride", { width, height, deviceScaleFactor: 1, mobile: false });
  const screenshot = async (name) => {
    const image = await cdp("Page.captureScreenshot", { format: "png", captureBeyondViewport: false });
    await writeFile(join(out, name + ".png"), Buffer.from(image.data, "base64"));
  };
  const layout = async (width, height, expected) => {
    await resize(width, height);
    await until(() => run(`innerWidth===${width}`));
    const data = await run(`(() => {
      const nav=[...document.querySelectorAll('nav[aria-label="Primary"]')].find(n=>n.offsetWidth);
      return {names:[...nav.querySelectorAll("a")].map(x=>x.textContent.trim().replace(/\\d+$/,"")),hasSettings:!!document.querySelector('.cf-mtop a[aria-label=Settings]')?.offsetWidth,overflow:document.documentElement.scrollWidth>innerWidth};
    })()`);
    assert.equal(data.names.length, expected);
    assert.ok(data.names.includes("Autopilot"));
    assert.equal(data.hasSettings, expected === 5);
    assert.equal(data.overflow, false);
  };
  await mkdir(out, { recursive: true });
  await cdp("Runtime.enable");
  await cdp("Page.enable");
  await cdp("Emulation.setEmulatedMedia", { features: [{ name: "prefers-reduced-motion", value: "reduce" }] });
  await nav("/");
  await visible("#user");
  await type("#user","forge-review");
  await type("#pw",password);
  await click("Sign in", "form");
  await visible(".fg-home");
  await layout(1440, 900, 6);
  await screenshot("home-desktop");
  await nav("/autopilot");
  await visible(".fg-autopilot");
  await textSeen("Pending approvals");
  await screenshot("autopilot-desktop");
  await layout(390, 844, 5);
  await screenshot("autopilot-mobile");
  await click("Create rule");
  await visible("[role=dialog] #rl");
  await click("Well-rated movies", "[role=dialog]");
  await type("#rl", "   ");
  await click("Continue", "[role=dialog]");
  await textSeen("Enter a rule name", "[role=dialog]");
  const label = "Browser verification " + Date.now();
  await type("#rl", label);
  await click("Continue", "[role=dialog]");
  await textSeen("Placement and limits".toUpperCase(), "[role=dialog]");
  await screenshot("rule-builder-mobile");
  await click("Continue", "[role=dialog]");
  await textSeen("Unsaved drafts cannot be previewed", "[role=dialog]");
  await screenshot("rule-review-mobile");
  await click("Save rule", "[role=dialog]");
  await textSeen(label, "main");
  const rule = await until(async () => (await call("/discovery/rules")).find((r) => r.label === label));
  assert.equal(rule.enabled, false);
  assert.equal(rule.min_rating, 7);
  await click(`Enable ${label}`);
  await until(async () => (await call("/discovery/rules")).some((r) => r.key === rule.key && r.enabled));
  const before = await call("/movies");
  await click("Preview Matches");
  await textSeen("Preview");
  await textSeen("rating 6.0 below 7.0");
  assert.deepEqual(await call("/movies"), before, "Preview must not admit a movie");
  await click(`Pause ${label}`);
  await until(async () => (await call("/discovery/rules")).some((r) => r.key === rule.key && !r.enabled));
  await click(`Duplicate ${label}`);
  await visible("[role=dialog] #rl");
  await click("Continue", "[role=dialog]");
  await visible("[role=dialog] #rprof");
  await click("Continue", "[role=dialog]");
  await textSeen("Unsaved drafts cannot be previewed", "[role=dialog]");
  await click("Save rule", "[role=dialog]");
  const copy = await until(async () => (await call("/discovery/rules")).find((r) => r.label === label + " copy"));
  assert.notEqual(copy.key, rule.key);
  for (const r of [copy, rule]) {
    await click(`Delete ${r.label}`);
    await click("Delete rule","[role=dialog]");
    await until(async () => !(await call("/discovery/rules")).some((x) => x.key === r.key));
  }
  const pendingProposal = (await call("/autopilot/proposals")).find((p) => !p.approved);
  assert.ok(pendingProposal);
  await click("Approve " + pendingProposal.title);
  await textSeen("is approved, not added yet");
  await until(async () => (await call("/autopilot/proposals")).some((p) => p.tmdb_id === pendingProposal.tmdb_id && p.approved));
  assert.equal(await run(`Boolean(${findButton("Approve " + pendingProposal.title)})`), false);
  const remaining = (await call("/autopilot/proposals")).filter((p) => !p.approved).length;
  await until(() => run(`(() => {
    const nav = [...document.querySelectorAll('nav[aria-label="Primary"]')].find(n=>n.offsetWidth);
    return Number(nav.querySelector('a[href="/autopilot"] .fg-tab__badge')?.textContent ?? 0) === ${remaining};
  })()`));
  assert.deepEqual(await call("/movies"), before, "Approval-only response must not claim admission");
  await nav("/discover");
  await visible(".fg-discover-search");
  await layout(820, 1180, 6);
  await type(".fg-discover-search input","910001");
  await click("Search");
  await textSeen("In library · Open");
  await screenshot("discover-tablet");
  await layout(744, 1133, 5);
  const target = (await call("/catalog/search?media=movie&q=910015")).results[0];
  assert.ok(target && !target.in_library);
  await type(".fg-discover-search input",String(target.tmdb_id));
  await click("Search");
  await textSeen("Add & monitor");
  await click("Add " + target.title);
  await textSeen("Add " + target.title, "[role=dialog]");
  await click("Review and add", "[role=dialog]");
  await textSeen("Add this movie?", "[role=dialog]");
  await click("Close dialog", "[role=dialog]");
  await type(".fg-discover-search input","definitely-no-title");
  await click("Search");
  await textSeen("No matches");
  await nav("/library");
  await visible(".fg-card");
  await textSeen("episodes");
  await screenshot("library-tablet");
  await nav("/activity");
  await textSeen("Downloads");
  assert.deepEqual(errors, []);
  console.log("PASS desktop/tablet/mobile, search and empty state, wizard validation/create/persist, preview with no admission, pause/duplicate/delete, confirmed approvals and library/activity.");
} finally {
  socket?.close();
  child.kill();
}
