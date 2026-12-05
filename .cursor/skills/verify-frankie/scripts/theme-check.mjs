#!/usr/bin/env node
// theme-check.mjs runs the M18 theme's checks (D223) on real pages, the same
// kinds of checks the approved mock ran on itself (docs/notes/m18-theme-mockup):
//
//   contrast   every visible text against its actual background, and against
//              the blueprint grid line behind it (WCAG 1.4.3, AA)
//   size       nothing under 11px; 11px to 12px only for uppercase mono labels
//   nontext    input and framed-button edges, rail fill and head (1.4.11, 3:1)
//   focus      each focusable element, focused by script, shows a ring of at
//              least 2px and 3:1 (2.4.7, 2.4.11)
//   axe        axe-core's WCAG 2.0-2.2 A and AA rules
//   blink      only the approvals count and a badge that says "waiting for you" blink
//   motion     animations move only opacity and transform, none flashes more
//              than 3 times a second, and none is left under reduced motion
//   reflow     at phone width the page does not scroll sideways (1.4.10)
//
// Usage: node theme-check.mjs <base-url> <paths.json> [--out dir] [--viewports desktop,phone] [--themes light,dark]
// paths.json is walk.mjs's format ({"auth": {...}, "paths": ["/x", {"path": "/y", "name": "y"}]}).
// Writes <out>/theme-check.json and prints one line per page; exit 1 on a failure.
// Needs axe-core next to Playwright (installed into the same folder on first use).
import { execFileSync } from "node:child_process";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { homedir } from "node:os";
import { dirname, extname, join } from "node:path";
import { fileURLToPath } from "node:url";

const PW_DIR = process.env.FRANKIE_VERIFY_PLAYWRIGHT ?? join(homedir(), ".cache", "frankie-verify", "playwright");
const EVIDENCE_ROOT = process.env.FRANKIE_VERIFY_EVIDENCE ?? join(homedir(), ".frankie-verify", "evidence");
const VIEWPORTS = { desktop: { width: 1440, height: 900 }, phone: { width: 390, height: 844, hasTouch: true, isMobile: true } };
const AXE_VERSION = "4.10.2";

const die = (m) => { console.error("theme-check: " + m); process.exit(2); };
const args = process.argv.slice(2);
const flags = {};
const pos = [];
for (let i = 0; i < args.length; i++) {
  if (args[i].startsWith("--")) flags[args[i].slice(2)] = args[++i];
  else pos.push(args[i]);
}
const [base, file] = pos;
if (!base || !file) die("usage: theme-check.mjs <base-url> <paths.json> [--out dir] [--viewports desktop,phone] [--themes light,dark]");
const spec = JSON.parse(readFileSync(file, "utf8"));
const out = flags.out ?? join(EVIDENCE_ROOT, "theme-check-" + new Date().toISOString().replace(/[:.]/g, "-"));
mkdirSync(out, { recursive: true });

if (!existsSync(join(PW_DIR, "node_modules", "axe-core"))) {
  execFileSync("npm", ["i", "--silent", "axe-core@" + AXE_VERSION], { cwd: PW_DIR, stdio: "inherit" });
}
const require = createRequire(join(PW_DIR, "package.json"));
const { chromium } = require("playwright");
const AXE = readFileSync(require.resolve("axe-core/axe.min.js"), "utf8");

const env = (s) => (typeof s === "string" ? s.replace(/\$\{?([A-Z_]+)\}?/g, (_, k) => process.env[k] ?? "") : s);

