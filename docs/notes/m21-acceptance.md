# M21 acceptance (2026-12-06)

These are the checks behind M21's "Done when" (`docs/spec/10-roadmap.md`):

- triage picks `refactor`, `investigate` and `bug-fix` for three issues written for them, and a person overrides one under `triage: confirm`;
- a parent story splits into three children that run in parallel and merge;
- a project's settings suggest sizes from its runs;
- startup time and issues per node are measured before and after, with each kept change beating noise.

Everything ran on Goodreads-Clone (`gc`).

## Version

Kapsule ran `ad2c28b` (frankie-cd#95) for the playbooks, with:

- `open_issue` dedupe (#346, D268);
- `planApproval: auto` and parents that complete themselves (#347, D273);
- `feature` and selectable workflows (#349, D269);
- usage sampling (#348, D275);
- the perf playbook and benchmark gate (#350, D272);
- the investigate and refactor playbooks and `done` (#353, D271);
- triage (#352, D270);
- the delegate playbook (#351, D274);
- sizes per role (#355, D276);
- the density lever and pre-pull (#356, D277);
- out-of-order migrations (#354, D278).

Kapsule moved to `7c854e1` (frankie-cd#96) for the last density run, with #357 (D279).

Goodreads-Clone#222 set `triage: confirm` and `planApproval: auto` in gc's `.factory/config.yaml`. Triage's candidates were `bug-fix`, `delegate`, `feature`, `investigate` and `refactor`. `perf` was left out because gc declares no benchmark suite.

## Triage

Four issues written for four playbooks were started at 17:05 UTC. Triage picked each one correctly with a reason, and a person confirmed each pick in the inbox. Each triage took about a minute on `gemini/gemini-4-neon` and cost 0.05 to 0.12 USD.

| issue | asks | pick | outcome |
|---|---|---|---|
| gc-116 (Goodreads-Clone#218) | one helper for the optional numeric query parameters | `refactor` | Goodreads-Clone#233 merged at 17:46, released |
| gc-115 (#219) | which year a book finished around New Year counts toward | `investigate` | findings posted on #219, issue `done` at 17:29, no change request |
| gc-113 (#212) | Discover tag counts include deleted books | `bug-fix` | #236 merged at 18:04, released |
| gc-117 (#220) | paginate three list endpoints | `delegate` | see Delegation |

**The override.** gc-132 (Goodreads-Clone#247) asked why Discover showed "No tags yet" on staging after gc-113's fix. Triage picked `bug-fix`, and the person overrode it to `investigate`; the issue records `picked: bug-fix`, `workflow: investigate`, `state: overridden`. The investigator read the queries and found the likely cause: the remaining tags belong to books that no longer exist, so the fixed counts drop them. It could not check this against staging's database. It posted the finding and closed the issue in under a minute, for 0.12 USD.

**A pick that went wrong.** gc-130 (Goodreads-Clone#242) was the bug Frankie opened when releases started failing staging with the `login` flag on. The cause was that gc's Bruno suites still registered users with `password_hash`. `bug-fix` was confirmed by mistake. Its reproducer then locked in a test asserting the old behavior. The `keeps-test` gate forbade the fix to touch that test, so the only way past the gates was to weaken the server. The reviewer rejected that twice. The run was canceled after six fix attempts (1.24 USD).

gc-131 (Goodreads-Clone#246) restated the work as a change to the suites. Triage picked `feature` on its own, noting that `bug-fix` would lock the wrong test. It merged as #248 at 22:00. Release `46ce5c3` then passed staging with the flags off and on, and reached production.

## Delegation

gc-117 ran `delegate`. Its lead (17:10 to 17:29, 0.09 USD) wrote three sub-issues at once under `planApproval: auto`:

- gc-126, `GET /api/shelves/{id}/books`;
- gc-127, `GET /api/users/{id}/challenges`;
- gc-128, `GET /api/users/{userID}/shelves`.

Each was labelled `agent-proposed` and went through triage, which picked `feature`. They ran at the same time: started between 17:34:44 and 17:34:54, merged at 17:54 (#234), 18:09 (#237) and 18:18 (#239). gc-117 completed itself when the last one merged, and Goodreads-Clone#220 closed at 18:19. The story cost 2.11 USD in all.

## Sizes

By 20:30 UTC the gc settings' "Sizes by role" card suggested sizes for the three roles with at least five measured steps:

| role | CPU request | CPU limit | memory | samples |
|---|---|---|---|---|
| `code-reviewer` | 300m | 1 | 512Mi | 13 |
| `coder` | 1200m | 2 | 4Gi | 13 |
| `triage` | 200m | 1 | 512Mi | 14 |

The `code-reviewer` and `triage` suggestions were applied. The `coder` suggestion was not, because it raises the coder's CPU request. The other roles had one to four samples each and no suggestion.

## Density

The measurements, runs and verdicts are in `docs/notes/m21-density.md`. In short, eight triage steps started at once on one warm node:

- **Chart default:** at most three fitted on the node, and two more nodes were added.
- **512Mi triage size:** five fitted, and one node was added.
- **Kept:** the median wait for a node fell from 29.0 s to 6.5 s (p = 0.040).
- **Not kept:** total startup fell from 50.8 s to 34.8 s, within noise at eight steps.
- **Pre-pull:** stays off, because boot was 5 to 6 s in every window.

The first triage-sized run found that triage, refinement and planning never took a project's sizes. #357 (D279) fixed that before the run that counted.

## Also seen

- **Login epic.** gc-118 was planned with the planner and run by a person alongside the acceptance, five tasks for 3.20 USD. It put the API's sign-up behind the `login` flag, which broke the Bruno suites with the flags on. Releases `c65240d` to `88b83a4` were rolled back with one bug, Goodreads-Clone#242, and a comment for each later failure (D267).
- **Re-plan.** Planning gc-118 a second time, after its first breakdown was approved, failed. The planner wanted to name existing sub-issues as parents and blockers, which a breakdown cannot express. It wrote a second, corrected JSON object after the first, and the parser refused the trailing data.
- **Verify run overlapping a release.** An on-demand Verify run of staging (`01a24cc1`) ran while release `c65240d` replaced the build it was checking. It reported inconclusive and said so.

## Follow-ups (after M21)

- **Reroute.** A person, or a bug investigator that finds no code bug or the fix in the tests, can move an issue to another playbook, or close it, instead of retrying the same pick.
- **Re-planning.** The planner can name an epic's existing issues as parents and blockers. A result holding a self-correction is not refused.
- **Verify and deploys.** A Verify run and a release deployment do not overlap on one target.
- **Wording.** A triage decision refused because the run has started says so.
- **Log noise.** A read-only step's denied tool call is not logged as unparseable harness output.

## Spend

About 7.20 USD of model spend:

- 5.03 USD for the acceptance issues, including gc-117's sub-issues and gc-130's six fix attempts;
- 2.18 USD for the three triage bursts and the warm-up.

It does not include the login epic, which a person ran.
