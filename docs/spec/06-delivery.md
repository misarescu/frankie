# 06 - Delivery: tests, previews, merge queue, releases, flags

Resulting lifecycle:

**build (per issue) > merge queue (per repo) > release stages (per release) > flag rollout (per flag, optional)**

Each stage after the build loop is the same interpreter workflow with a different environment or target.

## E2E test agent

- **FR-TA-1** Runs **in parallel with the coder** and writes tests from the spec and acceptance criteria, **not** from the coder's diff. If it reads the diff, tests mirror the code, bugs included, and stop checking the spec.
- **FR-TA-2** Its tests merge with the issue, so the suite grows with each issue. Staging runs the full suite as the regression check.
- **FR-TA-3** Every test is **tagged with its issue ID**. A staging failure points back to the issue and spec that introduced the behavior; the auto-created bug ticket links both.
- **FR-TA-4** When feature flags are enabled for the project, it writes tests for **both flag states**. Staging runs regression with flags off and new behavior with flags on. A stage with `verify: e2e-suite` and `flags` set runs the suite twice for a release that ships flags: `E2E_FLAG_STATE=off`, then the flags are turned on and `E2E_FLAG_STATE=on` (D162).
- E2E tests run in the per-PR preview environment before merge (D14). The build loop's deterministic gate additionally verifies the tests compile and lint.
- Implementation (D122): the `e2e-test-writer` role, in the built-in `build-e2e` workflow a project selects with `workflow: build-e2e`. It runs at the same time as the coder on its own branch from the base commit, so it never sees the coder's work; its branch is merged into the issue's once both succeed. A `preserve` gate keeps its tests' lines through the coder's later changes, and a command gate runs `mise run e2e:local`, the project's task that starts the app from the commit in the gate pod and runs the suite against it, before review.

### Running the suite (D116)

A project declares its suite in `.factory/config.yaml`; a stage with `verify: e2e-suite` needs it:

```yaml
e2e:
  command: mise run e2e        # e.g. bru run api --env-var baseUrl=$E2E_BASE_URL --reporter-junit $E2E_RESULTS
  results: e2e-results.xml     # JUnit XML, relative to the repo (default)
```

The control plane runs `command` in a sandboxed gate pod (Kata, read-only git token) at the released commit, checked out from the base branch, in that commit's toolchain image, with `E2E_BASE_URL` (the stage's `url`), `E2E_RESULTS`, `E2E_STAGE` and `E2E_COMMIT`. For a release that ships feature flags through a stage with `flags` (D162), the suite runs twice and each run also has `E2E_FLAG_STATE` (`off` or `on`) and `E2E_FLAGS` (the flag keys, comma separated). A suite asserts a flag's state only when `E2E_FLAGS` names that flag: a flag the release does not ship is in whatever state the stage serves, on once its rollout reached the stage, and a run without the variables (a local run, a preview) names none (D257). The stage's host joins the project's egress hosts for the pod. The command's exit code, which the kubelet records, decides the verdict (invariant 2). The JUnit results, which Bruno and Playwright both write and the pod prints to its log, name the failing tests. A test is tagged with the issues whose keys appear in its name or its suite's (FR-TA-3), e.g. a Bruno request `gc-65 search by tag` or a Playwright title with `@gc-65`. A run that wrote no results, could not check out the commit, or whose failing tests all errored (e.g. could not reach the stage) is inconclusive: the stage fails and is rolled back, but no bug issue is opened.

