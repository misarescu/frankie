#!/usr/bin/env node
// make-evidence.mjs renders the two screenshots the Verify seed cites as
// evidence (seed-verify.sql) into ../features/fixtures/: a search page with no
// results and a shelf whose cover overlaps its title. They stand in for what a
// verifier's browser saves, and are committed, so nothing needs to run this
// except a change to them:
//
//   node make-evidence.mjs        (uses the Playwright that frankie-verify installed)
import { mkdirSync } from "node:fs";
import { createRequire } from "node:module";
import { homedir } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const PW_DIR = process.env.FRANKIE_VERIFY_PLAYWRIGHT ?? join(homedir(), ".cache", "frankie-verify", "playwright");
const { chromium } = createRequire(join(PW_DIR, "package.json"))("playwright");
const out = join(dirname(fileURLToPath(import.meta.url)), "..", "features", "fixtures");
mkdirSync(out, { recursive: true });

const page = (body) => `<!doctype html><meta charset="utf-8"><style>
  body { margin: 0; font: 15px/1.4 system-ui, sans-serif; background: #f6f3ec; color: #231f1a; }
  header { display: flex; gap: 16px; align-items: center; padding: 14px 24px; background: #3b2f26; color: #f6f3ec; }
  header b { font-size: 18px; } header input { flex: 1; max-width: 360px; padding: 7px 10px; border: 0; border-radius: 4px; font-size: 14px; }
  main { padding: 24px; } h1 { font-size: 20px; margin: 0 0 12px; }
  .empty { margin-top: 40px; padding: 48px; text-align: center; color: #7b6f63; border: 2px dashed #cfc6b8; border-radius: 8px; }
  .shelf { display: flex; gap: 20px; } .book { width: 150px; background: #fff; border: 1px solid #d9d0c2; border-radius: 6px; padding: 10px; position: relative; height: 210px; }
  .cover { height: 150px; border-radius: 3px; background: linear-gradient(135deg, #b5651d, #7a3d0b); }
  .title { margin-top: 6px; font-weight: 600; font-size: 14px; }
  .over .cover { height: 190px; } .over .title { position: absolute; left: 10px; top: 150px; color: #fff; text-shadow: 0 1px 2px #000; }
</style>${body}`;

const shots = {
  "verify-search-empty.png": page(`<header><b>Goodreads Clone</b><input value="dune" aria-label="Search"><span>Shelves</span><span>Sign out</span></header>
    <main><h1>Results for "dune"</h1><div class="empty">No books found.<br><small>Try another title or author.</small></div></main>`),
  "verify-shelf-overlap.png": page(`<header><b>Goodreads Clone</b><input value="" aria-label="Search"><span>Shelves</span><span>Sign out</span></header>
    <main><h1>Currently reading</h1><div class="shelf">
      <div class="book"><div class="cover"></div><div class="title">The Left Hand of Darkness</div></div>
      <div class="book over"><div class="cover"></div><div class="title">A Wizard of Earthsea</div></div>
      <div class="book"><div class="cover"></div><div class="title">The Dispossessed</div></div></div></main>`),
};

const browser = await chromium.launch();
const ctx = await browser.newContext({ viewport: { width: 800, height: 480 } });
for (const [name, html] of Object.entries(shots)) {
  const p = await ctx.newPage();
  await p.setContent(html);
  await p.screenshot({ path: join(out, name) });
  await p.close();
}
await browser.close();
console.log("wrote", Object.keys(shots).map((n) => join(out, n)).join(", "));
