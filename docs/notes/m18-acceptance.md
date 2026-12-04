# M18 acceptance (2026-12-04)

These are the checks behind M18's "Done when" (`docs/spec/10-roadmap.md`): the Franky theme (D223) on every page in light and dark at desktop and phone width with WCAG AA contrast, a rollback after a failed deployment opening a bug issue (D224), and Argo CD's ApplicationSet controller stopped on the homelab.

- **Frankie version.** `0f58ef5` on Kapsule (frankie-cd#73): the theme (#280), the bug issue (#279) and the web image fix (#281).
- **Design.** Validated by Mihai on the mock on 2026-12-04 (`docs/notes/m18-theme-mockup/index.html`); the port changed only what the real pages' checks required (D223).

## Every page in the theme, light and dark, desktop and phone

On a seeded control plane (`.cursor/skills/verify-frankie`, launched at `0f58ef5`), the 25 pages of `features/m18-pages.json` (sign-in, board and its graph, runs, merge queue, releases, flags, workflows, project settings, a running, a waiting, a parent and a merged issue, a live and a failed run, a rolled-back and a waiting release, approvals, and the seven Settings pages) loaded in light and dark at 1440x900 and at 390x844 as a touch device: 100 loads.

- `walk.mjs`: 100 of 100 pass, with full-page screenshots and no console, page or `/api` errors.
- `theme-check.mjs` (new; the mock's checks on real pages): 100 of 100 pass.

| Check | Result |
|---|---|
| Text contrast (WCAG 1.4.3 AA), against each text's actual background and the blueprint grid line | 7,048 texts; lowest 4.96:1 in light, 4.82:1 in dark |
| Text size (house rule) | smallest 11px, only uppercase mono labels below 12px |
| Control edges (1.4.11): inputs, selects, framed buttons, rail fill and head | 472 edges, all at 3:1 or more (a finished rail's `--ok` and `--ok-hi` both measured) |
| Focus (2.4.7, 2.4.11) | 2,804 focusable elements, each with a ring of 2px at 3:1 or more |
| axe-core 4.10.2, WCAG 2.0 to 2.2 A and AA | 0 violations |
| Blinking | the heartbeat only on the approvals count (48 loads; at phone width it is inside the closed drawer) and `waiting for you` badges (16) |
| Motion | `hb`, `breathe`, `rail-cur`, `rail-cur2`, `rail-crackle`, `rail-rest`, `step-spin` and `step-scan` move only opacity or transform; the heartbeat's 770ms period is 1.3 flashes a second |
| Reduced motion (2.3.3) | 0 animations left on every page |
| Reflow (1.4.10) at 390px | no page scrolls sideways |

What the checks changed on the way, beyond the mock (D223): the dark `--edge` went from `#5d6bab` to `#7483c2` (inputs on tinted panels were at 2.4:1 to 2.6:1); not-started and skipped steps use muted text instead of 60% opacity (2.6:1); native selects use the edge colour; small links got 24px targets and links inside sentences an underline (axe `target-size`, `link-in-text-block`); the Approvals filter no longer pushes the page sideways at 390px.

The live factory serves it too: `https://frankie.xmischu.org/login` in a browser loads Russo One, Geist and Geist Mono from the bundle, the favicon, and the parchment (`rgb(246, 240, 220)`) and navy (`rgb(17, 24, 56)`) backgrounds.

### The web image incident

frankie-cd#71 put `3d747d5` on Kapsule, and every page answered an empty 200: `index.html` named the new `./favicon.svg`, which `deploy/images/web/Dockerfile` did not copy, so Bun's production bundle failed. The verify instance serves the checkout, so it could not see this. frankie-cd#72 took Kapsule back to `d880587` a few minutes later (#71 merged at 03:54 UTC, #72 at 03:57, rolled out by 03:59); #281 copies the file and adds a test that every local file `index.html` names is copied by the Dockerfile (it fails on the old Dockerfile), and the image built from it serves the page. `0f58ef5` (frankie-cd#73) then went live.

## The published mock's UX (D225-D228)

The theme PRs ported an earlier copy of the mock; the published one Mihai validated also changes the layout and adds actions. #283 brought the frame, the windows and the controls (D225), #284 the API for Stop (D226) and the backlog's actions (D227), #285 the board's lanes, Stop and the Backlog page, #286 the revert from the merge queue page (D228). Merged at `d7edae3`; not yet on Kapsule.

On a seeded control plane launched at `d7edae3`, `features/m18-pages.json` now has 28 pages (the board's list, the backlog and an empty backlog added; the queue shows Doing now and Recently merged): `walk.mjs` and `theme-check.mjs` each pass 112 of 112 loads. The first theme check failed 4 loads, both fixed in the docs PR: at phone width the lane buttons above the board (Ready, Running, In queue) kept their 1px edge as the focus ring, and the empty backlog's link to the board was underlined only on hover (axe `link-in-text-block`).

Driven in the browser as `verifier` (evidence under `~/.frankie-verify/evidence/20261204-131242-76291` and `20261204-134403-83415`):

| Journey | Result |
|---|---|
| Board lanes at desktop and phone | Ready, Running, In queue and Merged with their counts; at phone width one lane at a time with buttons to jump between them |
| Stop | selecting vfy-11 and vfy-12 shows Stop (2), which asks "Stop 2 issues?"; without Temporal it answers "Could not stop the issues: workflows are not running" and records nothing (D226: 503 before anything is recorded) |
| Backlog: Mark ready | vfy-23 marked ready, its spec approved by `verifier` |
| Backlog: Merge duplicates | vfy-31 merged into vfy-24 after "Merge 2 drafts?" |
| Backlog: Archive | vfy-18 archived after a confirmation |
| Revert | the merged vfy-15 shows Revert in Recently merged; the dialog keeps Open revert disabled until a reason is typed; without Temporal it answers "workflows are not running" and no `revert@1` run is recorded |

Not verified here: a Stop and a revert that reach a workflow, since the verify instance has no Temporal. The revert was then proven live on Kapsule at `0a16b68`, with Mihai's go-ahead: dum-37's Revert on frankie-dummy's merge queue page opened frankie-dummy#198, which merged through the queue at 13:18:33 UTC, and dum-37 shows as reverted. Its release `d4ef68c` passed staging and was published as dum `v0.2.0` at 13:20:24 UTC.

## Search and windows (D229)

After the deploy Mihai found two more differences from the mock: search opened as a modal, and a dialog had one instance that died on a page change. On verify instance `20261204-153434-29295`:

| Journey | Result |
|---|---|
| Search | the Search button drops it under the button (role `search`) and the page stays usable; the button again, Ctrl-K and Escape close and reopen it; at phone width it opens above the bar; typing `vfy-11` and Enter opens the issue |
| Two windows | New issue twice opens "New issue" and "New issue · 2" side by side |
| Page change | after following Approvals in the sidebar both windows are still open, and the first still holds the title typed on the board (desktop and phone) |
| Confirmation | Stop on vfy-11 opens "Stop vfy-11?" as an `alertdialog` window over a usable page; Keep it running closes it |
| Releases list | no Stages column; each release's page still shows its stages |

Every other flow (planner, split, issues writes, access, repositories, the Workflows editor) and the walk and `theme-check.mjs` (112 loads each) pass on the same instance.

## A rolled-back deployment opens a bug issue

dum's `main` still holds dum-36's move of `GET /version` to `GET /api/version`, which the staging readiness probe cannot read (M17), so its next release could not become ready. dum-37 (frankie-dummy#193, add `GET /api/ping`, $0.62) was started from the API at 04:21 UTC and merged through the queue as frankie-dummy#194. Release `01a23f64` of `f10d4f3`:

| Time (UTC) | What |
|---|---|
| 04:51:53 | The `argocd` driver committed `de6fba5` "Release f10d4f3 to staging" to `misarescu/Goodreads-CD`. |
| 04:53:59 | Argo CD reported `dummy-stg` `Synced` and `Degraded`; the driver committed `64d17c6` "Roll back staging to sha-93f7a4a". |
| 04:54:04 | The release ended `rolled_back`. |
| 04:54:32 | Frankie opened frankie-dummy#195 "Release f10d4f3 failed to deploy to staging", labelled `factory` and `bug`; intake synced it as dum-38, a draft bug that waits for someone to start it. The release's `bug_issue_ref` points at it. |

The issue quotes the driver's error, says the release was rolled back, lists the release's issues (dum-36, dum-37) as suspects, and carries the release agent's analysis ($0.06): dum-36 high ("removed GET /version ... while the stage's readiness probe still reads /version"), dum-37 low. Argo CD went back to `Synced`, `Healthy` with `sha-93f7a4a` only. Before D224 (M17's release `e3ffac0`, same failure) no issue was opened.

dum-38 is left for Mihai: the fix is the probe path in Goodreads-CD (`apps/dummy/base/deployment.yaml`), outside frankie-dummy.

## Argo CD's ApplicationSet controller stops

The chart (argo-cd 10.18.2) has no `applicationSet.enabled`, so `enabled: false` was ignored and the controller kept running (`argo-cd-argocd-applicationset-controller` 1/1 on 2026-12-04). Goodreads-CD#9 sets `applicationSet.replicas: 0`. After Flux applied it, the Deployment is 0/0, no pod of it runs, and `dummy-stg` stayed `Synced` and `Healthy`. Nothing on the homelab uses ApplicationSets (`argocd/` holds a project and one Application).
