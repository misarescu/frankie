# M20 acceptance (2026-12-05 and 2026-12-06)

These are the checks behind M20's "Done when" (`docs/spec/10-roadmap.md`):

1. Goodreads-Clone runs its suites by name with path filters.
2. `verify-map` writes Goodreads-Clone's map.
3. A scheduled Verify run on its staging files a bug for a planted defect with evidence, and the next run comments on that bug instead of opening a second.
4. A Verify run of an API or CLI journey passes.
5. Frankie's release reaches its staging, and the nightly Verify run there passes.

- **Frankie version.** The M20 work merged as #302 to #312 (D242 to D252), with Frankie staging set up alongside (D253). Fixes found during the run followed: #316 and #320 (D254, D255), #326 (D256), #328 (D257), #330 (D258) and #331 (D259). Kapsule ran `1aeb5d1` (frankie-cd#89), then `e5f29fa` (#90), then `046c82d` (#91).
- **Cluster changes on the way.**
  - Kapsule's toolchain registry filled its disk (ENOSPC). frankie-cd#87 grew it to 60Gi and set collection to keep 3 per repository after 6 hours, daily. One revision link file was empty, so the collector crash-looped on "invalid checksum digest format". Writing the digest into that file fixed it.
  - Two image builds in Kata VMs on one node timed out talking to the VM at about five minutes. frankie-cd#88 requests 2 CPUs for a build, so two builds no longer share a node.
  - Frankie's queue `go:test` hit `go test`'s default 10-minute package timeout. #325 lifts it to 55 minutes.
- **Spend.** About 3.50 USD of the 50 USD cap on model use for the acceptance runs.

## 1. Suites by name with path filters

Goodreads-Clone's `.factory/config.yaml` names four suites: `backend:lint`, `backend:test`, `frontend:lint` and `frontend:test`, each with paths. `e2e` has no phase and runs only as a stage's verification suite.

- **A frontend-only change skips the backend suites.** gc-109 (run `01a24579`, `build-e2e`), change request Goodreads-Clone#206, touched only files under `frontend/src/ui2/`. Its head got four commit statuses:
  - `frankie/backend:lint` and `frankie/backend:test`: success, "skipped: no matching paths";
  - `frankie/frontend:lint` and `frankie/frontend:test`: success, "passed".
- **The queue runs every queue suite.** gc-108 (run `01a244bd`, `verify-map`), change request Goodreads-Clone#204, touched only `.factory/verify/**`.
  - Its checks gate at 06:26 on `0728ee1` skipped all four suites ("no matching paths").
  - The queue gate `merge/Goodreads-Clone-checks` at 11:22 on the same commit ran all four. Each passed and got its own `frankie/<suite>` status.

## 2. `verify-map` writes Goodreads-Clone's map

gc-108 ran `verify-map` and opened Goodreads-Clone#204 for 0.28 USD. Its files:
- `.factory/verify/README.md`;
- eight features: `add-book`, `book-detail`, `challenge`, `discover`, `home`, `reviews`, `search` and `shelves`.

The change touched `.factory/`, so it waited at the protected-changes gate. Mihai approved it, and the queue merged it at 11:22:28 UTC as `aa31a2f`.

## 3. A scheduled Verify run finds a planted defect, and the next run comments on it

- **The defect.** gc-109 removed the "Search books" box from the top bar, so the search page could no longer be reached from the app. It went through the queue like any change and was released as `662cdc2` with gc-108 and gc-111. That release passed staging and, after Mihai approved the gate, production.
- **The schedule.** Goodreads-Clone#211 set the staging target to every 20 minutes for this check. The Goodreads verifier is Claude Code with Sonnet at 3 USD a run. Goodreads-Clone#215 sets it back to 03:00 UTC.
- **The runs.**

| Run | Started (UTC) | Cost | What it did |
|---|---|---|---|
| `01a24626` | 12:20 | $0.23 | Opened Goodreads-Clone#212 (discover tags show counts, the tag page shows no books). Put the search journeys under `uncovered`, "map out of date" |
| `01a24638` | 12:40 | $0.23 | Commented on #212, no second issue |
| `01a2464a` | 13:00 | $0.20 | Commented on #212 |
| `01a2465e` | 13:22 | $0.17 | Commented on #212. Read gc-109's commit and judged the removal intended |
| `01a24670` | 13:42 | $0.22 | Commented on #212 |
| `01a24681` | 14:00 | $0.21 | **Opened Goodreads-Clone#213**, "The top bar has no "Search books" box, so Search cannot be used". Commented on #212 |
| `01a24694` | 14:20 | $0.22 | **Commented on #213** at 14:22:03 ("Seen again by verify run 01a24694 of the target `staging`"), and on #212. No second issue |

