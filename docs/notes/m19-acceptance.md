# M19 acceptance (2026-12-05)

These are the checks behind M19's "Done when" (`docs/spec/10-roadmap.md`). A project on a GitHub repository with Linear issues and a project on the Bitbucket repository with Jira issues each have to:

- sync an issue tree;
- run a parent through to merge with its children;
- write back start, completion and a cancel;
- take an issue written from the board;
- react to a tracker webhook.

Both auth methods have to be proven on at least one tracker each.

- **Frankie version.** `09c3f57` on Kapsule (frankie-cd#76 and #77), with:
  - the tracker contract (#290);
  - the git hosts behind it (#292);
  - tracker connections and OAuth apps (#293);
  - optional types (#294);
  - the Linear connector (#295);
  - tracker webhooks (#296);
  - the Jira connector (#297);
  - write-back and native issues (#298);
  - the connectors registered in the control plane (#299).

  The Bitbucket API token fix (#291) shipped before them. #300, found during this run, is merged and goes out with the next bump.
- **The app.** Both repositories build the same "Vault": a password and secret manager on localStorage only. frankie-linear is styled blue and frankie-btb red, both on Bun, React and shadcn/ui. Each starts from a skeleton: frankie-linear#1, and `45a5376` on Bitbucket. The features arrive as the issue tree below:
  - **Parent:** Vault MVP.
  - **Children:**
    - master password and encryption;
    - password generator;
    - logins in the vault, blocked by the master password issue;
    - notes in the vault, blocked by the master password issue.

## The two projects

| | `fl` | `fs` |
|---|---|---|
| Repository | `misarescu/frankie-linear` on GitHub (the GitHub App connection) | `frankie-atl/frankie-btb` on Bitbucket (a new API token connection, D239) |
| Tracker | Linear, workspace `misarescu`, team `FL` | Jira Cloud `mihai-isarescu.atlassian.net`, project `FS` |
| Auth | OAuth (D232). Mihai registered the "Frankie" OAuth app with `actor=app` and pressed Connect on Settings > Issue trackers; Frankie acts as "Frankie in Mihai Isarescu" | API token of the bot account "frankie factory" |
| Webhook | Set on the OAuth app in Linear. Its signing secret is pasted into the connection (D241); registering answers `app_managed` | Admin webhook "Frankie FS", registered by Frankie with its own secret (D236, D238) |

Each project's tracker was set before any issue synced.

Neither project needed `tracker.statuses`:
- **Linear:** its state types pick the states (Backlog → In Progress → Done or Canceled).
- **Jira:** Done and Cancelled share the done category, but the connector sends completion to the Done that is not cancel-like, and a cancel to Cancelled.

## Sync and webhooks

The Vault tree was written into each tracker the way a person would write it: through the tracker's own API, with the intake label `factory`. Jira got an Epic with four Tasks. Linear got an issue with four sub-issues. Both got the two "blocks" relations.

- **Jira.** FS-5 to FS-9 were written at 21:41:03 UTC.
  - The receiver recorded five signed deliveries for scope `FS` between 21:41:03 and 21:41:07.
  - Intake had taken in `fs-5` to `fs-9` by 21:41:07.
- **Linear.** FL-8 to FL-12 were written at about 22:09:37 UTC.
  - The receiver recorded five deliveries for `FL`, verified with the pasted secret, between 22:09:38 and 22:09:40.
  - Intake had taken in `fl-8` to `fl-12` by 22:09:41.
- **The trees.**
  - The keys are the trackers' own numbers (D231).
  - `fs-5` is typed epic, from Jira's issue type. `fl-8` has no type on Linear and is inferred a story, because it has children.
  - Each parent lists its four children.
  - `fs-8` and `fs-9` wait for `fs-6`; `fl-11` and `fl-12` wait for `fl-9`.

## Runs to merge, and write-back

Starting each parent from the API (`POST /api/issues/start`) started the two unblocked children. The other two started once their blocker merged.

| Project | Child (change request) | Cost | Runs |
|---|---|---|---|
| `fs` | `fs-6` master password (PR 1, `81c3447`) | $0.17 | 1 |
| | `fs-7` generator (PR 2, `136eda9`) | $0.33 | 1 |
| | `fs-8` logins (PR 3, `8b35c0d`) | $0.16 | 1 |
| | `fs-9` notes (PR 4, `8b425bb`) | $0.26 | 1 |
| `fl` | `fl-9` master password (#3) | $0.26 | 1 |
| | `fl-10` generator (#2) | $0.15 | 1 |
| | `fl-11` logins (#6) | $0.24 | 1 |
| | `fl-12` notes (#5) | $0.12 | 1 |

- **`fs`.** Every change request merged through Frankie's merge queue on Bitbucket.
  - Pipelines is off on that repository: Bitbucket enables it only for an account with two-step verification. The queue's provider check therefore passed after its grace period with no checks.
  - Each change request body names its tracker issue (`Tracker issue: FS-6`, D240).
  - Frankie's own command gates ran on every change request.
- **`fl`.** Every change request merged through the queue after GitHub Actions' "Lint and test" passed.
- **Completing the parents.** Once their children merged, `fs-5` and `fl-8` were completed by a person (`POST /api/issues/{key}/complete`, D70).
- **Totals.** The tree cost $0.93 on `fs` and $0.77 on `fl`.
- **The apps afterwards.** Both repositories pass `mise run lint`, `mise run test` (33 and 31 tests) and `mise run build`.

Write-back, read from each tracker's history:

- **Start.**
  - Jira: "frankie factory" moved FS-6 and FS-7 To Do → In Progress at 21:41:45, about 40 seconds after the start, then FS-8 and FS-9 as they started.
  - Linear: the app actor "Frankie" moved FL-9 and FL-10 Backlog → In Progress at 22:09:54 and 22:09:57, then FL-11, FL-12 and FL-13.
- **Completion.**
  - Jira: "frankie factory" moved each of FS-6 to FS-10 In Progress → Done within seconds of its merge, and FS-5 To Do → Done when the parent was completed (22:05:26).
  - Linear: FL-8, the parent, which has no change request, went to Done by "Frankie" at 22:25:30. Linear's own GitHub integration moved each child to Done ("GitHub → Done") a few seconds after its merge, before Frankie's write-back pass; Frankie found them done and left them. The integration acts because Linear links a pull request that names the issue key, and Frankie's body does (D240). The two agree, so nothing fights. A team that wants only Frankie's writes turns off the integration's merge automation in Linear. Frankie's completion of a merged child was therefore not seen live on Linear: the write is the same `UpdateStatus(merged)` the parent took, and the trigger after a merge is the one Jira shows.
- **Cancel.**
  - Jira: `fs-11` ("Import logins from a CSV file", written from the board) was canceled with a reason. "frankie factory" moved FS-11 To Do → Canceled (Jira sets the resolution Done for any status in the done category) and commented "Canceled in Frankie by Admin (fs-11): <reason>".
  - Linear: `fl-14` went to Canceled (`canceledAt` 22:10:29), with the same comment by "Frankie". Linear's history has no entry for the change; most likely Linear folds a change the same actor makes 34 seconds after creating the issue into the creation (not confirmed). The cancel is shown by the state, `canceledAt` and the comment.

## Issues written from the board

`POST /api/projects/{project}/issues` (the board's New issue) with type `issue` and a blocker:

- **Jira.** "Password strength meter in the generator" was created on Jira first as FS-10 and recorded as `fs-10` (D231). It is linked "is blocked by FS-7", typed by Jira as a Task and labelled `factory`. Started at once, it waited for `fs-7`, ran when that merged ($0.17, PR 5, `5f1ae57`), and FS-10 went In Progress → Done by "frankie factory".
- **Linear.** The same issue became FL-13, created by the app actor "Frankie", with only the `factory` label and "blocked by FL-10". It ran after `fl-10` merged and merged as frankie-linear#4 ($0.12).
- **Found.** FS-10 also carried an `issue` label: the Jira connector wrote the generic type as a label, which D234 says it should not, and the Linear connector already did not. #300 fixes it, with a test that fails on the old code. The label was harmless, since intake does not read `issue` as a type.

## Both auth methods

- **OAuth:** Linear. Frankie registered the app (Settings > Issue trackers > OAuth apps), Mihai authorized it with one click, and every write in Linear shows the actor "Frankie".
- **Token:** Jira. The connection is the bot account's API token, and every write in Jira shows "frankie factory".

Jira OAuth (dynamic webhooks with a JWT, the daily refresh) and Linear with an API key are covered by unit tests only.

## Setup notes

- **Bitbucket over SSH** now answers on `ssh.bitbucket.org` (ED25519 `SHA256:ybgmFkzwOSotHTHLJgHO0QN8L0xErw6vd0VhFA9m3SM`). Frankie's Bitbucket connection uses HTTPS with the API token, with the git user `x-bitbucket-api-token-auth` (D239).
- **Atlassian tokens.** The first credentials returned 401 everywhere, because the email and the tokens belonged to different accounts. The bot account's own email and tokens work for both Jira and Bitbucket.
- **Probes.** The connectors' live smoke tests created issues in the test workspaces and canceled them: FS-1 to FS-4, FL-6 and FL-7.