// measure runs in the page: everything read from the DOM at rest.
function measure() {
  const parse = (s) => {
    if (!s) return null;
    let m = s.match(/rgba?\(([^)]+)\)/);
    if (m) { const v = m[1].split(/[ ,/]+/).filter(Boolean).map(Number); return [v[0], v[1], v[2], v.length > 3 ? v[3] : 1]; }
    m = s.match(/color\(srgb ([^)]+)\)/);
    if (m) { const v = m[1].split(/[ /]+/).filter(Boolean).map(Number); return [v[0] * 255, v[1] * 255, v[2] * 255, v.length > 3 ? v[3] : 1]; }
    return null;
  };
  const over = (t, b) => { const a = t[3]; return [t[0] * a + b[0] * (1 - a), t[1] * a + b[1] * (1 - a), t[2] * a + b[2] * (1 - a), 1]; };
  const lum = (c) => { const f = (v) => { v /= 255; return v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4; }; return 0.2126 * f(c[0]) + 0.7152 * f(c[1]) + 0.0722 * f(c[2]); };
  const ratio = (a, b) => { const x = lum(a), y = lum(b); return (Math.max(x, y) + 0.05) / (Math.min(x, y) + 0.05); };
  const probe = document.createElement("span");
  document.body.appendChild(probe);
  const token = (n) => { probe.style.color = `var(${n})`; return parse(getComputedStyle(probe).color); };
  const gridC = token("--grid");
  function bgOf(el) {
    const layers = []; let grid = false; let n = el;
    while (n && n.nodeType === 1) {
      const cs = getComputedStyle(n);
      if (n.classList.contains("blueprint")) grid = true;
      const c = parse(cs.backgroundColor);
      if (c && c[3] > 0) { layers.push(c); if (c[3] >= 1) break; }
      n = n.parentElement;
    }
    let b = layers.pop() || parse(getComputedStyle(document.body).backgroundColor) || [255, 255, 255, 1];
    while (layers.length) b = over(layers.pop(), b);
    return { base: b, grid };
  }
  const opac = (el) => { let o = 1, n = el; while (n && n.nodeType === 1) { o *= parseFloat(getComputedStyle(n).opacity); n = n.parentElement; } return o; };
  const visible = (el) => {
    const r = el.getBoundingClientRect();
    if (r.width <= 1 || r.height <= 1) return false;
    const cs = getComputedStyle(el);
    return cs.visibility !== "hidden" && cs.display !== "none";
  };
  const inactive = (el) => !!el.closest(":disabled,[aria-disabled=true],[data-disabled]");
  const short = (t) => t.replace(/\s+/g, " ").trim().slice(0, 48);
  const res = { contrast: [], size: [], nontext: [] };
  const seen = new Set();
  const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
  let t;
  while ((t = walker.nextNode())) {
    if (!t.textContent.trim()) continue;
    const el = t.parentElement;
    if (!el || seen.has(el) || !visible(el) || el.closest("[hidden],[aria-hidden=true],script,style,svg,.sr-only,.cm-editor")) continue;
    seen.add(el);
    const cs = getComputedStyle(el);
    let fg = parse(cs.color);
    if (!fg) continue;
    const { base: b, grid } = bgOf(el);
    fg = [fg[0], fg[1], fg[2], fg[3] * opac(el)];
    let r = ratio(over(fg, b), b);
    if (grid) { const gb = over(gridC, b); r = Math.min(r, ratio(over(fg, gb), gb)); }
    const px = parseFloat(cs.fontSize), w = parseInt(cs.fontWeight, 10);
    const large = px >= 24 || (px >= 18.66 && w >= 700);
    const need = large ? 3 : 4.5;
    const text = short(t.textContent);
    if (!inactive(el)) res.contrast.push({ ok: r >= need, r: +r.toFixed(2), need, text });
    const label = cs.textTransform === "uppercase" && /Mono/.test(cs.fontFamily);
    res.size.push({ ok: px >= 12 || (px >= 11 && label), px, text, label });
  }
  const edge = (el, color, what, host) => {
    if (!color || inactive(el)) return;
    const b = bgOf(host ?? el.parentElement).base;
    const r = ratio(over(color, b), b);
    res.nontext.push({ ok: r >= 3, r: +r.toFixed(2), what, text: short(el.textContent || el.getAttribute("aria-label") || el.tagName) });
  };
  for (const el of document.querySelectorAll("input:not([type=checkbox]):not([type=radio]):not([type=hidden]),textarea,select")) if (visible(el)) edge(el, parse(getComputedStyle(el).borderTopColor), "input edge");
  // A checkbox draws its frame as an outline (D225).
  for (const el of document.querySelectorAll("[data-slot=checkbox]")) if (visible(el)) {
    const cs = getComputedStyle(el);
    edge(el, parse(cs.outlineStyle !== "none" ? cs.outlineColor : cs.borderTopColor), "checkbox edge");
  }
  for (const el of document.querySelectorAll("[data-slot=button].border")) if (visible(el)) edge(el, parse(getComputedStyle(el).borderTopColor), "button edge");
  for (const el of document.querySelectorAll(".rail")) if (visible(el)) {
    const fill = el.querySelector(".rail-fill"), head = el.querySelector(".rail-head");
    if (fill.getBoundingClientRect().width > 0) {
      // A finished rail's fill is a gradient from --ok through --ok-hi: measure both.
      const c = parse(getComputedStyle(fill).backgroundColor);
      if (c && c[3] > 0) edge(el, c, "rail fill", el.parentElement);
      else for (const t of ["--ok", "--ok-hi"]) edge(el, token(t), "rail fill " + t, el.parentElement);
    }
    edge(el, parse(getComputedStyle(head).backgroundColor), "rail head", el.parentElement);
  }
  probe.remove();
  res.reflow = { scrollWidth: document.documentElement.scrollWidth, clientWidth: document.documentElement.clientWidth };
  res.fonts = [...document.fonts].filter((f) => f.status === "loaded").map((f) => f.family);
  return res;
}

