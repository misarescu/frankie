#!/usr/bin/env node
// walk.mjs: load every page of the web UI in a fresh headless Chromium, in each
// viewport and theme, and report what went wrong: console errors, uncaught page
// errors and /api responses with status >= 400 that the paths file does not
// expect. Takes a full-page screenshot of each. Page-agnostic: it knows nothing
// about Frankie's pages beyond the frankie.theme localStorage key.
//
//   node walk.mjs <base-url> <paths.json> [--out <dir>] [--viewports desktop,phone] [--themes light,dark]
//   node walk.mjs --history <base-url> <steps.json> [--out <dir>] [--viewport desktop] [--theme light]
//   node walk.mjs --flow <base-url> <flow.json>[,<flow.json>...] [--out <dir>] [--viewports desktop,phone] [--themes light,dark]
//
// paths.json is an array of paths, or an object:
//   { "auth":    {"username": "verifier", "password": "..."},  sign in via /api/auth/login before loading (M10), ${NAME} from the environment; per-path "auth": null skips
//     "storage": {"frankie.project": "vfy"},                   localStorage set before every load
//     "expect":  [{"url": "/api/gates/", "status": 503}],      /api failures allowed on every page
//     "ignoreConsole": ["regex"],                              console errors to ignore
//     "paths": ["/projects/vfy/board",
//               {"path": "/issues/nope", "name": "issue-missing", "expect": [{"url": "/api/issues/nope", "status": 404}]}] }
// An expect entry's url is a substring of the request URL, or /regex/; status
// is a number, a list of numbers, or "any". Status 0 is a request that failed
// without a response (connection refused, reset).
//
// A path entry can also hold:
//   "slow":    [{"url": "/\\/api\\/runs(\\?|$)/", "ms": 6000}]  hold matching requests that long
//              before sending them, to see the page while they are out (a cold load
//              on a busy control plane). The load counts as settled after they answer.
//   "absent":  ["Live", {"role": "status", "name": "..."}]  must never be visible: sampled
//              every 100 ms from navigation until settled, and once after. A string is
//              an exact text match; an object is a locator as in --history. The first
//              sighting is screenshotted as <name>.<viewport>.<theme>.absent.png.
//   "present": ["Finished"]  must be visible once the load has settled (1 s grace).
//   "mock":    [{"url": "/\\/api\\/runs(\\?|$)/", "json": []}]  answer matching requests with
//              this JSON (status 200, or "status") instead of sending them, to see the page
//              when the API leaves something out (a run older than the newest the list
//              returns). A mock wins over a slow entry for the same URL.
//              {"url": ..., "file": "features/fixtures/x.png"} answers with that file instead
//              (a path from the skill's folder; the type follows its extension), for an image
//              the page loads from an endpoint another change has not built yet.
//   "viewports": ["desktop"]  load this path in only these of the walk's viewports (a check of
//              something the phone layout hides, such as the sidebar).
//   "budget":  4  most times one GET /api URL (path and query) may be requested
//              between navigation and settling; null turns it off. Default 4, or the
//              file's top-level "budget", or --budget. Event streams are not counted.
//
// steps.json for --history is { "storage": {...}, "expect": [...], "steps": [step, ...] }, a
// step being {"goto": "<path>"} or {"click": <locator>} (locator: {"role", "name"} |
// {"text"} | {"label"} | {"placeholder"} | {"css"}, with "exact" and "nth"); a
// step that should not change the URL says "sameUrl": true. It runs the steps,
// recording each URL and the page's first h1, then walks back to the first
// (reloading at each), then forward to the last, and checks every URL and h1
// comes back.
//
// --flow takes flow files: scripted steps that interact with the app, run once per viewport and theme:
//   { "name": "x", "auth": {...}, "storage": {...}, "expect": [...], "ignoreConsole": [...],   as above
//     "viewports": ["desktop"], "themes": ["light"],     narrow this flow
//     "setup": [step, ...],                              run first, in every combination
//     "steps": [step, ...] }
// Strings anywhere in the file may hold ${NAME}, replaced from the environment (a missing one stops the
// walk), so credentials and ports stay out of the file. A step is an object with one action key:
//   {"goto": "/path"}                        a full page load: it drops what the app keeps in memory, so
//                                            after the first one move with links
//   {"click": L} {"check": L} {"hover": L}   L is a locator as above, plus "within": L to search inside another
//   {"fill": L, "value": "text"}             an input, or a contenteditable such as a code editor
//   {"edit": L, "from": "a", "to": "b"}      read the field's text, replace the first "a" (it must be there), fill it back
//   {"select": L, "value": "label or value"}
//   {"press": "Escape"}  {"press": "Control+a", "on": L}
//   {"waitFor": L, "state": "visible"|"hidden", "hasText": "x"}   default visible; hasText keeps matches containing x
//   {"expectPresent": L, "hasText": "x", "enabled": true|false, "checked": true|false, "count": 2}
//   {"expectAbsent": L}                      hidden within 3 s
//   {"expectUrl": "/projects/vfy/workflows?workflow=a"}   substring of path and query, or /regex/
//   {"screenshot": "name", "full": true}     <out>/<flow>.<viewport>.<theme>.<name>.png
//   {"request": {"method": "POST", "url": "${FAKE_GH}/_control/reset", "json": {}, "headers": {}, "status": 200, "bodyIncludes": ["text"]}}
// Any step may carry "note" (shown in the report instead of the step's JSON). A failed step stops that
// combination and takes <flow>.<viewport>.<theme>.failed.png; console, page and /api errors fail it too.
// Writes <out>/flows.json.
//
// Writes <out>/report.json (or history.json) and the screenshots; exit 0 when
// nothing unexpected happened, 1 otherwise. --out defaults to
// $FRANKIE_VERIFY_EVIDENCE/walk-<time> (~/.frankie-verify/evidence/...).
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { homedir } from "node:os";
import { dirname, extname, join } from "node:path";
import { fileURLToPath } from "node:url";

