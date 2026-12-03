# M16 acceptance (2026-12-03)

These are the checks behind M16's "Done when" (`docs/spec/10-roadmap.md`): speculative merge batches (D206). They ran on Kapsule at `https://frankie.xmischu.org`, on project `dum` (`misarescu/frankie-dummy`, Go, no CI of its own, command gates `mise run lint` and `mise run test`).

- **Frankie version.** `92ddcd2` (frankie-cd#63): frankie#262 (git pod modes), #263 (config), #264 (the queue, D206) and #265 (the queue view). The red-middle check ran on `71a5b37` (frankie-cd#64), which adds frankie#266.
- **Config.** frankie-dummy#174 set `merge: {batch: {maxSize: 3, wait: 10m}}`. Merge method squash (the default).
- **Ordering.** Every issue carried `needs-merge-approval`, so it waited in the inbox until Mihai approved it; the queue takes entries in the order they arrive, so the order of the approvals is the order of the batch.
- **Evidence.** The queue view (`GET /api/projects/dum/merge-queue`) was read every 20 seconds; the step runs come from `GET /api/runs/{id}/steps`, the merges from frankie-dummy's history.

## Three green change requests merge after one gate run

Mihai approved dum-28 (README), dum-29 (rename `priorityRank` to `priorityOrder`) and dum-31 (`CONTRIBUTING.md`) within a minute. The queue formed one batch of three at 12:20:38 UTC.

| Entry | Candidate | Command gates | CI wait | Sync before merge | Merged |
|---|---|---|---|---|---|
| dum-28 (1 of 3) | `6b3e96a`, its own head: the branch already held main | none: the candidate is the commit its issue's gates passed | 12:24:22-12:26:29 | none (first) | 12:29:26, `7d03cc8` (#175) |
| dum-29 (2 of 3) | `e5cd4e3` = dum-29 merged with dum-28's candidate | `merge-checks` attempt 1, 12:24:22-12:27:16 | 12:27:16-12:29:22 | `8cc2720`, CI 12:29:39-12:31:46 | 12:31:50, `71f5621` (#177) |
| dum-31 (3 of 3) | `ae2f3f0` = dum-31 merged with dum-29's candidate | `merge-checks` attempt 1, 12:24:22-12:27:16 | 12:27:16-12:29:22 | `635b787`, CI 12:32:03-12:34:09 | 12:34:13, `148b467` (#176) |

- One gate run: each candidate's gates ran once, all at the same time (12:24:22 to 12:27:16), and no gate ran again before or after a merge.
- Every merge is a squash commit on frankie-dummy's main, in the batch's order.
- The queue view showed the three as `batch_position` 1, 2, 3 of `batch_size` 3 with their candidate commits from the first build on.
- The CI waits take the 2-minute grace a commit without checks gets (D90), and each later entry's sync waits for CI again on its synced commit (D206 (4)): on a repository with CI the second wait is a real CI run.

## With the middle one red, the other two merge

dum-30 adds `internal/todo/stats.go`, which calls the helper `priorityRank`. It passed its own gates on its branch, cut before dum-29 renamed that helper to `priorityOrder` on main (above), so its change compiles alone and not on main. dum-33 (`.gitattributes`) and dum-34 (`SECURITY.md`) touch nothing it does. Mihai approved dum-33, dum-30 and dum-34 in that order at 13:38 UTC, while the queue was working on the batch below, so they formed the next batch of three at 13:44:03.

| Entry | Candidate | Pass 1 | Then |
|---|---|---|---|
| dum-33 (1 of 3) | `697aec6` | `merge-checks` passed, CI wait passed | merged 13:48:52, `303a980` (#186) |
| dum-30 (2 of 3) | `114b02a` = dum-30 merged with dum-33's candidate | `merge-checks` failed 13:46:04: `mise run lint` reported `internal/todo/stats.go:10:14: undefined: priorityRank` | `merge-reset` 13:48:54-13:49:07 put its branch back to `482c80d`, the commit its issue's gates passed; the run went back to `implement` (attempt 2) at 13:49:16 with the failure as feedback |
| dum-34 (3 of 3) | `0345a42` = dum-34 merged with dum-30's candidate | `merge-checks` failed too: its candidate held dum-30's change | back to the queue; pass 2 rebuilt it from its own commit on the new main (`82f8222`, `merge-update` attempt 2), `merge-checks` and CI passed, merged 13:53:34, `5fd2915` (#185) |

- The first red candidate named dum-30: dum-33's candidate before it was green. dum-34's red verdict came on a candidate holding dum-30's change, so it was not believed: dum-34 went back to the queue and its coder never heard of it.
- dum-30's branch holds only its own change after the reset, so its coder works from that and not from a commit with dum-33's change on it.
- Pass 2 recorded dum-34's steps under attempt 2, beside pass 1's, so no step run of pass 1 was reused (step runs are unique per run, step and attempt).

### The fill window expiring

Before that batch, dum-32 (`.editorconfig`) and dum-26 (`GET /version`) were approved while dum-30 was still being reviewed. The queue held them, its view showing `filling_until` 13:37:07, then formed a batch of two when the ten minutes ran out: dum-32 merged at 13:41:39 (`c222fd7`, #180) and dum-26, synced first, at 13:44:03 (`c17992c`, #181).

## Problems found and fixed during the run

- **A reviewer's verdict was read from the first brace of its message** (frankie#266). An agent-verdict gate parsed from the first `{` to the last `}` of the reviewer's final message. A reviewer whose prose quoted `{"version":"dev"}` (dum-26) or wrote `Todo{}` (dum-30) before its valid passing verdict had it rejected, and the run failed inconclusive, twice each. The gate now takes the last JSON object of the message that parses as a verdict.
- **The queue view read the merge approval as a queue gate** (frankie#267). The approval is recorded as `<enqueue>-approval` before the entry joins the queue, and the view took it for a queue step: a batch entry not yet built read "gates: approval". The view now counts only steps created after the entry joined.

## What stays as built

- A member of a change set (D179) and a revert are processed alone and end the batch before them (D206 (7)); the roadmap's "change sets batch as one entry" is not built. Merge approval (D92) and protected changes (D44) are decided before the enqueue step, so an entry waiting for them is not in the queue.
- Replay tests: `merge_queue_batch_merged.json` and `merge_queue_batch_middle_red.json` in `internal/workflow/testdata`, with every earlier fixture still replaying (#264).
