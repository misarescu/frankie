#!/usr/bin/env node
// parity.mjs: compare the web UI against the M18 mock (docs/notes/m18-theme-mockup/index.html)
// element by element. Each check names an element in the mock and the matching one in the app,
// and the computed style properties that must agree. Exit 1 on any difference that the check
// does not allow. The data differs between the two, so this compares styles, not pixels; the
// walk's screenshots beside the mock's cover layout.
//
//   node parity.mjs <base-url> <checks.json> [--mock <file>] [--only <substring>] [--out <dir>]
//
// checks.json: { "auth": {"username": "${ADMIN_USER}", "password": "${ADMIN_PASSWORD}"},
//                "checks": [ {
//   "name": "framed button",
//   "mock": {"page": "board", "clicks": ["[data-set=\"board=list\"]"], "css": ".ph .b-g"},
//   "app":  {"path": "/projects/vfy/board", "clicks": [<locator>], "css": "..."}  or "role"/"name", "text", "label"
//   "props": ["outline-style", "@ratio"],                  computed properties, or a derived one:
//            @ratio  the element's width over its parent's, rounded to a tenth
//            @anim   how many of the element and its descendants run an animation
//            @font   the first family of font-family, unquoted
//            box-shadow drops the transparent shadows Tailwind stacks in front
//   "state": "focus" | "hover"                               put both elements in this state first
//   "allow": {"prop": "why the app differs on purpose"} } ] }
// A mock "page" is a value of the mock's page picker (#pg); "clicks" are CSS selectors inside it.
// Viewport: desktop 1440x900, light theme (the mock's checks cover dark).
import { createRequire } from "node:module";
import { readFileSync, mkdirSync, writeFileSync } from "node:fs";
import { homedir } from "node:os";
import { join, resolve, dirname } from "node:path";
import { fileURLToPath } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
const args = process.argv.slice(2);
const opt = (k, d) => { const i = args.indexOf(k); if (i < 0) return d; const v = args[i + 1]; args.splice(i, 2); return v; };
const mockFile = resolve(opt("--mock", join(here, "../../../../docs/notes/m18-theme-mockup/index.html")));
const only = opt("--only", "");
const out = opt("--out", "");
const [base, file] = args;
if (!base || !file) { console.error("usage: parity.mjs <base-url> <checks.json> [--mock f] [--only s] [--out dir]"); process.exit(2); }

const expand = (v) => JSON.parse(JSON.stringify(v).replace(/\$\{(\w+)\}/g, (_, k) => {
  if (process.env[k] === undefined) { console.error(`missing env ${k}`); process.exit(2); }
  return process.env[k];
}));
const spec = expand(JSON.parse(readFileSync(file, "utf8")));
const PW_DIR = process.env.FRANKIE_VERIFY_PLAYWRIGHT ?? join(homedir(), ".cache", "frankie-verify", "playwright");
const { chromium } = createRequire(join(PW_DIR, "noop.js"))("playwright");

const browser = await chromium.launch();
const viewport = { width: 1440, height: 900 };

// The mock runs its own checks on load and pages through every screen; wait them out.
const mock = await browser.newPage({ viewport });
await mock.emulateMedia({ reducedMotion: "reduce" });
await mock.goto("file://" + mockFile);
await mock.waitForFunction(() => !/Running checks/.test(document.getElementById("verdict").textContent) && !document.getElementById("prog").textContent.trim(), null, { timeout: 240000 });

const ctx = await browser.newContext({ viewport, colorScheme: "light" });
await ctx.addInitScript(() => { try { localStorage.setItem("frankie.theme", "light"); } catch { /* about:blank */ } });
if (spec.auth) {
  const r = await ctx.request.post(new URL("/api/auth/login", base).href, { data: spec.auth });
  if (!r.ok()) { console.error("login failed: " + r.status()); process.exit(2); }
}
const app = await ctx.newPage();