const PW_DIR = process.env.FRANKIE_VERIFY_PLAYWRIGHT ?? join(homedir(), ".cache", "frankie-verify", "playwright");
const EVIDENCE_ROOT = process.env.FRANKIE_VERIFY_EVIDENCE ?? join(homedir(), ".frankie-verify", "evidence");
const VIEWPORTS = { desktop: { width: 1440, height: 900 }, phone: { width: 390, height: 844 } };
const TOUCH = { phone: { hasTouch: true, isMobile: true } };
const LOAD_TIMEOUT = Number(process.env.FRANKIE_VERIFY_TIMEOUT_MS ?? 15000);
const IDLE_MS = 500;
// A page asks for a URL once, again when its first answers or an event stream's
// replay make it stale, and maybe once more on a poll before the load settles;
// four leaves one spare. The run page's replay refetch (#181) asked 5-10 times for
// each seeded run and 42 times on a real one.
const BUDGET = 4;
const SAMPLE_MS = 100;

function die(msg) {
  console.error("walk: " + msg);
  process.exit(2);
}

function parse(argv) {
  const flags = {}, pos = [];
  for (let i = 0; i < argv.length; i++) {
    const a = argv[i];
    if (a === "--history") flags.history = true;
    else if (a === "--flow") flags.flow = true;
    else if (a.startsWith("--")) flags[a.slice(2)] = argv[++i] ?? die(a + " needs a value");
    else pos.push(a);
  }
  return { flags, pos };
}