**With named suites (M20, D244).** `verify: {suite: api:e2e}` runs the suite `checks.api:e2e` instead, read from `.factory/config.yaml` at the released commit (`verify: e2e-suite` is the suite `e2e`, whose command and results are the `e2e` section's). All the suite's `run` commands run in order in the one pod, each printing its results file (the suite's `results`, default `e2e-results.xml`) and exiting with its own code; the first that does not pass decides the verdict and the pod stops there. The pod's deadline is the suite's `timeout` when it sets one, and it runs the services the suite names, none otherwise (the stage is already deployed). A suite the commit lacks is inconclusive. The environment above is the same for every suite, flag states and previews included. A suite with `phases: []` runs only here, when named.

### Preview environments

One ephemeral namespace per change request, via Flux Operator ResourceSets (D14). (Argo CD's ApplicationSet pull-request generator is the equivalent; Flux stays.) The concrete profile allows at most one at a time or none.

Goodreads-Clone's previews run on the homelab, next to its stages (D124, superseding D108 (4)). Frankie's `flux-preview` driver (D125) adds a change request's number and head image tag to a ResourceSet's inputs in `misarescu/Goodreads-CD` by commit, and drops the entries of change requests that merged or closed whenever it next writes; the homelab's Flux renders a namespace `goodreads-pr-<number>` per entry and prunes it when the entry goes. A preview's namespace admits traffic only from one proxy, the tailnet entry point for all previews (`goodreads-previews`), which routes `/pr-<number>/...` to it; Frankie reaches the proxy through one egress Service on Kapsule, so a preview's URL is `http://goodreads-previews.stages.svc.cluster.local/pr-<number>`. A preview holds no secrets, has no egress but DNS and keeps its database on an `emptyDir`. At most `maxPreviews` run at once (default 2): a new one is refused while that many change requests that are still open have previews. Rolling back a preview removes it. A preview left from an earlier check, because its removal failed, is removed before the next check adds the head, which waits until the old preview no longer answers (D137). A run whose workflow has the `preview` gate checks its change request in a preview (D126; the built-in `feature` and `build-e2e` have none since versions 4 and 5, D265, and a repository's own definition may still use it): once the change request is open and its CI passed, the gate deploys the head, waits until the preview runs it, runs the e2e suite against `http://goodreads-previews.stages.svc.cluster.local/pr-<number>` and removes the preview, so a preview lives only for its check. Frankie's own previews (M7.1) run on Kapsule (D131). An entry also holds a slot, `0` to `maxPreviews` - 1: the lowest free one when its preview starts, kept while the entry stays (a preview left from before gives its slot up, D137). A ResourceSet derives from it whatever must differ between previews but cannot be named after the change request, such as a NodePort (D134).

**Environments (M20.1, D219, D260).** A preview is an environment people use: one row of the `previews` table per change request, or per run when its change requests share one (D179). The preview stage's `preview` block configures it:

```yaml
stages:
  - name: preview
    driver: flux-preview
    url: http://goodreads-previews.stages.svc.cluster.local/pr-{changeRequest}
    verify: {suite: e2e}               # advisory: runs after each deploy
    preview:
      ttl: 72h                         # since the last push; default 72h, 10m to 720h
      maxPreviews: 2                   # at once; more queue; default 2, 1 to 10
      seed: preview:seed               # a suite of `checks`, run against each deployed preview (PREVIEW_URL)
      repos:                           # default: the primary alone, entry point "app" at the stage's url
        - repo: misarescu/Goodreads-Clone
          name: app                    # entry point name; the first one's host is <key>.<domain>, the others' <key>-<name>.<domain>
          url: http://goodreads-previews.stages.svc.cluster.local/pr-{changeRequest}
        - repo: misarescu/goodreads-api    # no url: deployed (the head when the change touches it, else its base), no host
        - repo: misarescu/GoodreadsCloneMobile
          preview: false               # never deployed; a change touching only such repositories gets no preview
```

The block is checked when the config is saved: only a preview stage has one, every repository is one of the project's, names and repositories are unique, an entry's `url` is an absolute http(s) URL, `seed` names a suite, and there is at least one entry point. `previewChecks: off` turns environments off (D158 kept as an alias); `auto`, `human` and unset leave them on.

| `previews` column | What it holds |
|---|---|
| `key` | `<project key prefix>-<anchor number>` (the anchor's repository slug between them when it is not the project's primary): a DNS label of at most 46 characters, never `frankie` or `www`, unique among the previews not removed |
| `project_id`, `anchor_repo`, `anchor_number`, `run_id` | the project, the change request that anchors it (one preview each while it exists), and the run whose change requests share it |
| `status` | `queued`, `deploying`, `ready`, `failed`, `removing`, `removed`; queued to deploying, removing or removed; deploying to ready, failed, queued or removing; ready and failed to deploying or removing; removing to removed |
| `desired`, `deployed` | lists of `{repo, number, sha, role, base, branch}`: the head of each deployed repository, `base` when the change does not touch it, and the branch that holds the commit |
| `entries` | `{name, repo, host, upstream}` per entry point: the public host and the internal URL, `{changeRequest}` filled in |
| `driver_state`, `error`, `remove_reason` | what the driver needs to take it down, why the last deployment failed, and `merged`, `closed`, `ttl`, `evicted` or `config` |
| `last_push_at`, `expires_at`, `queued_at` | the last changed head, when it goes, and when it first queued; a new head moves the first two forward, `extend` moves the second |

A removed row stays as history and frees its key, hosts and change request. The store's `TransitionPreview` moves the status only from the one the caller saw.

**A preview as an environment (M20.1, D261).** A preview `Subject` may carry `Commits`, one per repository the environment deploys (the anchor's included, `Subject.Repo/SHA` stay the anchor's), a `PreviewKey` (a DNS label) and `Hosts` (entry name to public host); gRPC carries them as `commits`, `preview_key` and `hosts`. The entry the `flux-preview` driver writes keeps `changeRequest`, `tag`, `sha` and `slot` and gains `key`, `hosts` and, only when more than one repository is deployed, `repos: [{repo, tag, sha}]` (each tag rendered from that repository's commit), so a ResourceSet written before keeps working. A `Publish` for a change request that already has an entry replaces it in place with the new head, in its slot, and needs no room (`ErrNoRoom` is for a new entry only; D137's removal of a leftover entry is replaced by this). `Rollback` removes the entry only while it still holds the deployment's tag and repositories, else `ErrMovedOn`.

**Lifecycle (M20.1, D262).** The reconciler (`internal/previewenv`) runs in the control plane, polling every `max(pollInterval, 30s)` and waking when a webhook hint says a change request or its CI changed (D155). For each project with a preview stage it reads the configuration at the primary repository's base head, never a change request's, and lists the open change requests of the project's repositories that the stage deploys (not drafts, forks or ones that do not target the base branch). The change requests of one run (`change_requests.run_id`) form one preview, the others one each; the anchor is always the primary repository's change request (the lowest number when a run has several there), because the driver's entry, its version URL and the images it names are the primary's. A group with no primary member (a change request of another repository alone, or after the run's primary change request merged) gets no preview: its change requests get `frankie/preview` success "Not previewed: a preview needs an open change request in <primary>", and the preview of a run whose primary change request merged ends as `merged`. This is a known limit: a change that touches only a secondary repository is not previewed until the primary has a change request. A change request's head is *desired* once its CI is green: the provider's commit status, ignoring Frankie's own `frankie/` contexts, is success. A head whose CI is pending or failed keeps the previous desired head, and a preview with no green head yet is not made. A repository the stage deploys that the change does not touch is deployed at its base branch's head, taken when the preview first takes a place and renewed only when a change request head changes, so a busy base branch neither redeploys every preview nor keeps one from its ttl. A change request in a repository the stage does not deploy gets `frankie/preview` success "Not previewed" (D182).

A preview whose change requests are no longer open is removed with the reason the provider gives for its anchor (`merged`, `closed`), or `config` when the project no longer deploys the repository or turned environments off; one whose `expires_at` passed is removed with `ttl`, and it is not made again until a change request has a new head. A preview that never reached the driver (queued) is removed at once, the others become `removing` and the remove workflow rolls the deployment back with the `driver_state` the row keeps, which holds the driver's state and the stage that published it (`{stage, state}`), so removal reads neither the project's configuration nor the reconciler's memory: a project that lost its primary repository, its preview stage or its configuration still takes its previews down. Admission is oldest first by `queued_at` while the previews that occupy a place (every status but queued and removed, so one being removed still holds its place) are fewer than `maxPreviews`. A preview in `deploying`, or in `ready` or `failed` with desired heads other than the deployed ones, gets a `PreviewEnvironment` deploy workflow (`preview-env/<preview id>`, one running at a time); a removal cancels it, waits until it closed (a Publish in flight finishes and its state is in the row) and only then starts `preview-env/<preview id>/remove`. A deployment that fails after the driver took its heads records them as deployed, so only a new head deploys it again; one whose Publish failed records nothing as deployed (the activity retries ten times), so the reconciler tries the preview again, after one minute, doubling up to 15 minutes, and at once for a new head. A failed preview with no driver state holds no place of `maxPreviews`, and its retry waits for room. A preview that came back queued for want of room waits two minutes (doubling up to 20) before it is admitted again, and its `frankie/preview` status is not repeated while the reason stays the same.

`PreviewEnvironment` (`internal/workflow/preview_environment.go`) deploys by publishing the desired heads to the stage's driver (`drivers.Subject` of the anchor change request, with the preview's key and each entry's public host (D261) and one commit per deployed repository when there are several; the driver's state is written to the row as soon as it returns), asking again for the stage's status until it runs them, running the stage's `preview.seed` suite in a gate pod against the first entry point's internal URL (`PREVIEW_URL`, also `PREVIEW_PUBLIC_URL` and `PREVIEW_KEY`; a failing seed fails the preview) and then the stage's `verify` suite, which is advisory (its result is in the commit status). It ends by marking the preview `ready` with what it runs, or `failed` with why, or `queued` again when the driver had no room (`ErrNoRoom`), and sets `frankie/preview` on each change request head: pending while it deploys or waits, success "Preview ready" linking to the first public entry point, failure with the reason. The status of a merged change request is left as it is.

## Merge queue

Two change requests can each pass against old `main` and still break when combined, so merges are serialized. The queue is owned by the control plane, independent of git provider tier.

- **FR-MQ-1** One long-running Temporal workflow per repo is the queue. Issue workflows that pass all gates enqueue their ChangeRequest via signal-with-start. One queue workflow per repo means serialized merges with no locking.
- **FR-MQ-2** Processing the head of the queue:
  1. Rebase onto current `main`.
  2. **Clean rebase:** re-run the **deterministic gates only** (build, lint, unit tests). Merge if green.
  3. **Conflict:** return to the coder agent with the conflict context. After resolution, re-run **all gates including agent review** (conflict resolution is new code), then re-enqueue.
  4. **Red after rebase:** treated like a conflict - back to the coder.
- **FR-MQ-3** Order: engineer-defined dependency order, then FIFO.
- Implementation (D87): `MergeQueue` updates a branch by merging the base branch into it for `squash` and `merge` merges (only the final tree reaches the base branch, and a merge conflicts only where the trees do) and by rebasing for `rebase` merges, in a pod that runs only git and pushes with a lease; it re-runs the command gates when the update changed the commit, and merges at exactly that commit while the base branch has not moved. Dependency order needs no queue logic: the scheduler starts an issue only once its dependencies merged (D62). A conflict or a red update goes back to the coder through the enqueue step's `onFail` loop, with both sides of each conflicting file; every step after the loop's target runs again before the change request is re-enqueued (D89). Before merging, the queue also waits for the repo's own CI on the commit; a failure goes back to the coder like a red update (D90), with the end of each failed check's log, bounded by the project's `merge.ciLogs` (D120). With `merge: {batch: {maxSize: N}}` (2 to 10, method `squash` or `merge`; default 1) the queue tests several change requests together, and `merge.batch.wait` (a duration up to 60m, default none) is how long it waits to fill a batch (M16, D206).
- A change set (D165, D179): the change requests of a run that changed several repositories merge as one. A coordinator workflow per project (`ChangeSets/<project>`) admits one set at a time, which is what keeps two sets from deadlocking; each member then enters its repository's queue and, once green, holds the head of that queue until every member is green; the coordinator then tells them to merge one after the other in the project's declared repository order (`project_repositories.position`). A member that goes red or conflicts releases the others and the run goes back to the coder for the whole set. A merge that fails after earlier members merged makes a revert change request for each of them, by a git-only pod that commits the inverse of the merge on the base branch's head; it takes its repository's queue like any other change request, and the run goes back to the coder. A held head blocks only its own repository's queue, for at most eleven hours. After a revert merged, a member whose merge method is `merge` or `rebase` has its change committed again on its agent branch on top of the reverted base, so the retry has something to merge. A merged set asks for the release of the primary's commit as one merge did (D114); one release of every member's commit is D180's.
- A change set across issues (M15.1, D191, D199): the sub-issues of one story that are joined by `together` dependencies are members of one set whose change requests come from different runs. Each run reaches its enqueue step on its own and hands its part to the project's `ChangeSets` coordinator; the parts wait in the coordinator's state (not in Postgres, invariant 8) until every member of the group has handed one over, and the set is then formed, with its ID derived from the parts, recorded (`change_sets.story_id` is the story) and admitted as any set is. From admission the protocol is D179's, with the members' own runs in place of one: admission needs every member's issue queued with its run active; a member's queue entry and ready report carry its `RunID`, because members of different issues have the same step IDs; the members merge in the project's repository order; a failure releases the others and, after a partial merge, reverts it. The coordinator tells each member's run the outcome under its own step and attempt, and which issue failed: that member's run goes back to its coder, one whose merge was reverted goes back too, and one that was only released waits for the set again. A member's merge leaves its issue `queued` until the set merged, then every issue is `merged` before the project's release is asked for, which contains them all (D180). A part whose group never completes is dropped after seven days and an hour, the time its run waits for an outcome.
- The queue is readable (D156): `MergeQueue` answers the `entries` query with the entry it works on and the pending ones, and `GET /api/projects/{project}/merge-queue` joins them with the issue, the change request and the step runs recorded under the enqueue step (`-update`, the command gates, `-ci`, `-merge`). It lists each linked repository's queue in the project's declared order; a change set's members name each other, a green member is `held` and says which repositories it waits for, and a revert is marked (D179). Below the queue it lists the project's last eight merged change requests, newest first, each with whether a person can revert it (D228).
- **The issue's tracker after a merge** (M19, D233). A merge in the primary repository of a git host project closes its issue through the change request's `Closes #n`. A project that takes its issues from Jira or Linear has no such line: the change request names the issue by its tracker key (`Tracker issue: FL-12`), and the write-back loop (`intake.Closer`, `02-domain-model.md`) completes the issue once it is `merged` or `released`, after moving it to in-progress when its run started.
- **A person's revert** (M18, D228): `POST /api/issues/{key}/revert` `{reason}` takes a merged issue's change request back out. The `RevertIssue` workflow records a run of the issue, makes the revert as a change set's revert does (a git-only pod, a revert change request with `revert_of`, the person's reason at the end of its text) and puts it on the repository's queue, where it passes the merged run's command gates and the repository's CI, merges with the same method and asks for a release. Once it merged, the reverted change request reads `reverted`; the issue keeps its status. A change request merged with a change set, or by hand on the git host, is refused.
- A repository that several projects link (D190, D193) has the one queue, `merge-queue/<repo>`: its entries are in arrival order whichever project their issue is in, each project's queue view shows them all, and a merge asks for the release of the merged issue's project, not of a project the repository is the primary of.
- **FR-MQ-4** Prevention: when choosing parallel issues the scheduler warns if they likely touch the same packages.
- Before the queue (M5, D61): people merge change requests on the provider, and a watcher in `internal/mergequeue` moves the issue from `awaiting_human` to `merged` when it sees the merge. The queue keeps that watcher for merges made by hand.
- **Speculative batches** (M16, D206): with `merge.batch.maxSize` above 1 the queue takes the head entry and the entries behind it that can be batched (not a change set's member, not a revert), up to the head's `BatchSize`, and builds a candidate for each: the entry's change merged with the candidate before it, pushed to the entry's own branch, because the repo's CI runs on change request heads. It runs every candidate's command gates and waits for the repo's CI at once, cancels the tests of the candidates after one that is not green, and merges the green prefix in order: the first at its candidate, each later one onto the commit the one before it merged to, after a sync with the base branch whatever the merge method (`git merge -s ours` once the base tip's tree matches the previous candidate's, so the head contains the base branch and the merge is exactly the tested tree, then the repo's CI on that commit). The first entry that is not green goes back to its coder (D89) with its branch put back where its issue left it (as for any entry whose branch holds other entries' changes when it leaves unmerged), and the entries behind it form the next batch. `merge.batch.wait` makes the queue wait for a batch to fill. The queue view lists the batch with each entry's candidate commit. A batch of n runs n gate pods at once, which the concrete profile's memory bounds.

## Releases and stages

A **Release** is a git SHA plus the set of issues it contains. In a project of several repositories it records the commit of each repository (D180); the SHA is the primary repository's. It moves through an ordered list of **stages**, which each repository of the project declares in its own `.factory/config.yaml` (D185, D192). Staging, prod and rollout are not built-in concepts; they are one project's configuration.

```yaml
# web service (.factory/config.yaml)
stages:
  - { name: preview, driver: flux-preview, url: "https://pr.example.ts.net", verify: e2e-suite }
  - name: staging
    driver: flux
    config: { repo: misarescu/Goodreads-CD, path: staging }   # the driver's own, checked by it
    url: https://goodreads-stg.example.ts.net
    verify: e2e-suite
    rollback: true                         # requires a driver that can roll back
  - { name: prod,    driver: flux, config: { ... }, gate: human }
  - name: rollout                          # only if feature flags are enabled (D160)
    driver: flagd
    config: { repo: misarescu/Goodreads-CD, path: apps/goodreads/production/flags.json, evaluateURL: "http://flagd.stages.svc:8016/ofrep/v1", rules: { internal: { ... } } }
    steps: [{ name: internal }, { name: test-pool }, { name: percentage, percentage: 25 }, { name: full }]
```

```yaml
# A repository that deploys nothing, such as a mobile app (D185, D196)
stages:
  - { name: store, driver: github-releases, gate: human }
```

A stage (D113) has a `name`, a `driver`, the driver's own `config` (a JSON object), the `url` it serves the project at, `verify` (`e2e-suite`, or `{suite: <name>}` for any of the project's suites (M20, D244); either needs the `url`; or nothing), `preview` (the preview stage's environment settings, M20.1, D260), `gate` (`human` or nothing: a person approves in the approvals inbox before the release deploys to the stage, and a rejection or no decision within 72 hours stops the release there, D139), `rollback` (`true` requires it, `false` never, unset when the driver can) and `readyTimeout` (how long the stage may take to run a deployment, from 1 to 25 minutes; the platform's default when unset: 15 minutes for a release, 10 for a preview, D134). The stage whose driver deploys previews, at most one, comes first and has no gate; a release moves through the others in order. A stage whose driver is progressive (D160), at most one, comes last, has no `verify` and has `steps`: its rollout. A stage may also carry `flags: {driver, config}`, a progressive driver and its config for the flag file the stage's own app reads.

- **FR-RL-1** On merge, a **release agent** prepares the release: semver bump, changelog, release notes, interpretation of verification results. The control plane executes `Publish`, `Promote` and `Rollback` as Temporal Activities behind gates. Agents prepare; they do not deploy.
- **FR-RL-2** **Failure handling**: if a stage's verification fails, the release is marked failed, the stage is rolled back when its driver supports rollback (Flux: revert the env-repo commit), and a **bug issue** linked to the release and its suspect issues is created automatically.
- **FR-RL-3** Capability mismatches are rejected when stage config is saved.

### The release workflow (D114)

Each merge the merge queue makes asks the repo's `Release` workflow (one per repo, `release/<repo>`, signal-with-start from the merge Activity) for a release of its merge commit. One release runs at a time; requests that arrive meanwhile are batched, and the next release is of the newest commit asked for, which contains the others. A release:

1. **Prepare.** Read `stages:` from `.factory/config.yaml` at the commit of each repository the release records (D192, below) and snapshot them in the order they run. No release stages: nothing is released. Stages that do not parse, that their drivers reject, or that need what the deployment cannot do yet (a `human` gate before M8, `verify` without a verifier) record the release as `failed` with the reason. Otherwise record the release with its issues (D110; the merge queue moves an issue to `merged` as it merges, before it asks for the release, D121) and start it.
2. **For each release stage, in order:** record the deployment, `Publish`, ask `Status` until the stage runs the commit (every 10 seconds, at most 15 minutes), then `verify`. The deployment records how the verification ended, with the failed tests (D130).
   **With flags (D162):** for a stage that has `verify: e2e-suite` and `flags`, and a release whose issues ship behind flags, `verify` is two verifications. The stage's flag driver first publishes the release's flags to the stage's flag file, off, and the workflow waits until flagd serves them; the suite runs with `E2E_FLAG_STATE=off`; the flags are promoted to `full` and waited for; the suite runs with `E2E_FLAG_STATE=on`. The deployment records both, each with its flag state, and the flags stay on at the stage.
3. **A stage that fails** (publishing, not running the commit in time, or verification) ends its deployment `failed` with the reason and stops the release. It is rolled back when the stage allows (`rollback`, or the driver can when unset); the release ends `rolled_back`, or `failed` when it was not rolled back or rolling back failed.
   **A failed verification** is a bug in what the release contains, so it also opens a bug issue on the provider (D115). The issue carries the intake label and `bug`, so it lands on the board as a draft bug that runs `bug-fix` once someone starts it. It names the release, its commit, the stage and whether it was rolled back, and the failing tests. It lists the suspects: the release's issues the failing tests are tagged with, or every issue in it when none is. A deployment that fails, because publishing failed or the stage never became healthy (the driver's error or status, such as Argo CD's Degraded), opens a bug issue too, whether or not it was rolled back (D224). It is titled "Release X failed to deploy to STAGE", gives the driver's message and whether the rollback succeeded, has no failing tests, and lists every issue of the release as a suspect. A verification that could not judge the release (inconclusive), a failed human gate and a failure to record the deployment open none. A release that fails as an open bug issue of an earlier release says, the same repository, stage and failing tests or a failed deployment of the stage, comments on that issue and records it instead of opening another (D267).
   **A progressive stage (D161)** deploys nothing: it publishes the release's flags, `off`, waits until the stage serves them, starts a rollout per flag (below) and passes. The release does not wait for the rollouts.
4. **Every stage passed:** the release `succeeded` and its issues are `released`.

A merge made by a person on the provider (D61) asks for no release; the next merge from the queue releases it with everything else.

### Waiting for a release (D191, D199)

A sub-issue joined to another by a `released` dependency starts once that issue is `released`: a succeeded release of the project carried its merged change (D110), which with D192 means every repository's stages of that release passed. Where no release will deploy the change, the merge counts instead, so a stage-less shared library does not make its dependents wait for a deploy that is not theirs: `PrepareRelease` marks (`issues.release_not_needed_at`) the project's merged issues whose merged change requests are all in repositories that declare none of the release's stages, and every merged issue when no repository declares one, so that a project with no stages at all, which makes no release (above), still lets a `released` dependent start. The dependent's run is told what each blocker came out as: per repository its change merged in, the version the first succeeded release that carried it gave that repository (`release_versions`, D186) with its commit, else the commit its merge made, and its coder moves the repository's module, package or schema version to it. A change a person merged by hand asks for the project's release when an issue waits for it (the watcher of D61), as a queue merge does. A group of `together` sub-issues merges as one, so the `released` and `blocks` edges must not make the groups wait for each other in a cycle: a split that does is refused when it is saved, and an issue in such a group fails at its start with the reason (D199).

### Releases of several repositories (D180)

A project with member repositories (D172) ships them together. The `Release` workflow stays the primary repository's (`release/<primary>`), and a release records one commit per repository in the project's order (`release_commits`); `releases.repo` and `releases.sha` are the primary's commit, which the version, the tag and the provider release belong to.

- **Which commits.** A merge asks for the project's release with the commit it made in its repository and the head of every other repository's base branch at that moment. A merge into a member alone asks for it too, with the primary's current head, so a change of only the mobile client is released; a release is then named by all its commits, not by the primary's alone. A change set asks once, when it is complete (D179), with each merged member's commit. The commits travel in the release request, so retries prepare the same release.
- **Which issues.** An issue is in a release when each of its merged change requests merged no later than the commit its repository's entry records (D110, per repository). The release agent's task lists every commit and the issues of every repository; the bump is proposed from all of them.
- **What a driver does with them.** The Subject of a release carries every commit (`Subject.Commits`, `Subject.commits` in the proto). A driver deploys the commits it knows how to and reports the others in `Status.NotDeployed`; the control plane records them on the deployment and the releases page shows them. That is not an error. `flux` deploys the subject's own commit (D117) and reports every other repository as not deployed by the stage; `flagd` publishes flags and reports none. `github-releases` (D196) is what publishes a mobile repository's commit.
- A project with one repository sends no commits and runs as before.

### The `github-releases` driver (D185, D196)

A stage with driver `github-releases` tags the commit of the repository that declares it with that repository's version and publishes a GitHub Release with the release agent's notes, through the git provider (the call the core publishes versions with, D129). It has no `config`, cannot roll back (a published release stays; the stage cannot ask for `rollback: true`) and has no health to verify, and it reports the release's other repositories as not deployed. Its capability is `versions`: a driver that has it needs the repository's version, so the project must have `release.agent` on (checked when the configuration is saved), and the release waits, before the stage, for that repository's notes session, which runs next to the earlier stages, then gives the driver `Subject.Version` and `Subject.Notes`. A repository with nothing new in the release has no version and the stage publishes nothing. The version is recorded before the driver runs, so a retry publishes the same one. The core's publishing after the last stage does not publish a repository twice: the provider returns the release that exists for the tag, and the core records its page. A later stage failing leaves the release published, since a stage that publishes cannot be undone.

### The `registry` driver (D209)

A stage with driver `registry` means "this image is published": it copies the release's image by digest from the repository its build pushed to, to a target repository and tags, over the OCI distribution API, and reports the digest as the stage's version.

```yaml
stages:
  - name: published
    driver: registry
    config:
      credential: ghcr                      # an oci-registry driver credential (D207): host, user, token
      source: ghcr.io/misarescu/frankie-dummy
      sourceTag: "sha-{short}"              # default
      target: ghcr.io/misarescu/frankie-dummy-released
      tags: ["{version}", "latest"]         # default ["{version}"]
```

`{version}` is the repository's vX.Y.Z, `{sha}` and `{short}` the commit. The credential serves any repository on its host; another host is read anonymously. The driver reads the source manifest by tag and keeps its exact bytes, copies every blob it references (for an index, every child manifest and its blobs; a cross-repository mount on one host, a streamed copy otherwise or when the mount is refused; blobs the target has are skipped), then puts the manifest under each tag, so the target digest equals the source digest. A repeat finds everything in place. Status is ready when every tag of the target has the digest (`<target>:<tag> at <digest>`), progressing otherwise. Its capability is `versions` (so the project needs `release.agent`): a repository with no new version in the release publishes nothing when a tag names `{version}`. A tag with a placeholder that already names another image is refused for good; a tag without one (`latest`) moves. There is no rollback: a version tag is final. A missing source, a refused login or a credential of another kind fail the stage for good; a registry error or an unreachable host is retried.

### The `gitlab-releases` driver (D210)

`gitlab-releases` is the `github-releases` driver for a repository whose connection is GitLab: the same implementation, capabilities, state and idempotence, publishing a GitLab Release. Each name serves its own provider only. A stage whose driver names another provider than its repository's connection refuses the release when it is prepared ("stage store: driver gitlab-releases publishes GitLab Releases, but o/app is on github") and the publish refuses it again, for good.

### Stages and versions per repository (D185, D186, D192)

Each repository of a project declares the stages that deploy it, in its own `.factory/config.yaml`; a member's `stages` are read as the primary's are (a member's `workflow`, `services` and the rest of the file still have no effect, D175). The release reads each repository's configuration at the commit the release records for it and runs the stages together:

```yaml
# Goodreads-Clone/.factory/config.yaml            # GoodreadsCloneMobile/.factory/config.yaml
stages:                                           stages:
  - { name: staging, driver: flux, ... }            - { name: store, driver: github-releases, gate: human }
  - { name: prod, driver: flux, gate: human }
release: { agent: true }
```

- **Order.** The repositories in the project's order (the primary first), each one's stages in its own order; the progressive stage (D161), whose rollouts publish the release's flags, always runs last of all. A stage name is declared once in a project; a preview stage and the progressive stage (at most one in the project) are the primary's or, for the progressive one, any repository's; a member declares no preview. Each repository's stages are checked as a project's are (D113), and a mistake in any of them fails the release before its first stage, naming the repository.
- **What a stage deploys.** The commit of the repository that declares it: its driver's `Subject` is that repository and commit, with every commit of the release in `Subject.Commits` (D180). A repository with no stages has its commit recorded and nothing deployed. The deployment records its stage's repository (`deployments.repo`). Verification, the human gate and the analysis of a failed verification run in the stage's repository; the bug issue, the flags' rollouts and the release's workflow stay the primary's.
- **Versions.** With the release agent on (the primary's `release: {agent: true}`), each repository of the release gets its own version, notes and tag (`release_versions`), except a repository whose commit is the one its last version names: that one is not bumped and not tagged. A repository that never had a version gets `v0.1.0`. The agent runs one session per versioned repository, next to the stages, in that repository at its commit; the task lists that repository's issues (an issue belongs to the repository its merged change requests are in) and the release's commits. The version is the repository's own last version bumped as its notes propose (D129). When every stage passed, each versioned repository's commit is tagged `vX.Y.Z` and its provider release published with its notes, in the project's order; a failed or rolled-back release gets no version in any. `releases.version` and the other columns D129 added remain the primary's.

### The release agent (D129)

A project opts in with `release: {agent: true}` in `.factory/config.yaml`. Its release workflow then runs the `release-agent` role, read-only, in a sandbox pod, for two jobs:

1. **Prepare.** While the release moves through its stages, the agent reads the release commit, the diff from the last released version, the `## Unreleased` entries of `CHANGELOG.md` and the release's issues. It returns, under the `release-notes` contract, a proposed bump (`major`, `minor` or `patch`) with its reason, and the release notes in Markdown, one entry per issue. The control plane computes the version from the last version a release of the repo got. The first is `v0.1.0`. While the version is below 1.0.0, a breaking change bumps the minor part. When every stage has passed, the control plane tags the release commit `vX.Y.Z` and publishes a provider release (a GitHub Release) with the notes, through the `GitProvider`. A failed or rolled-back release gets no version, and its issues are in the next release, whose agent describes them all. If the agent fails or its answer breaks the contract, the release goes on. The bump then comes from the issue types (only bugs: `patch`; otherwise `minor`), and the notes list the issues' titles with their change requests. Nothing is committed to the repository: `CHANGELOG.md` stays as the coders write it.
2. **Interpret a failed verification or deployment.** Before the bug issue of a failed verification (D115) or deployment (D224) is opened, the agent reads the failing tests or the deployment's error, the release's issues and their diffs, and returns, under the `release-analysis` contract, the likely culprits with how likely each is and why. The analysis is a section of the bug issue. The suspects from the tests' tags stay as they are. If the agent fails, the issue is opened without the analysis.

A third job, the advice on each rollout step's gate, runs after the release (see "Feature flags", D212).

The agent's sessions are the steps of a *release run*, a Run that belongs to the release instead of an issue. Their transcripts, cost and tokens are recorded like any step's. Their keys share a per-release budget (`controlPlane.release.agentBudgetUSD`, default 1 USD). Like an issue's steps, their pods and the toolchain builds they start reach the project's egress hosts, read at the release commit (D140). The stage's verification shares that build. The agent never deploys and never pushes (FR-RL-1).

### The factory-driver server (D211)

The release agent's sessions are offered the `factory-driver` MCP server (`04`, "Agent MCP servers"), so it can read where a release stands and propose what a person should decide at a rollout step. Its tools are scoped to the session's project and release and read Postgres; none deploys, promotes or decides.

- `release_status`: the session's release: its status, its version for each repository, and for each stage its deployment (`phase`, `message`, times) with how its verification ended, in each flag state (D162).
- `stage_status` (`stage`): the stage's deployment of the session's release in the same shape; `deployed: false` with a message when the release has not reached the stage. A session with no release reads the latest of the project's last 20 releases that reached the stage.
- `flag_rollout_status` (`flag`): the flag's state and percentage, why it is held, its rollout steps with their gate (`human` or `none`) and where each stands (`done`, `waiting` or `next`), the gate that waits for a person with its reason and advice, and the history of the last three rollout runs' steps with each gate's decision, who decided and the advice it had.
- `propose_rollout_step` (`flag`, `step`, `decision` `advance` or `hold`, `reason`): records the proposal as **advice** on the pending human gate of that flag's step in the session's project (`approvals.advice`, `{by, decision, reason, at}`, replacing an earlier proposal). It fails when no gate of the flag waits at the step, and says at which steps one does. It never approves or rejects: the approvals inbox shows "Release agent advises: advance" or "hold" with the reason under the gate's own reason, and the person decides as before (D161).

A call is scoped by the session, not by its arguments: a tool cannot name another release, and a flag or gate is looked up by key in the session's project only.

### The flux driver (D117)

```yaml
- name: staging
  driver: flux
  config:
    repo: misarescu/Goodreads-CD                          # the GitOps repository Flux syncs
    path: apps/goodreads/staging/kustomization.yaml       # pins the stage's image
    image: ghcr.io/misarescu/goodreads-clone              # the images entry a release sets
    versionURL: http://goodreads-stg.192.168.3.7.nip.io/api/version
    # branch: main, tag: "sha-{short}", versionField: version (defaults)
```

`Publish` commits the release's tag (`newTag` of `image`) to `path` on `branch` with the provider credential, editing only that line, and names the deployment in the commit message; a stage that already pins the tag is left alone. `Status` is ready once `versionURL` reports the release's commit (its full SHA or a prefix of at least 7). `Rollback` commits the previous tag back, only while the stage still pins the release's tag. Capabilities: rollback and health.

### The argocd driver (D208)

```yaml
- name: staging
  driver: argocd
  config:
    credential: argocd-stg                                # an argocd driver credential (D207): Argo CD's URL and an API token
    application: goodreads-stg                            # the Argo CD Application that syncs path
    repo: misarescu/Goodreads-CD                          # the GitOps repository the Application tracks
    path: apps/goodreads/staging/kustomization.yaml       # pins the stage's image
    image: ghcr.io/misarescu/goodreads-clone              # the images entry a release sets
    # branch: main, tag: "sha-{short}" (defaults)
```

`Publish` and `Rollback` change the GitOps repository exactly as `flux` does (the two share one implementation), and `Publish` then asks Argo CD to refresh the Application so the stage does not wait for its poll. `Status` reads the Application with the credential's token and is *ready* once it is `Synced` and `Healthy` and its images include `image:tag` of this release; *failed* when it is `Degraded` with that image deployed, or when Argo CD's last sync of the deployment's commit ended `Failed` or `Error`; otherwise *progressing*, with a message saying what Argo CD reports (sync, health, images). A 401, 403 or 404 from Argo CD, or a credential that is missing or not of kind `argocd`, fails the stage for good; a 5xx or an unreachable server is retried. `ValidateConfig` checks the shape only. Capabilities: rollback and health.

### The flagd driver (D160)

```yaml
- name: rollout
  driver: flagd
  config:
    repo: misarescu/Goodreads-CD                          # the GitOps repository Flux syncs
    path: apps/goodreads/production/flags.json            # the flagd definition file
    evaluateURL: http://flagd.stages.svc:8016/ofrep/v1    # OFREP of the flagd that serves it
    rules:                                                # JSONLogic conditions, who each audience is
      internal: { in: [{ var: email }, ["a@example.com"]] }
      test-pool: { "==": [{ var: pool }, beta] }
    # branch: main (default)
  steps:
    - { name: internal }                  # gate: human (default) or none
    - { name: test-pool }
    - { name: percentage, percentage: 25 }
    - { name: full }
```

A flag chooses who sees what is already deployed, so the driver deploys nothing: it edits `flags.<key>` in the flag file and leaves every other flag and key alone, committing through the provider with the blob it read (a concurrent change is refused, not overwritten). Each flag's definition has the variants `on` and `off` and, per state, `off` (default off), `internal` (on for the `internal` rule), `test_pool` (on for `internal` or `test-pool`), a percentage `p` (on for those, and for `p`% of everyone else, bucketed by the flag's key and the user's targeting key) and `full` (default on). It carries `metadata.frankieRevision = <deployment id>/<state>[-<percentage>]`. `Publish` adds the flags a release introduces (`Subject.Flags`) as `off`; `Promote` sets `RolloutStep.Flag` to the step; `Rollback` puts back what the deployment replaced, only while the flags still carry its revision. `Status` asks the flagd's OFREP endpoint (`POST <evaluateURL>/evaluate/flags/<key>`) and is ready once each flag the deployment changed is served at its revision. Capabilities: progressive, rollback and health. A step with `percentage` has 1 to 99; steps run in the order above, `full` last and required; the save-time check also asks the driver (`drivers.StepChecker`) whether its config supports them, e.g. that an `internal` step has `rules.internal`.

A stage that is not the rollout can have the driver publish a release's flags to the flag file its own app reads, so the e2e suite runs against both flag states (D162):

```yaml
- name: staging
  driver: flux
  url: https://goodreads-stg.example.ts.net
  verify: e2e-suite
  flags:
    driver: flagd
    config: { repo: misarescu/Goodreads-CD, path: apps/goodreads/staging/flags.json, evaluateURL: http://flagd.staging.svc:8016/ofrep/v1 }
```

### Where stages run (D108)

For Goodreads-Clone, the M7 proving project:

| Stage | Cluster | Deployed by | Verified by |
|---|---|---|---|
| preview (per change request) | the homelab (D124) | the homelab's Flux, from ResourceSet inputs Frankie's `flux-preview` driver commits to `misarescu/Goodreads-CD` | its e2e tests against the preview's URL, before merge |
| staging | homelab | the homelab's Flux from `misarescu/Goodreads-CD` (`flux`) | `/api/version` reports the release's commit, then the e2e suite against the stage's URL |
| prod | homelab | the same, behind a human gate | as staging |

Frankie holds no credential for the homelab: it changes a stage only by committing the stage's image tag to the GitOps repository through the `GitProvider`, rolls back by reverting that commit, and reaches the stage's URL over Tailscale (D118). On the tailnet `tail9cf1a9.ts.net` each stage is its own device (`goodreads-stg`, `goodreads`, tagged `tag:goodreads-stage`), which the Tailscale operator on Kapsule reaches through an egress Service per stage: `http://goodreads-stg.stages.svc.cluster.local` is staging's URL there, for the control plane (the `flux` driver's `versionURL`) and for verification pods alike.

### Driver credentials (D207)

A driver that reaches a system other than the git provider (the `argocd` and `registry` drivers, D208, D209) logs in with a **driver credential**: a named row an administrator enters in Settings > Driver credentials (`/settings/driver-credentials`), stored in Postgres with its secret sealed by `FRANKIE_CREDENTIALS_KEY` like a git connection's credential (D148) and a model provider's key (D166). A credential has a unique lowercase `name`, a `kind`, an `endpoint`, a `username` (registries only) and a write-only secret. Kinds: `argocd` (the Argo CD server's URL, `https://argocd.example.com`, no path; the secret is an account's API token) and `oci-registry` (a registry host with an optional port, `ghcr.io`, no scheme; a username and a token or password that may push). A stage's driver config names one by `credential: <name>`; the driver asks `drivers.Lookup(ctx, credentials, name, kind)`. A missing name, or one of the wrong kind, is `ErrInvalidConfig` and so fails the stage for good (no retry); the secret is only ever in a control-plane Activity's memory, never in a stage's config, a Deployment's state, an event or a log. Deleting a credential a stage names fails that stage from then on. The API is `GET/POST /api/driver-credentials` and `PUT/DELETE /api/driver-credentials/{id}`: anyone signed in lists (name, kind, endpoint, username and a hint of the secret's last four characters), an administrator writes, a PUT without a secret keeps the stored one, and the name and kind cannot change.

### Release driver interface

```go
// internal/drivers (D112); the gRPC service is proto/frankie/driver/v1/driver.proto.
type Driver interface {
    Name() string               // how stage configuration names it, e.g. "flux"
    Capabilities() Capabilities // Rollback, Progressive, Health, Preview
    ValidateConfig(ctx context.Context, config json.RawMessage) error // at save time
    Publish(ctx context.Context, r Request) (State, error)  // returns once the change is made
    Status(ctx context.Context, r Request) (Status, error)  // progressing, ready or failed
    Promote(ctx context.Context, r Request, step RolloutStep) (State, error) // only if Progressive; step has Name, Percentage, Flag
    Rollback(ctx context.Context, r Request) (State, error)                 // only if Rollback
}
// Request: the Stage (name, driver config), the Subject (repo, commit, and a
// release, with the Flags it introduces and the Commits of every repository of
// the project (D180), or, for a preview, a change request) and the Deployment
// (ID, State). Status says which of the Subject's repositories the driver did
// not deploy (NotDeployed).
// State is the driver's own JSON object, stored on the Deployment and handed back.
```

- The contract is a **gRPC service** (`proto/driver.proto`), so a driver can be an **out-of-process plugin** (hashicorp/go-plugin, like Terraform providers) and a new target never touches the control plane. M7's built-in drivers implement the same interface in-process; the plugin host comes with the first driver built outside this repository (D109). Either way drivers run only in control-plane Activities.
- **First drivers**: `flux`, `argocd` (D208), `flux-preview`, `flagd`, `github-releases` (D196), `registry` (D209), `gitlab-releases` (D210). Later candidates: Helm charts, npm/PyPI/Go module tags, update feeds.
- **Executors**: all steps (builds, verification) run in Kubernetes pods for now, so supported projects are limited to what the cluster can build. A later `runsOn:` field can target external executors (e.g. macOS/Windows hosts for signing and notarization).

## Verify runs (M20, D217, D246, D247, D249, D252)

A **Verify run** is an agent session that drives a deployed target the way a user would, records evidence and files a bug per finding. It never gates a merge and never rolls anything back (D217). This section describes configuration, the role and its report, storage and credentials (D246, D247), and the run itself: its workflow, session, tools, findings and start (D249). The triggers are described under Triggers (D250; `verify-map` is D251); the pages are D252's.

**Configuration (D246).** `verify` in `.factory/config.yaml`, parsed strictly with the rest of the file (`config.Verify`, `Project.Verify`) and validated at save time:

```yaml
verify:
  image: {}                    # default: the platform's verifier image
                               # {setup: .factory/verify/setup.sh} appends a layer to it
                               # {ref: ghcr.io/acme/verifier@sha256:<64 hex>} an external image
  maintain: {schedule: "0 6 * * 1"}   # verify-maintain; weekly when unset, "" turns it off
  targets:
    - name: staging            # lowercase slug, unique, at most 40 characters
      stage: staging           # a stage of the project; the target's name when empty
      url: ""                  # or an explicit http(s) URL instead of the stage's
      schedule: "0 3 * * *"    # five-field cron, UTC; empty means never on a schedule
      afterRelease: true       # start a run once a release passed the stage
      onDemand: true           # a person may start a run; true when unset
      budgetUSD: 3             # 0 to 1000; 0 means the verifier role's default (3)
```

A target needs a URL: its own `url`, else the URL of its stage (the stage must exist and have one, and not be a preview stage whose URL has a change request placeholder). `afterRelease` needs the stage to exist in `stages`. `image.setup` and `image.ref` are exclusive; a `ref` must be pinned by digest. A target with no schedule, no `afterRelease` and `onDemand: false` is refused, since nothing would start it. At most 10 targets. Cron is parsed by `config.ParseSchedule(spec) (Schedule, error)` with `Schedule.Next(after time.Time) time.Time` (UTC, whole minutes, zero when it never fires): an in-house five-field parser (`*`, numbers, ranges, steps, lists; no names or macros; when both day fields are restricted either matches, as in Vixie cron). The scheduler of D250 uses the same function, so what validates is what fires. `Verify.Target(name)`, `VerifyTarget.StageName()`, `.OnDemandAllowed()`, `.BaseURL(stages)` and `Verify.MaintainSchedule()` resolve the defaults.

**The `verifier` role and its report (D246, D286).** `roles/verifier.yaml` (docs/spec/03): default harness `claude-code`, default budget 3 USD, tools `read`, `grep`, `glob` and `bash` (a shell for `curl` and the browser tool), and `verify: true`, which offers a session of the role the `verify` MCP server (`record_evidence`, `open_findings`; D249). It names no model, so the deployment's default applies; a project overrides the role with `.factory/roles/verifier.yaml` to pick another. Its contract `verify-report` (`domain.VerifyReport`, `roles/schemas/verify-report.json`) is `{journeys: [{feature, journey, status: passed|failed|inconclusive, notes?}], findings: [{fingerprint, title, feature, journey, steps[], expected, actual, evidence[], severity: low|medium|high}], uncovered: [{feature, reason}], changes: [{issue, status: verified|failed|inconclusive|not-verifiable, notes?, steps[], evidence[]}], summary}`; a fingerprint is a stable slug (`^[a-z0-9][a-z0-9-]{2,79}$`), unique in the report, and `changes` is one entry per issue of the release the run verified, an optional field so reports written before D286 stay valid. `not-verifiable` is an expected answer for a change with no user-visible behavior. `VerifyReport.Status()` is failed with any finding, failed journey or failed change, inconclusive with anything uncovered, an undecided journey or an inconclusive change and nothing failed, passed otherwise. Only a Verify run executes the role: a workflow step naming it is rejected at save time. When a run is given a release's changes (D286), its task names each issue with its key, title, type, labels, flag and spec, asks the session to prove each on the target and to report one `changes` entry per issue, and says the map's journeys are still walked after the changes.

**Storage (D247, D286).** `verify_runs` (project, target, trigger `schedule|release|on-demand|prove`, optional release, the map commit, status `queued|running|passed|failed|inconclusive|error`, summary, the report, budget, workflow ID, who asked), `verify_evidence` (object-store key, kind `screenshot|response|log|other`, content type, size, caption), `verify_findings` (one row per run and fingerprint: `opened` or `commented`, the issue), `verify_run_changes` (one row per run and issue: the issue, the release, status `verified|failed|inconclusive|not-verifiable`, notes, the steps walked, the evidence ids it cites, the map issue that read it and when), `verify_credentials` and `verify_schedules` (when the scheduler last fired a target's schedule, or the project's maintenance). The agent session of a Verify run is a row of `runs` with `verify_run_id` set, a fifth kind of subject beside issue, release, preview check and flag; it reaches its project through the Verify run for access (D187), and deleting a project removes its Verify runs, evidence, findings, proofs, credentials and schedule marks, an unfinished Verify run blocking the deletion. Finishing and starting a run are idempotent; filing a finding again returns the row it made, and recording a proof again returns the row it made.

**Credentials (D247).** The app's test accounts are secrets a session gets as environment variables named in the feature map. `GET|POST /api/projects/{project}/verify/credentials` and `PUT|DELETE /api/projects/{project}/verify/credentials/{id}` need the permission `project.settings`. A credential is a target (a target name), a name (an environment variable name, `^[A-Z][A-Z0-9_]{0,63}$`) and a secret, unique per project, target and name. The secret is sealed with the credentials key (D148) like a driver credential (D207): it is never returned, only a hint of its last characters, and `PUT` replaces the secret (the target and name do not change). The session activity opens the secrets and sends them in the runner's start request, never in a pod spec or workflow history (invariant 1; D249). **Typing one (D284).** The browser tool never sees the environment, so the runner hands the session's credentials to `frankie-browser` as `--secrets <file>`, a dotenv file in a private temp directory outside the evidence directory (mode 0600, removed when the browser stops). The model types a credential into a field with `browser_type` or `browser_fill_form` by its name; the Playwright MCP server substitutes the value and masks it in what it returns, and the runner's event log redacts the value as before.

**Permission.** `verify.run` (start a Verify run on demand, ask for the feature map) joins the catalogue and the `admin` and `member` presets; a migration appends it to those two rows, and an administrator adds it to custom roles in Settings > Roles.

**Pages and read API (D252).** `/projects/{project}/verify` shows each target of the config (what starts it in words, the next scheduled run, the budget, its latest run and **Run now** for a target with `onDemand` to a person with `verify.run`, off while a run is queued or running), the feature map (`.factory/verify/` at the base branch: present with its feature count, or a prompt to write it) and the project's Verify runs. `/verify-runs/{id}` is one run: its journeys, findings (severity, steps, expected, actual, what Frankie did: the issue it opened or the one it commented on), what the verifier could not cover and its evidence, a screenshot opening in a window and `#evidence-<id>` scrolling to one; it refreshes while the run is going. The agent session is an ordinary run page headed `Verify run on <target>` with crumbs back to the Verify page. `Verify credentials` in project settings (D247) lists a target's secrets by name and hint and adds, rotates and deletes them. The production gate lists the checks before its stage, each with a status badge (D281): each earlier stage's verification of the release, then the Verify run of the target of the stage before it that tested the gate's release (`failed` `Staging Verify on v0.6.2: 2 findings, 3 min ago`), the run the release started there, or a run created while the stage served the release's commit. Otherwise the Verify row says `not run` and names the latest finished run, muted, as one of an earlier build. It is information for the person deciding, not a rule. Reads: `GET /api/projects/{project}/verify`, `GET /api/projects/{project}/verify/runs`, `GET /api/verify-runs/{id}` (permission `project.view`), and `release`, `release_stages`, `verify_target`, `verify` and `verify_on_release` on a release gate of `GET /api/approvals` (D281). `GET /api/verify-runs/{id}` also carries `changes`, one per release issue the run proved: its status, notes, the steps the verifier took and the evidence each cites.

**Proofs in the read API (D286).** A release's issues are proved by its Verify runs, and the proof travels with the release and the issue. `GET /api/releases/{id}` lists each issue's `proof` as `{status, notes, steps, verify_run_id, evidence:[{id, caption, kind}]}`, the newest proof when a run proved the issue more than once, or `null` when no run did. `GET /api/issues/{key}` carries the issue's newest `proof` the same way, plus the `release_version` of the release it was proved in. A release with issues also carries `proofs: {verified, total}` (the newest status per issue, in the list rows too), so a release row and the release's issue list read `N of M verified`. Both read the proof rows the run recorded (`verify_run_changes`) and the evidence they cite, under the same `project.view` permission. The issue page shows the proof of its release on its stage, the run's page shows each issue it proved with the verifier's steps and evidence, and a proof's evidence opens in a window as a finding's does.

### The feature map (D251)

The map is `.factory/verify/README.md` and `.factory/verify/features/<feature>.md` in the primary repository, written and kept by agents through the normal change-request path (docs/spec/03, `verify-map` and `verify-maintain`). **Asking.** `POST /api/projects/{project}/verify/map {"kind": "map" | "maintain"}` (`verify.run`; the body may be empty for `map`) writes the issue "Write the Verify feature map" or "Update the Verify feature map" through the project's tracker (`issuewrite.Writer`, as the board does), labelled `verify-map` or `verify-maintain` and `no-flag`, marks it ready and asks the scheduler to start it (D62), as the person. It answers 202 `{"key", "kind"}`; 409 says the project has no verify targets, has a map already (`map`) or none yet (`maintain`), or has an open issue of that kind (an issue is open until it is merged, failed or canceled); 502 that the tracker refused, or that the issue was written but could not be started (its key is in the message); 503 that issues cannot be written here. The Verify page's feature map card has **Write the feature map** (no map) or **Update the feature map** (a map), for a person with `verify.run`, off while the project has no target, and links the new issue. **What each asks for (D283).** The button and the timer both open the same "Update the Verify feature map" issue, which asks the mapper to read the current map and the whole code of the project's repositories, compare them, add the missing features, rewrite the journeys that no longer match what a user sees, remove what no longer exists and keep what is true; if everything matches it says so and changes nothing. They do not look only at recent changes, because a map can be out of step for other reasons. **Proven changes (D286).** A maintenance issue is handed the project's verified proofs that no map update has taken (`Store.ListUnmappedVerifiedChanges`): for each, the issue key, its title, the steps the verifier walked and a link to the evidence (absolute when `auth.publicURL` is set, relative otherwise). The mapper is told to add a feature or a journey for each one, check it against the code and keep only journeys the verifier could actually run. Once the issue is written, `Store.MarkVerifyChangesMapped` records its key on those rows, so a later update does not repeat them; a failed or inconclusive proof never feeds the map, and a map issue gets none. A change to the map from an issue that is not `verify-map` or `verify-maintain` is raised for a person at the protected-changes gate with the map's rule named (docs/spec/03, D286). **Maintaining.** the schedule poller of D250 (`verifyschedule.Poller`) also reads each project's `verify.maintain.schedule` from the config at its base branch head, with the same rules as a target's (`verifymap.Maintainer` is what it calls) (weekly by default, `""` turns it off, D246); when a slot came due, the project has a map (`.factory/verify/README.md`) and no `verify-maintain` issue is open, it writes one as above, as "Frankie (verify maintenance)". The first time it sees a project it only records the time (`verify_schedules`, kind `maintain`, target `""`); the slot is recorded before the issue is written and slots missed while Frankie was down count once. An issue the mapper finds nothing to change for ends `done` with the mapper's answer posted on the issue and no change request or merge, as an investigation does (D285): the `verify-mapper` role may answer instead of pushing on its first pass. **The proof** is the run of docs/spec/03, `verify.prove`: trigger `prove`, the issue branch as `Ref`, `MaxJourneys: 1`, budget capped at 1 USD, no findings filed; its task says it is a proof of a draft map and to mark a journey `failed` with notes when a step cannot be followed rather than work around it.

### The Verify run (D249)

**Starting one.** `POST /api/projects/{project}/verify/runs {"target": "<name>"}` needs `verify.run` and answers 202 `{"id": "<run id>"}`; 404 says the project's config at its base branch has no such target, 400 that the target has `onDemand: false` or the name is not one, 409 that a run of the target is queued or running (or that the repository's config cannot start a run: no primary repository, a config that does not parse), 503 that workflows are not running. The API, and the schedule and release hook of D250, start runs through `activities.VerifyStarter.Start(ctx, VerifyStart{ProjectID, Target, Trigger, ReleaseID, Ref, By})`, which `controlplane.VerifyStarter` implements (the release hook also passes the release's `Changes`, the issues to prove, D286): it checks the target and that none is active, records the run `queued` with the target's budget, and starts the `VerifyRun` workflow `verify/<id>`. Two requests at once for one target may both start, which costs a run and breaks nothing.

**The workflow.** `VerifyRun` resolves the run (`PrepareVerifySession`: the config, the `verifier` role and the map at the commit the ref resolves to; the run's map commit and budget are recorded and the run starts), makes the pod's image (`EnsureVerifierImage`), launches the pod, runs the agent session, deletes the pod, files the findings and finishes the run. The agent session is an agent run of the Verify run (`runs.verify_run_id`, the step `verify`) with the verifier role's prompt and a read-only workspace of the map's commit; the run's page shows it like a release agent's. Its model spend is capped by the run's budget less what the run has spent. What Frankie cannot do (resolve, image, pod, session, a cancel) ends the run `error`; what the session reports ends it `passed`, `failed` or `inconclusive` by `VerifyReport.Status()`, except that a session that used up its budget is `inconclusive` and its findings are filed anyway.

**The image.** The verifier image of the deployment (`agent.verifierImage`, D248), or `verify.image.ref` (an external image pinned by digest), or, with `verify.image.setup`, the verifier image plus a layer made by running that script as read at the run's commit, built once per script and base image (repository `verifiers/<owner>/<repo>`, tag `vf-<hash>`) and kept by the registry's collector like a toolchain image.

**Evidence and findings.** The verify tools, offered to a session of a role with `verify: true`: `record_evidence {path, kind?, caption}` keeps a file of the pod (a screenshot, a response body, a log, at most 10 MiB, at most 100 per run) in the object store and returns its evidence id; `open_findings {}` lists the open issues of the target that earlier runs filed, with their fingerprints, which the agent reuses so a repeat is recognized. Without an object store a run keeps no evidence and says so in the tool's answer. The agent's last message carries the `verify-report`, the first JSON object in it (a fence, prose or markup around it is ignored, D256); for each finding the control plane lists the project's open issues labelled `verify-found` and either comments on the one whose marker has the same fingerprint and target, or opens a new `bug` issue (labelled with the intake label, `bug` and `verify-found`) with the finding's severity, steps, expected and actual results, evidence links to the run's page, and the markers. Each finding is recorded once per run, so a retried activity files what is left. A `failed` change is one of those findings: the verifier does not repeat it under `findings`, and the control plane files its bug itself, with a fingerprint derived from the issue key and the target, so a repeat on the same target comments on the open bug instead of opening a second, and a body that names the release, the issue the change proves and the evidence. A run given a release's changes (D286) records one proof per issue when it finishes: the report's status, notes, steps and the run's evidence it cites, and `inconclusive` with the note `not reached` for an issue the report never answered, so a run that ended in error or used up its budget still records every issue. Neither fails the release nor rolls it back (D217). `GET /api/verify/evidence/{id}` (permission `project.view` of the run's project) streams a piece of evidence: its recorded type (an image, plain text or opaque bytes, read from the bytes when it was recorded, never taken from the agent), `X-Content-Type-Options: nosniff` and a `sandbox` CSP; images and text open inline, other types download; 404 without an object store or when the object is gone.

**Triggers (D250).** A run starts on demand (above), on a target's schedule and after a release. A poller of the control plane looks every 5 minutes at the `schedule` (cron, UTC) of each target in each project's config at the base branch head. It starts a target whose next slot after `verify_schedules.last_fired_at` has passed, recording the fire first so a slot starts one run; the first time it sees a schedule it only records the time; several missed slots start one run; a target with an active run skips the slot. `afterRelease: true` starts a run when a release passed the target's stage: the Release workflow, behind `GetVersion`, calls the `StartVerifyRuns` activity after the stage's deployment and verification passed, with the targets snapshotted on the stage; it does not wait for the runs, skips a busy target and never fails the release. The run it starts is given the release's issues, each with its key, title, type, labels, flag and the spec or acceptance criteria a person asked for (D286), and the session proves each on the target: it reports one `changes` entry per issue, `verified`, `failed`, `inconclusive` or, when the change has no user-visible behavior, `not-verifiable`, and it still walks the map's journeys.

**Credentials and the network.** The session activity opens the target's credentials and gives them to the runner in the start request; they are not in the pod spec, the workflow input or history, or any log. The pod (`frankie.dev/role: verify-agent`) is sized like a coder's, with `podResources.verifier` to tune it, and has no project services. Its NetworkPolicy is an agent's (DNS, the egress proxy, the git proxy, the LLM gateway) plus the stages in `agents.verify.stageEgress`; the target's host is not added for it, so a target outside the cluster goes in the project's `egress.allow`.

## Feature flags (optional, per project)

Use flags instead of release branches. Release branches mean cherry-picks, back-merges and two lines of code to keep consistent, which agents handle badly, and they break "main is the truth, a release is a SHA". Flags separate deploying from releasing: `main` is always deployable and choosing what users see is switching a flag. A test pool of users is a targeting rule. **Enable flags when a project starts**; retrofitting leaves every earlier issue unflagged.

Web services benefit most; a desktop app or plugin may skip flags and use channel promotion (beta > stable).

Stack:

- **OpenFeature** SDKs (Go, JS, React) so code never depends on one vendor.
- **flagd** as the provider (self-hosted OpenFeature reference implementation). Flag definitions are **files in the GitOps repo**, so flag changes go through Flux, are reviewed and can be reverted. Agents can propose rollouts (e.g. "enable X for beta group") as commits. Unleash or GrowthBook can replace flagd behind the same interface if a UI with targeting/analytics is needed.

Effect on the factory when enabled for a project:

- **Spec template** has a flag field (name for features, none for bug fixes): a `Flag: <key>` line in the issue, or the refiner's `flag`. The coder role wraps code in it; the reviewer checks it. A story or task without one is not started, unless it is labelled `no-flag` (D159).
- **Both flag states in e2e** (D162): the e2e test writer writes tests for both states; a stage with `flags` verifies a release that ships flags with them off, then on (FR-TA-4).
- **Rollout stage** with the `flagd` driver: internal users > test pool > percentage > 100%, each step a gate (usually human). A project that has the stage must have `flags.enabled: true` (D161).
- **Flag rollout (D161).** A release's progressive stage publishes its flags `off` and starts a `FlagRollout` workflow per flag (`flag/<project key prefix>/<flag key>`), which is a Run of the flag. It takes the flag through the stage's steps, in order:
  - a step whose `gate` is not `none` opens a **human gate** in the approvals inbox, "Roll flag X out to <who>", with the issue and release the flag is for, who sees it now and who will after; it waits at most 72 hours;
  - approved (or no gate), the control plane **promotes** the flag through the driver (a commit to the flag file), waits until the stage's flagd **serves** it, and records the flag's new state; at full it records when, which starts the cleanup clock (D154);
  - a rejection, no decision in time or a cancel **holds** the flag where it is, with the reason; a promotion the stage does not serve is rolled back and holds it too. A member **resumes** it from the project's Flags page (`POST /api/projects/{project}/flags/{key}/rollout`), at the step after where the flag stands, so a rejected or failed step is asked again.
  - The release workflow does not wait for any of it: a flag chooses who sees what is already deployed, and a flag may take days to reach everyone.
  - **Advice (D212).** When the project has the release agent on (`release: {agent: true}` at the commit of the release that introduced the flag), each human gate also starts a *rollout advice* session of the `release-agent` role as the gate opens, beside the wait for the decision. The agent reads `flag_rollout_status`, `stage_status` and `release_status` and calls `propose_rollout_step` once with `advance` or `hold` and a reason citing what it read; the inbox shows it on the gate (D211). It never decides or blocks: a person who decides first cancels the session (its pod is deleted and its step ends as canceled), a session that ends first leaves the gate waiting, and a session that fails, runs out of budget or cannot be planned is recorded and ignored. A step with no gate has no session. The session is a step of the release's run named `advice-<flag>-<step>`, counted in the release's agent budget.
- **Automatic flag cleanup**: when a flag stays at 100% for N days, the system opens a "remove flag X" issue for the agents (D154: N defaults to 14, a per-project release setting). Without this, flag debt accumulates quickly when agents write the code. The issue is labelled `flag-cleanup` (and `no-flag`), waits for someone to start it (D62), and runs the built-in `flag-cleanup` workflow, which is `feature` with the `flag-cleanup` role as its coder (D163).