// focusRings focuses each focusable element in turn and reads its ring.
function focusRings() {
  const parse = (s) => { const m = s && s.match(/rgba?\(([^)]+)\)/); if (!m) return null; const v = m[1].split(/[ ,/]+/).filter(Boolean).map(Number); return [v[0], v[1], v[2], v.length > 3 ? v[3] : 1]; };
  const lum = (c) => { const f = (v) => { v /= 255; return v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4; }; return 0.2126 * f(c[0]) + 0.7152 * f(c[1]) + 0.0722 * f(c[2]); };
  const ratio = (a, b) => { const x = lum(a), y = lum(b); return (Math.max(x, y) + 0.05) / (Math.min(x, y) + 0.05); };
  const bg = (el) => { let n = el; while (n && n.nodeType === 1) { const c = parse(getComputedStyle(n).backgroundColor); if (c && c[3] >= 1) return c; n = n.parentElement; } return parse(getComputedStyle(document.body).backgroundColor); };
  const out = [];
  const els = [...document.querySelectorAll("a[href],button,input,select,textarea,[tabindex='0']")].filter((el) => {
    const r = el.getBoundingClientRect();
    return r.width > 1 && r.height > 1 && !el.disabled && !el.closest("[aria-hidden=true],.cm-editor");
  }).slice(0, 80);
  for (const el of els) {
    el.focus({ preventScroll: true });
    if (document.activeElement !== el) continue;
    const cs = getComputedStyle(el);
    const c = parse(cs.outlineColor);
    const outline = cs.outlineStyle !== "none" && parseFloat(cs.outlineWidth) >= 2;
    const shadow = cs.boxShadow && cs.boxShadow !== "none";
    const r = c ? ratio(c, bg(el.parentElement)) : 0;
    out.push({ ok: (outline && r >= 3) || shadow, r: +r.toFixed(2), how: outline ? "outline" : shadow ? "shadow" : "none", text: (el.textContent || el.getAttribute("aria-label") || el.tagName).replace(/\s+/g, " ").trim().slice(0, 40) });
    el.blur();
  }
  return out;
}