const SKILL_DIR = join(dirname(fileURLToPath(import.meta.url)), "..");
const FILE_TYPES = { ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".webp": "image/webp", ".gif": "image/gif", ".svg": "image/svg+xml" };
// mockResponse is what a "mock" entry answers with: a file's bytes or JSON.
const mockResponse = (m) =>
  m.file
    ? { status: m.status ?? 200, contentType: FILE_TYPES[extname(m.file).toLowerCase()] ?? "application/octet-stream", body: readFileSync(join(SKILL_DIR, m.file)) }
    : { status: m.status ?? 200, contentType: "application/json", body: JSON.stringify(m.json) };
const matches = (pattern, url) =>
  pattern.length > 2 && pattern.startsWith("/") && pattern.endsWith("/") ? new RegExp(pattern.slice(1, -1)).test(url) : url.includes(pattern);

function expected(list, url, status) {
  return list.some((e) => matches(e.url, url) && (e.status === "any" || (Array.isArray(e.status) ? e.status.includes(status) : e.status === status)));
}

// watch records what goes wrong on a page and tracks its requests in flight,
// leaving out event streams, which stay open as long as the page does.
function watch(page, expect, ignoreConsole) {
  const seen = { consoleErrors: [], pageErrors: [], apiErrors: [], expectedApiErrors: [] };
  const inflight = new Set();
  // gets counts GET /api requests by path and query, streams left out.
  const gets = new Map();
  let lastChange = Date.now();
  const streaming = (req) => req.resourceType() === "eventsource" || /\/stream(\?|$)/.test(req.url());
  page.on("request", (req) => {
    if (streaming(req)) return;
    inflight.add(req);
    lastChange = Date.now();
    const u = new URL(req.url());
    if (req.method() === "GET" && u.pathname.startsWith("/api/")) gets.set(u.pathname + u.search, (gets.get(u.pathname + u.search) ?? 0) + 1);
  });
  const done = (req) => { if (inflight.delete(req)) lastChange = Date.now(); };
  page.on("requestfinished", done);
  page.on("requestfailed", (req) => {
    done(req);
    const err = req.failure()?.errorText ?? "";
    // Aborted requests are the page's own doing (navigation, a closed stream).
    if (!new URL(req.url()).pathname.startsWith("/api/") || err.includes("ERR_ABORTED")) return;
    const rec = { method: req.method(), url: req.url(), status: 0, error: err };
    (expected(expect, req.url(), 0) ? seen.expectedApiErrors : seen.apiErrors).push(rec);
  });
  page.on("response", (res) => {
    if (res.status() < 400 || !new URL(res.url()).pathname.startsWith("/api/")) return;
    const rec = { method: res.request().method(), url: res.url(), status: res.status() };
    (expected(expect, res.url(), res.status()) ? seen.expectedApiErrors : seen.apiErrors).push(rec);
  });
  page.on("pageerror", (e) => seen.pageErrors.push(String(e.stack ?? e.message ?? e)));
  page.on("console", (msg) => {
    if (msg.type() !== "error") return;
    const text = msg.text();
    if (ignoreConsole.some((re) => new RegExp(re).test(text))) return;
    // Chromium logs every failed resource load; an expected /api status is not an error.
    const m = /status of (\d+)/.exec(text);
    const loc = msg.location()?.url ?? "";
    if (/^Failed to load resource/.test(text) && expected(expect, loc, m ? Number(m[1]) : 0)) return;
    seen.consoleErrors.push(loc ? text + " (" + loc + ")" : text);
  });
  // idle resolves once no request has been in flight for IDLE_MS, or false at the timeout.
  // The clock starts at the call, so requests an action starts a moment later still count.
  const idle = async () => {
    lastChange = Date.now();
    const until = lastChange + LOAD_TIMEOUT;
    while (Date.now() < until) {
      if (inflight.size === 0 && Date.now() - lastChange >= IDLE_MS) return true;
      await new Promise((r) => setTimeout(r, 100));
    }
    return false;
  };
  return { seen, idle, gets };
}

const authCookieCache = new Map();