- **The prompt fixes.** D258 was live from the 13:22 run and D259 from the 14:00 run. The first runs missed the defect in two ways, and each was fixed in the verifier role:
  - **D258 (#330).** The run filed the missing box under `uncovered` rather than as a finding. A feature of the map that the app lacks is now a `high` finding.
  - **D259 (#331).** One run read the repository's history, found gc-109's commit and decided the removal was intended. The verifier now judges the app against the map only. The same run gave budget as a reason to stop with most of it left, so it now stops for budget only when it has spent most of it.
- **The bug.** #213 is labelled `bug`, `factory` and `verify-found`, with severity high. It holds:
  - the steps;
  - expected and actual behaviour;
  - a screenshot linked to the run page;
  - the map commit;
  - the fingerprint marker `top-bar-search-box-missing` for the target `staging`.
- **The revert.** gc-109 was reverted with the queue page's call (`POST /api/issues/gc-109/revert`, D228). That opened Goodreads-Clone#214, which went through the queue like any change. The queue merged it at 14:36 UTC as `f890208`, and its release `01a246a2` passed staging at 14:40 and waited at the production gate. The gate showed the latest staging Verify result (D252): run `01a246cb` (15:20 UTC, 0.24 USD) found the search box back, so it did not report `top-bar-search-box-missing` again, and still commented on #212.
- **#212.** This bug was found on the first run, before the planted defect was caught. It is a separate finding about the tag page and was not looked into here.

## 4. A Verify run of an API journey passes

Frankie's own map (`.factory/verify/`) gained `features/api.md` in #329: a read-only `curl` journey against Frankie staging's API.
1. Signed out, `/api/projects` answers 401.
2. Sign in.
3. `/api/auth/me` returns an administrator.
4. `/api/version` returns a 40-character commit.
5. `/api/projects` lists `stgdum` on `misarescu/frankie-dummy`.
6. `/api/issues` and `/api/issues/<key>` return that project's issues.

Run `01a24633`, started on demand at 12:48 UTC on staging `3605b13` (map `df9ee02`; opencode with DeepSeek V4.1 Flash, 0.18 USD), passed every journey:
- the API journey;
- writing an issue from the board, then cancelling it. It became `stgdum-5` (frankie-dummy#203), opened on GitHub and then closed there;
- finding it again;
- every page at desktop and phone width.

It reported no findings and nothing uncovered.

The two runs before it did not pass:
- `01a245d6` was inconclusive: staging had no `DUMMY_GITHUB_TOKEN` yet to check GitHub.
- `01a245dc` errored. DeepSeek ended its report with stray `</parameter>` markup, so the report was rejected. D256 (#326) now reads the first JSON object in the last message.

## 5. Frankie's release reaches staging, and the nightly Verify passes

- **Releases.** Two of Frankie's merges went through the `flux` driver to staging, as commits on `misarescu/frankie-staging-cd`:
  - `3ecfaad` (frk-9), at 08:16 UTC (`fa5c604`);
  - `3605b13` (frk-11), at 10:53 UTC (`5081af5`). It carries #322, a fix to the signed-in user's projects that was found on staging.
- **On the way.**
  - The first staging releases rolled back. Goodreads' e2e suite asserted that its version footer flag was off by default, but the release did not ship that flag. gc-111 and D257 (#328) now assert a flag's state only when the release ships it.
  - frk-8 duplicated frk-9 and was closed (frankie#327).
- **The nightly run.** Run `01a24931` of target `staging` started on schedule (`30 2 * * *`) at 02:32 UTC on 2026-12-06 and passed at 02:39 UTC. It cost 0.02 USD of its 1 USD budget. The setup:
  - Kapsule ran `d648df4`, bumped at 00:15 UTC for M20.1;
  - Frankie staging ran `3605b13`;
  - the map was `f9a7827`;
  - the verifier was opencode with DeepSeek V4.1 Flash.

  Every journey passed, with no findings and nothing uncovered:
  - **The API.** Signed out, `/api/projects` answered 401. Signed in, it read `me`, `version`, `projects` and issues.
  - **Write, then cancel.** It wrote an issue from the board, `stgdum-6`, which opened as frankie-dummy#204 at 02:36:45 UTC. It cancelled the issue, and GitHub closed #204 as not planned at 02:37:26 UTC.
  - **Find again.** It found `stgdum-6` again from search.
  - **Pages.** It walked the Board, Backlog, Merge queue, Releases, Verify, Approvals and Account pages.
  - **Phone width.** It checked the board at 390x844 for horizontal scroll and the bar at the foot.
- **Cost.** The on-demand run `01a24633` cost 0.18 USD for the same journeys on the same model. The nightly cost under a seventh of that (measured). Why is not established: the report holds the same journeys and the dummy issue it wrote is on GitHub, so it is not a skipped walk.
