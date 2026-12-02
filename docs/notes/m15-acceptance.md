# M15 acceptance (2026-12-02)

The checks behind M15's "Done when" (`docs/spec/10-roadmap.md`), run on Kapsule at `https://frankie.xmischu.org`. Frankie was at `sha-fee6574` (frankie-cd#55), then `sha-8d27ac0` (frankie-cd#57). Requests used an admin personal API token, so actions are recorded as `Admin`; Mihai approved the protected-path gate and the release gates in the inbox. Times are UTC.

## One issue, two repositories, one change set (D164, D172, D175, D179, D180)

- **Project.** `gc` links `misarescu/Goodreads-Clone` (primary, position 0) and `misarescu/GoodreadsCloneMobile` (member, position 1), a Tauri and React client of the Goodreads API. The member was registered into `gc` with `POST /api/repositories` and `project_name`, which replaced the project of its own that registering it had made (`gcm`). Its `.factory/config.yaml` declares only its dependencies and egress hosts (D175).
- **gc-86** (Goodreads-Clone#174, written from Frankie): a `GET /api/stats/catalog` endpoint in the API and a home screen showing it in the app. One `implement` step committed to both repositories on the same branch, `agent/gc-86/catalog-size-in-the-api-and-on-the-mobil`: 11 files in Goodreads-Clone (query, storage, business, handler, tests, a Bruno request), 7 in GoodreadsCloneMobile (home screen, its tests, test setup). The step ran in a combined toolchain image of both repositories (Go, Bun and Node for the API; Bun, Rust 1.100.1 with its mobile targets and Java 21 for the app).
- **Gates per repository.** `checks` ran each repository's `mise run lint` and `mise run test` in its own image. The first `e2e` failed in the member, which has no `e2e:local` task; the coder added one that runs the app's tests, and the second pass was green (see the follow-up below). The reviewer and the preview of Goodreads-Clone passed.
- **Protected paths in a member.** The member's `mise.toml` change forced the `protected-changes` gate (D44) with the reason `It touches protected paths: GoodreadsCloneMobile/mise.toml`; Mihai approved it.
- **Merged as one change set, in order.** Goodreads-Clone#175 merged at 02:04:29 (`ffa390b`), then GoodreadsCloneMobile#3 at 02:04:33 (`d5f089c`).
- **Released with both commits.** `v0.5.0` succeeded and records `misarescu/Goodreads-Clone@ffa390b` (primary) and `misarescu/GoodreadsCloneMobile@d5f089c`, with issue gc-86. The GitHub Release `v0.5.0` was published at 02:13:09 on the primary.
- **A red member holds the other: not run live.** gc-86 never went red in the queue. The coordinator's red-member path is covered by the recorded histories `change_sets_red_member` and `merge_queue_set_member_released` (replayed in CI) and by the workflow tests of #231; staging it live means breaking one repository's CI on purpose, which was not done.

## Roles per project (D173)

`alice-chalice` (deployment `member`, overridden to `viewer` in `gc`) and `dan-the-man` (deployment `viewer`, overridden to `member` in `gc`), each with their own API token:

| Person | `gc`: `POST .../workflows/validate` | `dum`: the same | Reads in both |
|---|---|---|---|
| alice-chalice | 403 | 200 | 200 |
| dan-the-man | 200 | 403 | 200 |

alice's `POST /api/issues/start` for gc-86 answered 403 `role viewer cannot perform this action`. The overrides were set by Mihai in each project's Members section; the permission classifier refused to let the agent change other people's roles.

## Frankie writes issues (D174, D177, D178)

- **From the UI's endpoint, to GitHub and GitLab.** `POST /api/projects/gc/issues` wrote gc-86 as Goodreads-Clone#174 with labels `factory`, `story` and `no-flag`; `POST /api/projects/mp/issues` wrote mp-3 as GitLab work item 3 in `mischu-group/mischu-project`. Both had their key at once.
- **Planner.** "Plan from idea" on `dum` wrote the epics dum-18 ("Todo priorities") and dum-19 ("Todo lists") and planned them. The planner read the code: most of dum-18 was already done (dum-16), so it proposed one task; dum-19 became four tasks in a chain. Mihai approved both in the inbox at 22:32: dum-20, and dum-21 to dum-24 with dum-22 blocked by dum-21, dum-23 by dum-22 and dum-24 by dum-23, all drafts.
- **An agent's follow-up.** gc-87 (Goodreads-Clone#176) asked for a review count in the API and a follow-up issue for the app. Its coder opened gc-88, "Show the review count on the mobile home screen" (Goodreads-Clone#177), labelled `agent-proposed`, created by `agent:coder`, linked to gc-87's `implement` step, and waiting as a draft.

## Found and fixed during the run

| Problem | Fix |
|---|---|
| A repository could be deleted with one click and no record of who did it; `mischu-group/mischu-project` lost its registration (re-registered into `mp`, issues intact) | #233 (D181): confirmation naming what is affected, typed name when the project has issues, `settings_changes` with the actor |
| A failed image build showed `no build log`: the control plane's Role could not read `pods/log` | #234: `get` on `pods/log` in the build namespace (RBAC, approved by Mihai), and the log of the container that failed |
| A member's toolchain build was refused `sh.rustup.rs` | GoodreadsCloneMobile#2 (egress host) |
| The combined build ran a member's warm-up without mise's shims on PATH (`bun: not found`) | #237 |
| The preview checker deployed a member's commit as the primary's (502 for 10 minutes) | #236 (D182): a repository the preview stage does not deploy is marked "Not previewed" |
| A re-pushed change request's preview started the issue its previous preview left open, never its own | frankie-cd#56 |
| A draft whose provider issue was closed stayed a draft | #228 (D176); live: dum-25 canceled 4 seconds after its issue closed |
| No way to see, rename or delete projects | #235 (D183): Settings > Projects |
| The test fakes of the image ensurer raced under parallel per-repository gates | #237 |

## Open

- The `e2e` gate of `build-e2e` runs `mise run e2e:local` in every changed repository; a member with no end-to-end suite needs a stand-in task (a protected `mise.toml` change). Being fixed to run in the primary.
- A retried planner record after an approval could bring a cleared proposal back (not seen live).
- Steers are still lost on a retry (M14).