async function authCookies(browser, base, auth) {
  auth = expand(auth);
  if (!auth || !auth.username || !auth.password) return [];
  const key = base + "\0" + auth.username;
  if (authCookieCache.has(key)) return authCookieCache.get(key);
  const tmp = await browser.newContext();
  try {
    const resp = await tmp.request.post(new URL("/api/auth/login", base).href, {
      data: { username: auth.username, password: auth.password },
    });
    if (!resp.ok()) die("auth login failed with status " + resp.status());
    const state = await tmp.storageState();
    authCookieCache.set(key, state.cookies);
    return state.cookies;
  } finally {
    await tmp.close();
  }
}

async function context(browser, viewport, theme, storage, base, auth) {
  const ctx = await browser.newContext({ ...TOUCH[viewport], viewport: VIEWPORTS[viewport] ?? die("unknown viewport " + viewport), colorScheme: theme === "dark" ? "dark" : "light" });
  await ctx.addInitScript(({ theme, storage }) => {
    try {
      localStorage.setItem("frankie.theme", theme);
      for (const [k, v] of Object.entries(storage)) localStorage.setItem(k, v);
    } catch {
      // about:blank has no storage
    }
  }, { theme, storage });
  const cookies = await authCookies(browser, base, auth);
  if (cookies.length > 0) await ctx.addCookies(cookies);
  return ctx;
}

const slug = (s) => s.replace(/^\/+/, "").replace(/[^a-zA-Z0-9]+/g, "-").replace(/^-|-$/g, "") || "root";
// brief is the first line of each distinct problem, for the console; report.json has them whole.
const first = (s) => String(s).split("\n")[0];
const brief = (list) => [...new Set(list.filter(Boolean).map(first))].join(" | ");
const ok = (s) => s.consoleErrors.length === 0 && s.pageErrors.length === 0 && s.apiErrors.length === 0;
const heading = (page) => page.locator("h1").first().innerText({ timeout: 1000 }).catch(() => null);