// motion lists the running animations: what they move, how fast, and which
// elements blink with the heartbeat.
function motion() {
  const anims = document.getAnimations();
  const names = {};
  const blinkers = [];
  for (const a of anims) {
    const n = a.animationName;
    if (!n) continue;
    const kf = a.effect.getKeyframes();
    const props = new Set(); let lo = 1, hi = 0;
    for (const k of kf) for (const p in k) {
      if (["offset", "computedOffset", "easing", "composite"].includes(p)) continue;
      props.add(p);
      if (p === "opacity") { lo = Math.min(lo, +k[p]); hi = Math.max(hi, +k[p]); }
    }
    names[n] = { props: [...props], dur: a.effect.getTiming().duration, swing: +(hi - lo).toFixed(2) };
    if (n === "hb") {
      const t = a.effect.target;
      const host = t.closest("[aria-label$=waiting],[data-slot=waiting-count]") ? "approvals count" : t.closest("[data-slot=badge]") ? "badge: " + t.closest("[data-slot=badge]").textContent.trim() : "other: " + (t.parentElement?.textContent ?? "").trim().slice(0, 40);
      blinkers.push(host);
    }
  }
  return { count: anims.length, names, blinkers };
}

// A path's "mock" entries answer matching requests as in walk.mjs: JSON, or a
// file from the skill's folder for an image another change's endpoint serves.
const SKILL_DIR = join(dirname(fileURLToPath(import.meta.url)), "..");
const FILE_TYPES = { ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".webp": "image/webp", ".gif": "image/gif", ".svg": "image/svg+xml" };
const mockResponse = (m) =>
  m.file
    ? { status: m.status ?? 200, contentType: FILE_TYPES[extname(m.file).toLowerCase()] ?? "application/octet-stream", body: readFileSync(join(SKILL_DIR, m.file)) }
    : { status: m.status ?? 200, contentType: "application/json", body: JSON.stringify(m.json) };
const urlMatches = (pattern, url) =>
  pattern.length > 2 && pattern.startsWith("/") && pattern.endsWith("/") ? new RegExp(pattern.slice(1, -1)).test(url) : url.includes(pattern);

const browser = await chromium.launch();
const viewports = (flags.viewports ?? "desktop,phone").split(",");
const themes = (flags.themes ?? "light,dark").split(",");
let cookies = null;
if (spec.auth) {
  const tmp = await browser.newContext();
  const resp = await tmp.request.post(new URL("/api/auth/login", base).href, { data: { username: env(spec.auth.username), password: env(spec.auth.password) } });
  if (!resp.ok()) die("auth login failed with status " + resp.status());
  cookies = (await tmp.storageState()).cookies;
  await tmp.close();
}

