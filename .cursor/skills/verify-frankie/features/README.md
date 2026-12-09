# Frankie verification map

The maintained source for verifying what an operator sees in Frankie's web UI. Read this index, then the feature file you need; the recipes use the harness in `../scripts/` and the instance from `../SKILL.md`.

## Baseline preconditions

- `frankie-verify launch` succeeded and `frankie-verify doctor` printed no `FAIL`. Start every feature from a fresh launch unless its file says otherwise: several journeys mutate the seed (a start request, a cancel, a spec approval) and the seed is only applied at launch.
- Seed (scripts/seed.sql): projects `verify/demo` (key prefix `vfy`) and `verify/other` (`oth`). Ids are fixed: `00000000-0000-7000-8000-<last 12>`, written below as `…<last digits>`.

  | Key | Type, status | Parent | Why it exists |
  |---|---|---|---|
  | vfy-1 | epic, ready | | parent of vfy-2, vfy-3, vfy-5; no cost anywhere (total $0) |
  | vfy-2 | task, ready | vfy-1 | startable; vfy-3 waits for it |
  | vfy-3 | task, ready | vfy-1 | waits for vfy-2; cancel target |
  | vfy-4 | bug, running | | live run `…0204` with steps and a transcript |
  | vfy-5 | story, refining | vfy-1 | refined spec waiting for approval (`/api/specs`), start requested |
  | vfy-6 | task, awaiting_human | | pending human gate `approve` (protected paths), run `…0206` |
  | vfy-7 | task, merged | | finished run `…0207`, in releases `v0.1.0` and `fedcba9` |
  | vfy-8 | epic, ready | | own refinement cost $0.35 (run `…2208`); total **$4.27**; live runs of vfy-11 and vfy-12 under it |
  | vfy-9 | story, ready | vfy-8 | own refinement $0.12 (run `…2209`), spec approved; total **$2.37** (includes canceled vfy-16, D142) |
  | vfy-10 | story, ready | vfy-8 | no own cost; total **$1.55**; waits for vfy-9 |
  | vfy-11 | task, running | vfy-9 | run `…2111`, see below; $1.60; open change request #11; overlaps vfy-12 in `web/src/signup`; changed paths |
  | vfy-12 | task, running | vfy-9 | run `…2112`: agent waiting for an answer (question `…0912` in `/api/questions`); $0.25 |
  | vfy-13 | bug, failed | vfy-10 | run `…2113` failed (aborted by a person); $0.65; the bug issue release `b0b0b0b` opened (`source_ref` = its `bug_issue_ref`) |
  | vfy-14 | task, ready | vfy-10 | 200-character title, 3,200-character spec with code and a 240-character unbroken token, 8 acceptance criteria; waits for vfy-13 and vfy-15; overlaps vfy-11 and vfy-12 |
  | vfy-15 | task, merged | vfy-10 | run `…2115` through every gate type; $0.90; merged change request #15; in releases `b0b0b0b` and `c0ffeec` |
  | vfy-16 | task, canceled | vfy-9 | canceled with a reason after spending $0.40 (run `…2116`) |
  | vfy-17 | task, queued | | first in the merge queue: succeeded run `…2117` ending in `merge-queue.enqueue`, open change request #17, `enqueue-update` and `enqueue-checks` done, `enqueue-ci` running |
  | vfy-18 | task, draft | | waits for vfy-11 |
  | vfy-19, vfy-20 | task, queued | | behind vfy-17 in the merge queue: runs `…2119`, `…2120`, open change requests #19 and #20 |
  | vfy-27, vfy-28, vfy-29 | epic, draft | | the planner (`planner.md`): vfy-27 and vfy-29 have a breakdown waiting in the inbox (vfy-27 with a succeeded planning run `…2227`), vfy-28 has none |
  | vfy-30, vfy-31 | story, draft | | the split of a story across repositories (`planner.md`): both name `verify/demo` and `verify/mobile` (linked to the demo project as its second repository); vfy-30 has a split waiting in the inbox (a succeeded planning run `…2230`), vfy-31 has none |
  | oth-1..3 | epic, task ready, task merged | | the second project: oth-2 waits for oth-3; oth-3 has run `…2403` ($0.18) |

  Runs worth opening (`/runs/<id>`):

  | Run | Shows |
  |---|---|
  | `…2111` (vfy-11) | running: `feature@2` from the repo: `scope`, conditional `plan` skipped (its `when` names `scope`'s `needs_plan`), `implement` attempt 1, `checks` failed and looped back (`loop_counts` 1), `implement` attempt 2, `checks` attempt 2 passed, a parallel review with `review-security` done and `review-style` (pi harness, default model) running, then `review` (agent-verdict), `approve` (human) and `enqueue` (action) not reached. Transcript: state changes, image build and its log, messages, tool calls and results, command output, file diffs, model usage, a question and its answer, a steer delivered and one not delivered, command gate results failing then passing |
  | `…2112` (vfy-12) | a running agent step waiting for an answer (`waits_for: answer`), dependency image build |
  | `…2113` (vfy-13) | `bug-fix@1` failed: findings, conditional human gate `decide` skipped, a must-fail command gate (`expect_fail`), `fix` aborted (abort intervention, error, done failed); later steps not shown since the run ended |
  | `…2115` (vfy-15) | `build-e2e@1` succeeded through preserve, agent-verdict (with a reviewer error), preview, human (approved, `…0415`), provider-checks gates and the `enqueue` action |
  | `…2303`, `…2304` | release agent runs: notes and failure analysis of `b0b0b0b`; notes being written for `c0ffeec` |

  Releases (`/releases/<id>`, project `verify/demo`, newest first):

  | Release | Id | State |
  |---|---|---|
  | `c0ffeec` | `…0604` | in progress: `staging` deploying, release agent running |
  | `fedcba9` | `…0602` | in progress: `staging` passed, waiting at the `production` human gate (D139); release run `…0208` |
  | `b0b0b0b` | `…0603` | rolled back: `staging` verification 12 of 14 with two failed tests (one naming vfy-15), bug issue ref, release agent cost $0.19 |
  | `v0.1.0` | `…0601` | succeeded: `staging` passed, `production` pending |
  | `v0.4.1` | `…0620` | succeeded, two repositories (M15.1): `v0.4.1` of verify/demo and `v0.2.0` of verify/mobile, `staging` and `store` |
  | `mobile v0.2.1` | `…0621` | succeeded, only verify/mobile changed: `v0.2.1`, the primary not versioned |

  Verify runs (`verify.md`, M20): `…0a01` to `…0a05` of project `vfy`, their agent runs `…0d01` to `…0d05`, evidence `…0b01` to `…0b04`, credentials `…0f01` to `…0f03` and the proofs `…0c10` (vfy-7 in `fedcba9`, from `…0a01`, D286) and `…0c11` (vfy-7 in `v0.1.0`, from `…0a02`); `scripts/seed-verify.sql`.

  The inbox (`/approvals`) lists three gates (`vfy-6`, `release-fedcba9` and `flag-new-search`), one question (vfy-12), one spec (vfy-5), two plans (vfy-27, vfy-29) and one split (vfy-30).

- Fixed ids: run `…02NN` belongs to `vfy-NN` for NN = 04, 06, 07 and `…21NN` for NN = 11 to 17; `…22NN` is vfy-NN's refinement; `…0208`, `…2303` and `…2304` are release runs. A step run id ends in `3` + issue number + step number + attempt: `00000000-0000-7000-8000-000000311032` is vfy-11's step 03 (`implement`), attempt 2.
- `frankie-verify api stop` and `api start` take the control plane down and back for the API-error states (see `../SKILL.md`).
- Sign in first via `/login` using `$ADMIN_USER` / `$ADMIN_PASSWORD` from `frankie-verify env` (the `setup` block in `../SKILL.md`). Every `/api/*` read and write requires authentication (D146); writes automatically record the signed-in person (`verifier`).
- For `scripts/walk.mjs`, include `"auth": {"username": "$ADMIN_USER", "password": "$ADMIN_PASSWORD"}` in the paths/steps JSON (use `"auth": null` on a path entry to verify unauthenticated redirect to `/login`).
- Set `FRANKIE_VERIFY_FEATURE=<feature id>` and write artifacts to `$EVIDENCE_DIR/<feature id>/` (`frankie-verify env` prints `EVIDENCE_DIR`).
- Shorthand in the recipes: `S=.cursor/skills/verify-frankie/scripts`, `B="node $S/browser.mjs"`. Run recipes under `bash`: zsh does not split `$B` into words and answers `no such file or directory: node ...`. To read `frankie-verify env` into a script's environment (walk paths built in Python), wrap the `eval` in `set -a` / `set +a`.
- There is no Temporal, Kubernetes or real GitHub behind this instance: nothing advances on its own, and anything that signals a workflow answers `workflows are not running`. The one stand-in is `scripts/fake-github.mjs`, serving the issue endpoints behind editing a spec and, for `verify/demo`, a small git repository (`.factory/` files, the Git Data API, pulls) behind the workflow and role editor (`workflows.md`); its `.factory/config.yaml` also has two stages and the Verify targets and feature map of `verify.md`.
- Spec editing (`issue-page.md`, M12): `scripts/seed-spec-edit.sql` follows seed.sql and adds vfy-23 and vfy-24 (drafts synced from fake GitHub issues #101 and #102), vfy-25 (ready, from #103) and vfy-26 (refining, no proposal yet), so the board lists 22 issues of verify/demo. Launch starts the fake GitHub (`FAKE_GH_PORT` in the state file; `curl $GH/_control/state` shows its issues and the comments Frankie posted; `POST $GH/_control/edit/verify/demo/<n>` with `{"body":"..."}` plays someone editing on GitHub) and points the seeded GitHub connection at it. Launch also creates `dan`, `rae` and the role `releaser-less` (`access.md`); make other people for the recipes with `POST /api/users` (`{"username","display_name","email","password","admin":false,"projects":[{"project":"vfy","role":"member"}]}`) and the personal token.

## Driving conventions

- Navigate with `goto /path`. From M9 (D141) the UI has path URLs, with tabs, views, filters and the selected step as search parameters: `/` (the last project's board), `/projects/vfy/board` (`?view=graph`, `?finished=1`), `/projects/vfy/runs` (`?status=active|failed`), `/projects/vfy/queue`, `/projects/vfy/releases`, `/projects/vfy/flags`, `/projects/vfy/workflows` (`?workflow=<name>`, `?role=<name>`, `?repo=<owner/name>` for a member repository), `/projects/vfy/settings`, `/issues/vfy-11` (`?tab=overview|runs|issues|activity`), `/runs/<id>` (`?step=<step run id>`), `/releases/<id>`, `/approvals` (`?kind=gate|question|spec`); `/projects/oth/board` is the second project. The old hash URLs (`#/issues/vfy-2`) redirect to these. Pages refetch every 3-15 s; wait with `expect`, never a fixed sleep.
- `node ../scripts/walk.mjs --flow` runs scripted flows (typing, choosing, assertions after them; `../SKILL.md`, Scripted flows); `scripts/run-flows.sh` wraps it for a launched instance.
- `node ../scripts/walk.mjs` loads a list of these paths in both viewports and themes and fails on console, page or `/api` errors, on a GET `/api` URL asked for more than 4 times in one load, and on text a path says must stay `absent` (also while its `slow` requests are held) or be `present`; a path's `mock` answers chosen `/api` routes with given JSON (a run missing from the run list, `runs.md`); `--history` checks back, forward and reload.
- Prefer ARIA roles and accessible names; scope to a table row with `--in-row` and to a card with `--in-section`.
- Treat commands as literal; quoted names are the UI's visible text.
- A write is proven by three views: the UI after the action, `frankie-verify sql`, and `curl $API/api/...`.
- Do not remove proof artifacts; `cleanup` keeps `EVIDENCE_DIR`.

## Proof and skip reporting

- UI proof is an ARIA snapshot plus a screenshot taken before and after the action, with the page heading and the sidebar (its footer shows your name and `API token set`) in frame.
- Record the feature id and entry point with every artifact (`actions.log` does this when `FRANKIE_VERIFY_FEATURE` is set).
- Report an unreachable path with the attempted command and the unmet precondition. Never report a path as verified through a different one.
- Never weaken a journey to make it pass. A failing journey is reported with its reason, and the reason goes in that feature's `Gotchas`.

## Feature entry contract

Each feature file starts with an H1 and one paragraph of user-visible behavior, then exactly four H2s in this order: `Sub-features`, `How to get to it (user POV)`, `Driving it with browser.mjs`, `Gotchas`. Keep implementation details out; name user paths, stable handles, required state, commands and observable proof.

## Features

- [Sign-in, roles, tokens and users](./auth.md): `/login`, `/invite/<token>`, `/settings/account`, `/settings/users`; session sign-in, personal API tokens, user/invite management and viewer read-only enforcement (M10, D144-D147).
- [Project access and roles](./access.md): `/settings/roles`, `/settings/users`, a project's Members, `/settings/account`; projects visible only to their members, roles as permission sets, hidden and refused actions; `scripts/run-flows.sh --access` as the administrator, dan (member of `vfy` only) and rae (custom role) (M15.2, D187, D188).
- [Git connections and repositories](./connections.md): `/settings/connections`; admin management of GitHub (PAT or GitHub App), GitLab and Bitbucket connections and tracked repositories (M11).
- [Issue trackers](./trackers.md): `/settings/trackers` and the project settings card; Jira and Linear connections, their OAuth apps and a project's tracker (M19).
- [Settings > Projects](./settings-projects.md): `/settings/projects`; an administrator sees every project with its repositories and issues, renames one and deletes one whose work is done, and is told what blocks a delete (M15, D183).
- [Model providers](./providers.md): `/settings/providers`; an administrator adds, edits (keeping or rotating the write-only key) and deletes model providers, everyone else reads; shows the gateway sync state of each save (M14, D166).
- [Issues board](./issues-board.md): `/projects/<prefix>/board`, the project's issues in lanes, as a tree or a dependency graph, with rolled-up costs; select and start or stop.
- [Backlog](./backlog.md): `/projects/<prefix>/backlog`, the project's drafts, with Mark ready, Merge duplicates and Archive (D227).
- [Issue page](./issue-page.md): `/issues/<key>`, one issue's header and actions, what waits for a person on it, its live run, and the Overview, Runs, Issues and Activity tabs; start, cancel, retry and spec decisions.
- [Approvals inbox](./approvals-inbox.md): `/approvals`, pending human gates (on issues and before release stages), agent questions and refined specs waiting for a person.
- [Runs and transcripts](./runs.md): `/projects/<prefix>/runs` and `/runs/<id>`, a project's runs with filters, and a run's steps beside the selected step's live transcript, with steer, abort and gate decisions in place.
- [Planner](./planner.md): the planner's breakdown of an epic in the approvals inbox (`/approvals?kind=plan`), edited inline and approved or sent back, `Plan` on an epic's page and `Plan from idea` on the board (M15, D178). Starting the planner needs Temporal, so only what follows it is walked: `scripts/run-flows.sh flows/planner-view.json flows/planner-approve.json flows/planner-reject.json flows/split-view.json flows/split-approve.json`. The same page holds the split of a story across repositories (M15.1, D198).
- [Merge queue](./merge-queue.md): `/projects/<prefix>/queue`, a project's change requests waiting to merge in order, each with what the queue is doing with it and since when (M12, D156).
- [Flags and project settings](./flags.md): `/projects/<prefix>/flags` and `/projects/<prefix>/settings`, a project's feature flags with who sees each and each one's cleanup issue, and the cleanup days a member sets (M13, D154, D159, D163).
- [Previews](./previews.md): `/projects/<prefix>/previews`, a project's preview environments with their addresses, how long each has left (extendable), the queue with remove-oldest, and the preview link next to a change request on the issue page (M20.1, D219, D264).
- [Workflows and roles editor](./workflows.md): `/projects/<prefix>/workflows`, a project's workflows and roles as runs resolve them, a step graph next to the YAML, a role's harness, model and budget, and saving a change as a change request (M14, D169, D171). Walked by scripted flows: `scripts/run-flows.sh --workflows`.
- Search and windows (D229): the Search button or Cmd-K drops the search under the button without blocking the page; each open of a window is a new, numbered one that stays open with what was typed when the page changes; confirmations are windows (`alertdialog`). No feature file: `scripts/run-flows.sh flows/windows.json flows/windows-phone.json` drives it at desktop and phone width.
- [Verify](./verify.md): `/projects/<prefix>/verify`, `/verify-runs/<id>` and `Verify credentials` on Project settings (M20, D252): a project's Verify targets, feature map and runs, one run's journeys, the issues it proved with their steps and evidence (D286), findings and evidence, the credentials a run's session gets, and the staging result on the production gate.
- [Releases](./releases.md): `/projects/<prefix>/releases` and `/releases/<id>`, a project's releases, their stages, verification, notes and issues.

Not mapped (needs the live factory): human gate decisions taking effect (issue gates and release-stage gates), answering and steering agents, retry, the merge queue advancing (the page is mapped, with entries read from Postgres), release deployment. The steer and abort controls on a running agent step (`/runs/<id>`) are mapped in `runs.md` only as far as they render and answer `workflows are not running`.