async function walkPaths(browser, base, spec, out, flags) {
  const viewports = (flags.viewports ?? "desktop,phone").split(",");
  const themes = (flags.themes ?? "light,dark").split(",");
  const results = [];
  for (const entry of spec.paths) {
    const p = typeof entry === "string" ? { path: entry } : entry;
    const name = p.name ?? slug(p.path);
    for (const viewport of viewports.filter((v) => !p.viewports || p.viewports.includes(v))) {
      for (const theme of themes) {
        const auth = p.auth !== undefined ? p.auth : spec.auth;
        const ctx = await context(browser, viewport, theme, { ...(spec.storage ?? {}), ...(p.storage ?? {}) }, base, auth);
        const page = await ctx.newPage();
        const { seen, idle, gets } = watch(page, [...(spec.expect ?? []), ...(p.expect ?? [])], spec.ignoreConsole ?? []);
        for (const s of p.slow ?? []) {
          await page.route((u) => matches(s.url, u.href), async (route) => {
            await new Promise((r) => setTimeout(r, s.ms));
            await route.continue().catch(() => {});
          });
        }
        for (const m of p.mock ?? []) {
          await page.route((u) => matches(m.url, u.href), (route) =>
            route.fulfill(mockResponse(m)).catch(() => {}));
        }
        const stem = join(out, name + "." + viewport + "." + theme);
        const t0 = Date.now();
        const absent = (p.absent ?? []).map((t) => ({ t, loc: textLocator(page, t), seen: null }));
        let loading = true;
        const sample = async () => {
          for (const a of absent) {
            if (a.seen || !(await visible(a.loc))) continue;
            a.seen = { atMs: Date.now() - t0, screenshot: stem + ".absent.png" };
            await page.screenshot({ path: a.seen.screenshot, fullPage: true }).catch(() => {});
          }
        };
        const sampler = (async () => {
          while (loading) {
            await sample();
            await new Promise((r) => setTimeout(r, SAMPLE_MS));
          }
        })();
        let loadError = null, settled = false;
        try {
          await page.goto(new URL(p.path, base).href, { waitUntil: "load", timeout: LOAD_TIMEOUT });
          settled = await idle();
        } catch (e) {
          loadError = String(e.message).split("\n")[0];
        }
        loading = false;
        await sampler;
        await sample();
        const missing = [];
        for (const t of p.present ?? []) {
          const loc = textLocator(page, t);
          if (!(await loc.first().waitFor({ state: "visible", timeout: 1000 }).then(() => true, () => visible(loc)))) missing.push(t);
        }
        const budget = p.budget !== undefined ? p.budget : spec.budget !== undefined ? spec.budget : flags.budget !== undefined ? Number(flags.budget) : BUDGET;
        const requests = Object.fromEntries([...gets].filter(([, n]) => n > 1).sort((a, b) => b[1] - a[1]));
        const overBudget = budget === null ? [] : Object.entries(requests).filter(([, n]) => n > budget).map(([url, n]) => ({ url, n }));
        const shot = stem + ".png";
        await page.screenshot({ path: shot, fullPage: true }).catch(() => {});
        const seenAbsent = absent.filter((a) => a.seen).map((a) => ({ text: a.t, ...a.seen }));
        const r = { name, path: p.path, viewport, theme, url: page.url(), h1: await heading(page), screenshot: shot, settled, loadError, slow: p.slow ?? [], mock: (p.mock ?? []).map((m) => m.url),
          seenAbsent, missingPresent: missing, budget, overBudget, requests, ...seen };
        r.ok = ok(seen) && !loadError && seenAbsent.length === 0 && missing.length === 0 && overBudget.length === 0;
        results.push(r);
        console.log((r.ok ? "ok    " : "FAIL  ") + name + " " + viewport + " " + theme + (settled ? "" : " (network never idle)") +
          (r.ok ? "" : ": " + brief([loadError, ...seen.pageErrors, ...seen.consoleErrors, ...seen.apiErrors.map((a) => a.method + " " + a.url + " " + a.status),
            ...seenAbsent.map((a) => "showed " + JSON.stringify(a.text) + " at " + a.atMs + " ms"), ...missing.map((t) => "never showed " + JSON.stringify(t)),
            ...overBudget.map((o) => "GET " + o.url + " " + o.n + " times (budget " + budget + ")")])));
        await ctx.close();
      }
    }
  }
  const report = { base, at: new Date().toISOString(), ok: results.every((r) => r.ok), results };
  writeFileSync(join(out, "report.json"), JSON.stringify(report, null, 2));
  return report.ok;
}

// textLocator is an exact text match for a string, else a locator object as in locate.
const textLocator = (page, t) => (typeof t === "string" ? page.getByText(t, { exact: true }) : locate(page, t, true));
const visible = (loc) => loc.filter({ visible: true }).count().then((n) => n > 0, () => false);

function locate(page, l, all = false) {
  if (l.within) page = locate(page, l.within);
  let loc;
  if (l.role) loc = page.getByRole(l.role, { ...(l.name ? { name: l.name } : {}), exact: l.exact === true });
  else if (l.text) loc = page.getByText(l.text, { exact: l.exact === true });
  else if (l.label) loc = page.getByLabel(l.label, { exact: l.exact === true });
  else if (l.placeholder) loc = page.getByPlaceholder(l.placeholder, { exact: l.exact === true });
  else if (l.css) loc = page.locator(l.css);
  else die("a click needs role, text, label, placeholder or css: " + JSON.stringify(l));
  if (l.nth !== undefined) return loc.nth(l.nth);
  return all ? loc : loc.first();
}

// expand replaces ${NAME} in every string of a parsed flow file from the environment.
function expand(value) {
  if (typeof value === "string") return value.replace(/\$\{([A-Z0-9_]+)\}/g, (_, name) => process.env[name] ?? die("flow file uses ${" + name + "} and it is not set"));
  if (Array.isArray(value)) return value.map(expand);
  if (value && typeof value === "object") return Object.fromEntries(Object.entries(value).map(([k, v]) => [k, expand(v)]));
  return value;
}