const report = [];
let failed = 0;
const allowedProps = new Set(["opacity", "transform", "rotate", "scale", "translate"]);
for (const raw of spec.paths) {
  const p = typeof raw === "string" ? { path: raw } : raw;
  const name = p.name ?? (p.path.replace(/[^a-z0-9]+/gi, "-").replace(/^-|-$/g, "") || "root");
  for (const viewport of viewports) for (const theme of themes) {
    const fails = [];
    const r = { name, path: p.path, viewport, theme };
    for (const reduced of [true, false]) {
      const ctx = await browser.newContext({ ...VIEWPORTS[viewport], viewport: { width: VIEWPORTS[viewport].width, height: VIEWPORTS[viewport].height }, colorScheme: theme, reducedMotion: reduced ? "reduce" : "no-preference" });
      if (cookies && p.auth !== null) await ctx.addCookies(cookies);
      await ctx.addInitScript((t) => { try { localStorage.setItem("frankie.theme", t); } catch {} }, theme);
      const page = await ctx.newPage();
      for (const m of p.mock ?? []) await page.route((u) => urlMatches(m.url, u.href), (route) => route.fulfill(mockResponse(m)).catch(() => {}));
      await page.goto(new URL(p.path, base).href, { waitUntil: "networkidle" }).catch(() => {});
      await page.evaluate(() => document.fonts.ready);
      await page.waitForTimeout(300);
      if (reduced) {
        const m = await page.evaluate(measure);
        r.motionLeftReduced = (await page.evaluate(motion)).count;
        if (r.motionLeftReduced > 0) fails.push(`${r.motionLeftReduced} animations run under reduced motion`);
        const bad = (k) => m[k].filter((x) => !x.ok);
        r.contrast = { measured: m.contrast.length, lowest: Math.min(...m.contrast.map((x) => x.r)), failing: bad("contrast") };
        r.size = { measured: m.size.length, smallest: Math.min(...m.size.map((x) => x.px)), failing: bad("size") };
        r.nontext = { measured: m.nontext.length, failing: bad("nontext") };
        r.fonts = [...new Set(m.fonts)];
        for (const k of ["contrast", "size", "nontext"]) if (r[k].failing.length) fails.push(`${k}: ${r[k].failing.slice(0, 3).map((x) => `"${x.text}" ${x.r ?? x.px}${x.what ? " " + x.what : ""}`).join("; ")}`);
        if (viewport === "phone" && m.reflow.scrollWidth > m.reflow.clientWidth + 1) fails.push(`scrolls sideways by ${m.reflow.scrollWidth - m.reflow.clientWidth}px`);
        r.reflow = m.reflow;
        await page.addScriptTag({ content: AXE });
        // The frame's pinned bars (the phone's top bar and tab bar, the
        // sidebar) cover whatever scrolled under them; axe then counts those
        // controls as obscured. Unpin them for the rules, as the mock's own
        // checks do (D225).
        await page.addStyleTag({ content: ".sticky{position:static!important}" });
        const axe = await page.evaluate(async () => {
          const res = await window.axe.run(document, { runOnly: { type: "tag", values: ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"] }, resultTypes: ["violations"] });
          return res.violations.map((v) => ({ id: v.id, impact: v.impact, help: v.help, nodes: v.nodes.length, targets: v.nodes.slice(0, 3).map((n) => n.target.join(" ")) }));
        });
        r.axe = axe;
        for (const v of axe) fails.push(`axe ${v.id} (${v.impact}) x${v.nodes}: ${v.targets.join("; ")}`);
        const rings = await page.evaluate(focusRings);
        r.focus = { measured: rings.length, failing: rings.filter((x) => !x.ok) };
        if (r.focus.failing.length) fails.push(`focus: ${r.focus.failing.slice(0, 3).map((x) => `"${x.text}" ${x.how} ${x.r}`).join("; ")}`);
      } else {
        const mo = await page.evaluate(motion);
        r.motion = mo;
        for (const [n, v] of Object.entries(mo.names)) {
          if (!v.props.every((x) => allowedProps.has(x))) fails.push(`${n} animates ${v.props.join(", ")}`);
          if (v.swing >= 0.5 && 1000 / v.dur > 3) fails.push(`${n} flashes ${(1000 / v.dur).toFixed(1)} times a second`);
        }
        const strays = mo.blinkers.filter((b) => b !== "approvals count" && !/^badge: .*waiting for you/i.test(b));
        if (strays.length) fails.push(`blinks where it should not: ${strays.join("; ")}`);
      }
      await ctx.close();
    }
    r.fails = fails;
    report.push(r);
    if (fails.length) failed++;
    console.log((fails.length ? "FAIL  " : "ok    ") + `${name} ${viewport} ${theme}  contrast>=${r.contrast.lowest} text>=${r.size.smallest}px axe=${r.axe.length} blink=[${r.motion.blinkers.join(", ")}]` + (fails.length ? "\n      " + fails.join("\n      ") : ""));
  }
}
await browser.close();
writeFileSync(join(out, "theme-check.json"), JSON.stringify(report, null, 2));
console.log(`${report.length - failed} of ${report.length} page loads pass; report: ${join(out, "theme-check.json")}`);
process.exit(failed ? 1 : 0);