const locate = (page, l) => {
  if (typeof l === "string") return page.locator(l).first();
  if (l.css) return page.locator(l.css).nth(l.nth ?? 0);
  if (l.role) return page.getByRole(l.role, { name: l.name, exact: l.exact }).nth(l.nth ?? 0);
  if (l.text) return page.getByText(l.text, { exact: l.exact }).nth(l.nth ?? 0);
  if (l.label) return page.getByLabel(l.label, { exact: l.exact }).nth(l.nth ?? 0);
  throw new Error("bad locator " + JSON.stringify(l));
};

async function read(page, loc, props, state) {
  await loc.waitFor({ state: "visible", timeout: 10000 });
  if (state === "hover") await loc.hover();
  if (state === "focus") { await page.keyboard.press("Shift"); await loc.focus(); }
  return loc.evaluate((el, props) => {
    const cs = getComputedStyle(el);
    const anim = (e) => (getComputedStyle(e).animationName !== "none" ? 1 : 0) + [...e.children].reduce((n, c) => n + anim(c), 0);
    const o = {};
    for (const p of props) {
      if (p === "@ratio") o[p] = (el.getBoundingClientRect().width / el.parentElement.getBoundingClientRect().width).toFixed(1);
      else if (p === "@anim") o[p] = String(anim(el));
      else if (p === "@font") o[p] = cs.fontFamily.split(",")[0].replace(/["']/g, "").replace(/ Variable$/, "").trim();
      else if (p === "box-shadow") o[p] = cs.boxShadow.split(/, (?=rgb)/).filter((x) => !x.startsWith("rgba(0, 0, 0, 0)")).join(", ") || "none";
      else o[p] = cs.getPropertyValue(p);
    }
    return o;
  }, props);
}

const rows = [];
let fails = 0;
for (const c of spec.checks) {
  if (only && !c.name.includes(only)) continue;
  try {
    await mock.selectOption("#pg", c.mock.page);
    for (const s of c.mock.clicks ?? []) await mock.click(`#app ${s}`);
    await app.goto(new URL(c.app.path, base).href);
    await app.waitForLoadState("networkidle").catch(() => {});
    for (const s of c.app.clicks ?? []) await locate(app, s).click();
    const m = await read(mock, mock.locator(`#app ${c.mock.css}`).first(), c.props, c.state);
    const a = await read(app, locate(app, c.app), c.props, c.state);
    if (out) {
      mkdirSync(out, { recursive: true });
      const slug = c.name.replace(/\W+/g, "-");
      await locate(app, c.app).screenshot({ path: join(out, `${slug}.app.png`) }).catch(() => {});
      await mock.locator(`#app ${c.mock.css}`).first().screenshot({ path: join(out, `${slug}.mock.png`) }).catch(() => {});
    }
    for (const p of c.props) {
      const ok = m[p] === a[p];
      const allowed = !ok && c.allow?.[p];
      if (!ok && !allowed) fails++;
      rows.push({ check: c.name, prop: p, mock: m[p], app: a[p], result: ok ? "ok" : allowed ? `allowed: ${allowed}` : "DIFF" });
    }
  } catch (e) {
    fails++;
    rows.push({ check: c.name, prop: "-", mock: "", app: "", result: "ERROR " + String(e.message).split("\n")[0] });
  }
}
await browser.close();

for (const r of rows) if (r.result !== "ok") console.log(`${r.result.startsWith("allowed") ? "allow" : "FAIL "} ${r.check} | ${r.prop}: mock ${JSON.stringify(r.mock)} app ${JSON.stringify(r.app)}${r.result.startsWith("allowed") ? " (" + r.result.slice(9) + ")" : r.result.startsWith("ERROR") ? " " + r.result : ""}`);
console.log(`${rows.filter((r) => r.result === "ok").length} ok, ${fails} failing, of ${rows.length} property checks in ${new Set(rows.map((r) => r.check)).size} checks`);
if (out) writeFileSync(join(out, "parity.json"), JSON.stringify(rows, null, 2));
process.exit(fails ? 1 : 0);