const ACTIONS = ["goto", "click", "check", "hover", "fill", "edit", "select", "press", "waitFor", "expectPresent", "expectAbsent", "expectUrl", "screenshot", "request"];
const actionOf = (step) => ACTIONS.find((a) => step[a] !== undefined) ?? die("a flow step needs one of " + ACTIONS.join(", ") + ": " + JSON.stringify(step));
const urlMatches = (want, got) => (want.length > 2 && want.startsWith("/") && want.endsWith("/") ? new RegExp(want.slice(1, -1)).test(got) : got.includes(want));
const pathAndQuery = (page) => { const u = new URL(page.url()); return u.pathname + u.search; };

// runStep performs one flow step and throws with the reason when it does not hold.
async function runStep(page, base, step, stem) {
  const action = actionOf(step);
  const t = LOAD_TIMEOUT;
  const arg = step[action];
  const withText = (loc) => (step.hasText !== undefined ? loc.filter({ hasText: step.hasText }) : loc);
  switch (action) {
    case "goto": await page.goto(new URL(arg, base).href, { waitUntil: "load", timeout: t }); break;
    case "click": await locate(page, arg).click({ timeout: t }); break;
    case "check": await locate(page, arg).check({ timeout: t }); break;
    case "hover": await locate(page, arg).hover({ timeout: t }); break;
    case "fill": await locate(page, arg).fill(String(step.value ?? die("fill needs value")), { timeout: t }); break;
    case "edit": {
      const loc = locate(page, arg);
      const text = await loc.evaluate((el) => (el.value !== undefined ? el.value : el.innerText), null, { timeout: t });
      if (!text.includes(step.from)) throw new Error("the text to replace " + JSON.stringify(step.from) + " is not in the field");
      await loc.fill(text.replace(step.from, () => step.to), { timeout: t });
      break;
    }
    case "select": await locate(page, arg).selectOption(String(step.value ?? die("select needs value")), { timeout: t }); break;
    case "press": await (step.on ? locate(page, step.on).press(arg, { timeout: t }) : page.keyboard.press(arg)); break;
    case "waitFor": await withText(locate(page, arg, true)).first().waitFor({ state: step.state ?? "visible", timeout: t }); break;
    case "expectAbsent": await withText(locate(page, arg, true)).first().waitFor({ state: "hidden", timeout: Math.min(t, 3000) }); break;
    case "expectPresent": {
      const loc = withText(locate(page, arg, true));
      await loc.first().waitFor({ state: "visible", timeout: t });
      if (step.count !== undefined) {
        const n = await loc.filter({ visible: true }).count();
        if (n !== step.count) throw new Error("expected " + step.count + " visible, found " + n);
      }
      if (step.enabled !== undefined && (await loc.first().isEnabled()) !== step.enabled) throw new Error("expected it " + (step.enabled ? "enabled" : "disabled"));
      if (step.checked !== undefined && (await loc.first().isChecked()) !== step.checked) throw new Error("expected it " + (step.checked ? "checked" : "unchecked"));
      break;
    }
    case "expectUrl": {
      for (const end = Date.now() + t; !urlMatches(arg, pathAndQuery(page)) && Date.now() < end; ) await new Promise((r) => setTimeout(r, 100));
      if (!urlMatches(arg, pathAndQuery(page))) throw new Error("the URL is " + pathAndQuery(page));
      break;
    }
    case "screenshot": await page.screenshot({ path: stem + "." + arg + ".png", fullPage: step.full === true }); break;
    case "request": {
      const r = await page.request.fetch(arg.url, { method: arg.method ?? "GET", headers: arg.headers, ...(arg.json !== undefined ? { data: arg.json } : {}), timeout: t });
      const want = arg.status ?? 200;
      if (r.status() !== want) throw new Error((arg.method ?? "GET") + " " + arg.url + " answered " + r.status() + ", want " + want);
      const body = await r.text();
      for (const part of arg.bodyIncludes ?? []) if (!body.includes(part)) throw new Error(arg.url + " answered without " + JSON.stringify(part));
      break;
    }
  }
}

async function walkFlows(browser, base, files, out, flags) {
  const viewports = (flags.viewports ?? "desktop,phone").split(",");
  const themes = (flags.themes ?? "light,dark").split(",");
  const results = [];
  for (const file of files) {
    const spec = expand(JSON.parse(readFileSync(file, "utf8")));
    const flow = spec.name ?? slug(file.replace(/^.*\//, "").replace(/\.json$/, ""));
    for (const viewport of viewports.filter((v) => !spec.viewports || spec.viewports.includes(v))) {
      for (const theme of themes.filter((th) => !spec.themes || spec.themes.includes(th))) {
        const ctx = await context(browser, viewport, theme, spec.storage ?? {}, base, spec.auth);
        const page = await ctx.newPage();
        const { seen, idle } = watch(page, spec.expect ?? [], spec.ignoreConsole ?? []);
        const stem = join(out, flow + "." + viewport + "." + theme);
        const steps = [];
        let failure = null;
        for (const [phase, list] of [["setup", spec.setup ?? []], ["steps", spec.steps ?? []]]) {
          for (const [i, step] of list.entries()) {
            const t0 = Date.now();
            const rec = { phase, i, step: step.note ?? JSON.stringify(step) };
            try {
              await runStep(page, base, step, stem);
              await idle();
              rec.ok = true;
            } catch (e) {
              rec.ok = false;
              rec.error = String(e.message).split("\n")[0];
              rec.screenshot = stem + ".failed.png";
              await page.screenshot({ path: rec.screenshot }).catch(() => {});
              failure = rec;
            }
            rec.ms = Date.now() - t0;
            steps.push(rec);
            if (failure) break;
          }
          if (failure) break;
        }
        const r = { flow, file, viewport, theme, url: page.url(), steps, failure, ...seen };
        r.ok = !failure && ok(seen);
        results.push(r);
        console.log((r.ok ? "ok    " : "FAIL  ") + flow + " " + viewport + " " + theme + " (" + steps.length + " steps)" +
          (r.ok ? "" : ": " + brief([failure && "step " + failure.phase + "[" + failure.i + "] " + failure.step + ": " + failure.error, ...seen.pageErrors, ...seen.consoleErrors,
            ...seen.apiErrors.map((a) => a.method + " " + a.url + " " + a.status)])));
        await ctx.close();
      }
    }
  }
  const report = { base, at: new Date().toISOString(), ok: results.every((r) => r.ok), results };
  writeFileSync(join(out, "flows.json"), JSON.stringify(report, null, 2));
  return report.ok;
}

async function walkHistory(browser, base, spec, out, flags) {
  const viewport = flags.viewport ?? "desktop", theme = flags.theme ?? "light";
  const ctx = await context(browser, viewport, theme, spec.storage ?? {}, base, spec.auth);
  const page = await ctx.newPage();
  const { seen, idle } = watch(page, spec.expect ?? [], spec.ignoreConsole ?? []);
  const problems = [], visited = [], checks = [];
  const here = async () => ({ url: page.url(), h1: await heading(page) });
  for (const [i, step] of spec.steps.entries()) {
    const before = page.url();
    try {
      if (step.goto) await page.goto(new URL(step.goto, base).href, { waitUntil: "load", timeout: LOAD_TIMEOUT });
      else if (step.click) await locate(page, step.click).click({ timeout: LOAD_TIMEOUT });
      else die("a step needs goto or click: " + JSON.stringify(step));
    } catch (e) {
      problems.push("step " + i + " " + JSON.stringify(step) + ": " + String(e.message).split("\n")[0]);
      break;
    }
    await idle();
    const at = await here();
    if (i > 0 && at.url === before && !step.sameUrl) problems.push("step " + i + " " + JSON.stringify(step) + " did not change the URL (" + at.url + ")");
    const shot = join(out, "step-" + String(i).padStart(2, "0") + ".png");
    await page.screenshot({ path: shot, fullPage: true }).catch(() => {});
    visited.push({ step, ...at, screenshot: shot });
    console.log("step  " + i + " " + at.url + (at.h1 ? "  [" + at.h1 + "]" : ""));
  }
  const expectAt = async (how, want) => {
    await idle();
    const got = await here();
    const pass = got.url === want.url && got.h1 === want.h1;
    checks.push({ how, want: { url: want.url, h1: want.h1 }, got, pass });
    console.log((pass ? "ok    " : "FAIL  ") + how + " " + got.url + (pass ? "" : " want " + want.url + (got.h1 !== want.h1 ? " (h1 " + JSON.stringify(got.h1) + ", want " + JSON.stringify(want.h1) + ")" : "")));
  };
  if (problems.length === 0) {
    for (let i = visited.length - 1; i > 0; i--) {
      await page.goBack({ timeout: LOAD_TIMEOUT }).catch((e) => problems.push("back to step " + (i - 1) + ": " + String(e.message).split("\n")[0]));
      await expectAt("back", visited[i - 1]);
      await page.reload({ timeout: LOAD_TIMEOUT }).catch((e) => problems.push("reload at step " + (i - 1) + ": " + String(e.message).split("\n")[0]));
      await expectAt("reload", visited[i - 1]);
    }
    for (let i = 1; i < visited.length; i++) {
      await page.goForward({ timeout: LOAD_TIMEOUT }).catch((e) => problems.push("forward to step " + i + ": " + String(e.message).split("\n")[0]));
      await expectAt("forward", visited[i]);
    }
  }
  await ctx.close();
  const report = { base, viewport, theme, at: new Date().toISOString(), visited, checks, problems, ...seen };
  report.ok = problems.length === 0 && checks.every((c) => c.pass) && ok(seen);
  for (const p of [...new Set([...problems, ...seen.pageErrors, ...seen.consoleErrors, ...seen.apiErrors.map((a) => a.method + " " + a.url + " " + a.status)].map(first))]) console.log("FAIL  " + p);
  writeFileSync(join(out, "history.json"), JSON.stringify(report, null, 2));
  return report.ok;
}

async function main() {
  const { flags, pos } = parse(process.argv.slice(2));
  const [base, file] = pos;
  if (!base || !file) die("usage: walk.mjs [--history|--flow] <base-url> <paths.json|steps.json|flow.json> [--out <dir>] (see the file header)");
  const raw = flags.flow ? null : JSON.parse(readFileSync(file, "utf8"));
  const spec = flags.flow ? null : Array.isArray(raw) ? { paths: raw } : raw;
  const out = flags.out ?? join(EVIDENCE_ROOT, "walk-" + new Date().toISOString().replace(/[:.]/g, "-"));
  mkdirSync(out, { recursive: true });
  let chromium;
  try {
    ({ chromium } = createRequire(join(PW_DIR, "noop.js"))("playwright"));
  } catch {
    die("Playwright is not installed in " + PW_DIR + "; run frankie-verify launch (it installs it)");
  }
  const browser = await chromium.launch({ headless: true });
  let passed;
  try {
    passed = flags.flow ? await walkFlows(browser, base, file.split(","), out, flags) : flags.history ? await walkHistory(browser, base, spec, out, flags) : await walkPaths(browser, base, spec, out, flags);
  } finally {
    await browser.close();
  }
  console.log((passed ? "PASS" : "FAIL") + "  report in " + out);
  process.exit(passed ? 0 : 1);
}

main();
