# 02 - Domain model

The platform keeps its **own issue store** even when Jira or GitHub Issues is the source, because ordering, dependencies and workflow state live here. External sources sync into it; a native board is just another source.

## Entities

```
GitConnection 1--* Repository *--* Project (project_repositories: ordered by position, one primary per project, the primary of at most one project, D148, D172, D190, D193)
TrackerConnection 0..* -- Project (tracker_connection_id + tracker_scope + tracker_filter: none means the primary repository's git host; a connection and scope belong to one project, D213, D231, D237)
TrackerOAuthApp 1--1 kind     (one registered OAuth app per tracker kind, D232)
Project 1--* Issue            (self-referential: parent_id, at any depth, D214)
Issue   *--* Issue            (depends_on: DAG)
Issue   1--* Run              (a retry/rerun creates a new Run)
Run     1--* StepRun          1--* AgentSession   (harness session, events)
StepRun 0..* GateResult
Issue   0..1 ChangeRequest    (neutral PR/MR)
Repo    1--1 MergeQueue       1--* MergeQueueEntry (one per ChangeRequest)
Project 1--* Release          (git SHA + set of Issues)
Release 1--* Deployment       (one per Stage)
Project 1--* Stage            (ordered; driver, verify, gate)
Project 1--* Flag             (only if feature flags enabled)
Project 1--* WorkflowDefinition (versioned)   Role (versioned)
```

### Project
`id, name, key_prefix, repos[], issue_source, git_provider, workflow_ref, stages[], features{flags: bool}, flag_cleanup_days, toolchain_ref, budgets, created_at`. Per-project config lives in `.factory/config.yaml` in the repo and is synced to the DB; the repo copy is authoritative. `key_prefix` (D22) is 2-10 lowercase letters or digits starting with a letter, unique, and immutable.

A repository can belong to several projects (D190, D193): the primary of at most one, whose issues and `.factory/` it carries, and a member of the others, each of which orders it for its own merges. Its queue is one. Whatever knows only a repository takes its project from an issue, a release or a change set, never from the repository.

### TrackerConnection (M19, D213, D237)
`id, name, kind (jira|linear), base_url (the Jira site; empty on Linear), auth_type (token|oauth), username (the Jira email), credential_ciphertext (API token or OAuth access token), refresh_token_ciphertext?, token_expires_at?, cloud_id, credential_hint, acts_as, needs_reauth, webhook_secret_ciphertext?, webhook_expires_at?, webhook_error, created_by`. Secrets are sealed with the credentials key like a git connection's (D148). An OAuth connection is created empty and filled when a person authorizes it (D232); a failed refresh sets `needs_reauth`. `tracker_oauth_apps (kind, client_id, client_secret_ciphertext)` holds the app an administrator registers once per kind, and `tracker_oauth_states` the pending authorizations (state, person, connection, 10 minutes). A project's `tracker_connection_id` (null: its primary repository's host, D213 (1)), `tracker_scope` (a Jira project or Linear team key) and `tracker_filter` (JQL or a Linear IssueFilter) say where its issues come from; the connection and scope are unique across projects.

### Issue
`id, project_id, number, key, parent_id?, type (issue|epic|story|task|bug), title, spec (markdown), acceptance_criteria[], flag_name?, repository_id?, depends_on[], status, priority/order, source_ref? (e.g. GitHub issue URL), file_hints[]? (for overlap warnings), created_by, labels`.

- `number` is allocated per project starting at 1; `key` is `<key_prefix>-<number>` (e.g. `frk-42`), globally unique (D22). Agent branches are `agent/<key>/<slug>`. In a project whose tracker has `OwnKeys` (Jira, Linear) the number is the tracker's (`FL-12` is number 12, key `fl-12`, D231): intake and the issue writer store it, the project's counter moves past it, and a key never changes once stored; every issue Frankie makes there (a config change saved from the editor included) is created on the tracker first and recorded by its ref (`issuewrite.Writer`), so Postgres allocates no number the tracker could hand out. The change request's body names the tracker's key (`Tracker issue: FL-12`) and never carries `Closes #n`, so a Jira or Linear integration links it without completing the issue (D233).
- `parent_id` (D57, D214, D234): any issue may sit under any other, at any depth, or be a root; the parent is in the same project and no cycle is allowed. `type` is `bug`, which runs `bug-fix` (D94), or a label: `epic`, `story` and `task` come from the tracker, are shown and enforce nothing, and `issue` is what Jira and Linear issues are (no badge). What an issue does follows its place in the tree: a **leaf** (no children) runs, a parent only groups its children (D62).
- `depends_on` (D57) is stored as `issue_dependencies` rows, between issues of the same project, each with a `mode` (D198): `blocks` (the dependent waits until the other is merged, D62), or `together` or `released` between the sub-issues of a split (D191, D199): `together` never holds the start, since the two merge as one change set across issues once both are green (D179), and `released` waits until the other is released (it is `released`, or `merged` where no release deploys its change). An issue waits for its own dependencies and for those of every ancestor; a parent is finished only once all its children are. A change after which an issue would wait for itself, through dependencies and the hierarchy together, is rejected.
- `flag_name` (D159) is the feature flag the change ships behind: the first `Flag: <key>` line of the issue's text, or the refiner's `flag`; empty for bug fixes. On a project with flags enabled, a leaf that is not a bug needs one unless it is labelled `no-flag`, or its start is refused (D234).
- `repository_id` (D189, D195) is the repository the change is made in: the project's linked repository that the issue's text names with a `Repo: <owner/name>` line (compared without regard to case), kept in step with the text where it is written (sync, an edit of the copy, writing an issue, approving a spec) and kept when the refiner rewrites it. Null is the project's primary, or every repository of the project for a project that has several (D175). Naming a repository the project does not link refuses the start and the approval of a spec that names it, and fails an issue whose text came to name it after the start was asked, and a repository that issues name cannot be deleted, nor unlinked while an issue of the project that has not ended names it.
- Acceptance criteria are first-class: the e2e test agent writes tests from them and tags each test with the issue key.

**Issue status**

```
draft -> refining -> ready -> running -> awaiting_human -> queued -> merged -> released
                                \-> done (a run that answered on the issue and changed nothing, D271)
                       \________________ failed / canceled (from any non-terminal state)
```

- Triage (D220, D270) is opt-in: a project sets `triage: auto | confirm` (synced into `projects.triage_mode`). Before a ready issue starts, a triage run picks its workflow from the selectable ones; the issue keeps `ready` and the decision (`issues.triage`: state, workflow, picked, reason, candidates) is its workflow. See docs/spec/03.
- Spec approval (D64) is opt-in: a project sets `specApproval: required` in `.factory/config.yaml` (synced into `projects.spec_approval`), and the labels `needs-spec-approval` / `no-spec-approval` override it per issue. Synced issues start as `draft` and follow the source's text while they are drafts. When someone asks to start one, the scheduler makes a draft that needs no approval `ready` itself; one that needs approval is refined first (D66): the refiner runs as a Run of the issue (`draft` -> `refining`), and its result waits on the issue (`spec_proposal`) in the inbox until a person approves it, which makes it the issue's spec, acceptance criteria and file hints (`refining` -> `ready`, `spec_approved_at`/`by`), or rejects it with feedback (`refining` -> `draft`, `spec_feedback`; the rejection holds the draft until its text changes or someone asks to start it again, and the next refinement gets the feedback). A refinement without a usable result returns the issue to `draft`, held the same way, unless it failed before its agent started (image build, pod): then the draft stays requested and is refined again, until three in a row have failed that way (D79).
- `refining`: optional refinement agent rewrites the ticket into acceptance criteria and asks questions. An issue becomes `ready` only after refinement/approval (spec approval is the first human gate; it happens before the workflow starts).
- `running`: a Run is active. `awaiting_human`: a `human` gate or ask-human tool is blocking. The issue moves there while a gate or question inside its run waits and back to `running` once answered (D91), and also when a run without a merge queue ends with a change request waiting to be merged.
- `queued`: in the repo merge queue. `merged`: on `main`, merged by the merge queue (D88) or by a person on the provider (D61). `released`: included in a Release that reached the final stage. `done` (D271): the run ended after an `issue.comment` action with no change request, as the `investigate` playbook does; it is finished and terminal like `merged` without a change, and counts as finished wherever `merged` does (a parent's completion, dependents, the closing of the tracker issue, the board's last lane, which labels it "Done"); it is in no release.

Allowed transitions (enforced in `internal/domain`; anything not listed is rejected):

| From | To |
|---|---|
| `draft` | `refining`, `ready` (approved without refinement) |
| `refining` | `ready`, `draft` (refined spec rejected, or refinement failed, D66) |
| `ready` | `running` |
| `running` | `awaiting_human`, `queued`, `ready` (a person stopped it, D226; or the run delegated the issue to sub-issues, D274), `done` (the run commented on the issue and opened no change request, D271) |
| `awaiting_human` | `running`, `merged` (a person merged the change request on the provider, D61), `ready` (a person stopped it, D226) |
| `queued` | `merged`, `running` (merge queue sends a conflict back to the coder) |
| `merged` | `released` |
| any state before `merged` | `failed`, `canceled` |
| `failed` | `ready` (re-arm for a new Run), `canceled` (a person gives up on it, D70) |
| `draft`, `ready` of a **parent** | `merged` (a person completes it, D70, or Frankie a parent it delegated: split across repositories or broken down by a planner, D203, D234, D273; not a generic transition: only `domain.CheckComplete` allows it) |

`merged` is not failed or canceled: the code is already on `main`; a bad release produces a new bug issue instead. `released`, `done` and `canceled` are terminal.

Closing (D70): parents do not run, so they stay `draft` (or `ready`) while their sub-issues work, and stay open by default because issues may be added later; the issue page shows their progress. A person **completes** a parent once every sub-issue is finished (`merged`, `released`, `done` or `canceled`) and at least one was not canceled: it moves to `merged`, which also counts it done for its dependents. Frankie itself completes, as `frankie`, a parent it split across repositories (its sub-issues are not bugs and are in one repository each, D198) once they are finished (D203, D234). It does the same for a parent whose sub-issues a planner's breakdown wrote (`issues.planned`, set when the plan's issue is recorded, D273): once every one that was not canceled is finished and at least one was not canceled, whatever the parent's type; a person's own sub-issue under it keeps the completing manual, as for any hierarchy built by hand (D70). A project that sets `planApproval: auto` in `.factory/config.yaml` (default `required`, synced into `projects.plan_approval`; YAML `true` is `required` and `false` is `auto`) has the planner's breakdown written at once as `agent:planner`, with no inbox step; the items it writes carry the `agent-proposed` label however the plan was approved. A started or finished issue keeps its parent whatever the source reports. A person **cancels** any unfinished issue with a reason: it and every unfinished issue under it move to `canceled`; finished ones keep their status. Canceling is refused while a run under the issue is in progress: end it first (abort its agent step or decide its gate). A person **stops** a running issue instead when it should run again later (D226): its run is canceled and ends `canceled`, the issue goes back to `ready` with `stopped_at`/`by`, and the scheduler leaves it until someone starts it or something above it again. The backlog's bulk actions on drafts (Mark ready, Merge duplicates, Archive) are D227. Both record `closed_at`, `closed_by` and (for a cancel) `close_reason`, with a `state_change` event per issue.

### Run / StepRun / AgentSession
Run and StepRun share one status machine: `pending -> running -> succeeded | failed | canceled`, plus `pending -> failed | canceled`. Entering `running` stamps `started_at`; a terminal status stamps `finished_at`. An issue has at most one active (`pending` or `running`) Run, enforced by a partial unique index.

An agent StepRun records its sessions' model usage (D53): `cost_usd` (the LLM gateway's spend for the session's virtual key), `input_tokens` and `output_tokens` (the harness's session totals); a retried session's attempts each add theirs. A Run's and an Issue's usage are the sums of their StepRuns'; an Issue's total cost adds the total cost of every Issue under it, canceled ones included (D142).

Every status change (Issue, Run, StepRun) is a compare-and-set on the expected current status and writes a `state_change` Event in the same transaction (FR-WF-7). Repeating a transition that already happened is a no-op success, so retried Activities stay idempotent.

- `Run`: `id, issue_id, workflow_snapshot (jsonb), workflow_version, temporal_workflow_id, status, loop_counts, cost, tokens, started_at, finished_at`. A Run belongs to exactly one issue, release (D129), preview check (D158) or flag (D161).
- `StepRun`: `id, run_id, step_id, attempt, kind (agent|gate|action|parallel), status, pod_name?, commit_sha?, started_at, finished_at`.
- `AgentSession`: `id, step_run_id, harness, model, role_version, event_log_ref, tokens_in/out, cost`.
- `GateResult`: `id, step_run_id, gate_type, policy (blocking|advisory), verdict (pass|fail|escalated), details jsonb`.

### ChangeRequest
`id, issue_id, repo_id, provider_ref, branch (agent/<issue-key>/...), head_sha, status, preview_env?`.

A change request also has `change_set_id?` and `revert_of?`, and its status can be `reverted` (D179). A run of an issue with version `revert@1` is a person's revert of its merged change request (D228).

### ChangeSet
`id, project_id, issue_id, run_id, story_id?, status (pending|admitted|ready|merging|merged|released|reverted|broken), reason?`. The change requests of one run in several repositories, which merge as one in the project's declared order, and are reverted when a later merge fails (D165, D179). A set across issues (D199) has `story_id`, the story whose `together` sub-issues' change requests it holds; its `issue_id` and `run_id` are the first member's. A revert change request is a change request with `revert_of` set, in the same set; a person's revert of a merged issue (D228) belongs to no set.

### MergeQueueEntry
`id, change_request_id, position, state (waiting|rebasing|testing|merging|returned|merged), reason?`.

### Release / Stage / Deployment
- `Release`: `id, project_id, repo, sha, commits[{repo, sha}], issue_ids[], created_at, finished_at, status (pending|in_progress|succeeded|failed|rolled_back), reason, bug_issue_ref?`. One per project, primary commit and member commits (D110, D180): `repo` and `sha` are the primary repository's commit, `commits` has one per repository of the project; `reason` says why it failed or was rolled back (D114); `bug_issue_ref` is the bug issue a failed verification opened (D115).
- `Stage`: `name, order, driver, driver_config, url?, verify?, gate?, rollback?` (stages are project configuration: `stages:` in `.factory/config.yaml`, D113).
- `Deployment`: `id, release_id, stage, driver, driver_state jsonb, status, reason, not_deployed[], started_at, finished_at`. One per release and stage, with the release's statuses; `not_deployed` names the repositories of the release's commits the stage's driver did not deploy (D180).

Implemented in the store (D110): a release contains the project's `merged` issues whose change request in its repo merged no later than the one that made its commit, in merge order (`change_requests.merge_sha`, `merged_at`); a commit no recorded merge made contains every merged issue. With several repositories the rule holds per repository against each repository's commit (D180). An issue is in every release made until one containing it succeeds, which moves it to `released`; a failed or rolled-back release leaves its issues `merged`, so the next release contains them again. Releases and deployments move `pending > in_progress > succeeded | failed | rolled_back` (also `pending > failed` and `failed > rolled_back`). A parent completed by a person (D70) has no change request and is in no release. Issues already `merged` when releases arrived were moved to `released` by a data migration (D111): they had been deployed by hand.

### Flag (optional)
`id, project_id, key, issue_id, release_id?, state (off|internal|test_pool|percentage|full), percentage, at_full_since?, held_reason, cleanup_issue_id?, cleanup_issue_ref, stage, created_at, updated_at`, unique `(project_id, key)` (D159). Definitions are files in the GitOps repo (flagd); this table is an index for UI and cleanup scheduling. `percentage` is 1 to 99 in the `percentage` state and 0 otherwise. A flag's rollout gates are runs with `flag_id` (D161). `cleanup_issue_ref` is the provider's reference to the cleanup issue from the moment it is opened, `cleanup_issue_id` the factory's issue once intake synced it (D163).

### Event
Append-only: `id, seq, run_id?, step_run_id?, session_id?, ts, type, payload jsonb`. `seq` is a database identity giving a strict total order; streaming and replay page by `seq` (UUIDv7 IDs generated by several processes are only roughly ordered). Types include assistant message, tool call, file diff, command output, token usage, gate result, state change, and, for the open-issue tool (D177), `open_issue` (the agent's request) and `issue_opened` (the issue the control plane wrote for it, or why it wrote none). For the factory-driver server (D211) a `factory_call` is the agent's call to one of its tools (`request_id`, `tool`, `arguments`).

## Connector interfaces (Go)

```go
type GitProvider interface {
    CloneURL(ctx context.Context, repo RepoRef) (url string, err error)
    // UpstreamCredential is used only by the control plane git proxy (D21); it never reaches a pod.
    UpstreamCredential(ctx context.Context, repo RepoRef) (Token, error)
    OpenChangeRequest(ctx context.Context, in OpenCR) (ChangeRequest, error)
    UpdateChangeRequest(ctx context.Context, id CRID, in UpdateCR) error
    // Merge merges only if the change request still points to in.HeadSHA (D85).
    Merge(ctx context.Context, id CRID, in MergeRequest) (mergeSHA string, err error)
    Close(ctx context.Context, id CRID, comment string) error
    CommitStatus(ctx context.Context, repo RepoRef, sha string) (CommitStatus, error)
}

type Tracker interface { // internal/tracker, one project's scope (D230)
    List(ctx context.Context, q Query) ([]ExternalIssue, error) // label, or JQL / Linear filter (D213 (5))
    Children(ctx context.Context, parent ExternalIssue) ([]ExternalIssue, error)
    BlockedBy(ctx context.Context, issue ExternalIssue) ([]ExternalIssue, error)
    Get(ctx context.Context, ref string) (ExternalIssue, error)
    UpdateStatus(ctx context.Context, ref string, status IssueStatus) error // start, completion, cancel (D233)
    Comment(ctx context.Context, ref string, body string) error
    CreateIssue(ctx context.Context, in NewExternalIssue) (ExternalIssue, error)
    // UpdateIssueBody writes the issue body (D153, D157). The save is conditional on the provider's updated_at; a changed issue is refused with *IssueChangedError carrying the newer issue.
    UpdateIssueBody(ctx context.Context, ref string, body string, ifUpdatedAt time.Time) (ExternalIssue, error)
}
```

Intake (D27, D152): the control plane polls `List` (with `since`). A webhook does not carry the issue in. The receiver records that a repository or object changed, and intake fetches the issue on its next poll, idempotent on `source_ref`, so a hint and a poll that see the same issue create it once. Polling stays on to reconcile a missed delivery. As built (D155), a hint wakes the intake loop for the one project whose repository changed, the merge watcher and the wait for a commit's CI (`AwaitProviderChecks`) before their poll interval; each still reads the state from the provider. A tracker connection's webhook works the same (D238): `POST /hooks/<tracker connection id>` is checked by the kind's decoder, its scopes become hints that wake intake for the projects whose tracker is that connection and scope, and `webhookreg` registers one webhook per scope with `webhooks.publicURL` set and refreshes the ones about to expire (Jira OAuth webhooks last 30 days); polling continues either way.

Write-back (D71, D233) is one outbox, `intake.Closer`, run every poll interval: the store lists up to 20 issues whose run started (`source_ref` set, status running, awaiting a human or queued, `source_started_at` null) and up to 20 whose source issue is still to close (`source_closed_at` null: a person completed or canceled it, it merged in a repository other than the primary's (D195), or, in a project that takes its issues from a tracker connection, it merged or was released at all). A start moves the issue to the tracker's in-progress status (`UpdateStatus(running)`, a no-op on a git host, where the issue is only marked) unless the tracker issue is closed or gone; a completion writes `UpdateStatus(merged)` with no comment (an issue `done` without a change is closed the same way, as completed, D271), and a person's close keeps D71's comment. A failed call is retried on the next pass. In the primary repository of a git host project the change request's `Closes #n` still closes the issue. A project names tracker statuses in `.factory/config.yaml` (`tracker: {statuses: {start, complete, cancel}}`, checked when the file is parsed); intake keeps them in `projects.tracker_statuses` and the resolver hands them to a tracker that implements `tracker.StatusNamer` (D233 (3)). Intake lists a tracker project with the intake label and the project's `tracker_filter`, and a project whose tracker fails does not stop the others.

Issues carry a start request (`start_requested_at`, `start_requested_by`, D62), which the scheduler reads; intake never starts issues. `file_hints[]` come from the paths the issue's text names in backticks while the text follows the source, and `changed_paths[]` are the files its latest change touched (D63). Since D60 intake syncs trees: the labeled issues with their open sub-issues and their open same-repo blockers, with parents and dependencies, applied atomically per project. The source is authoritative for the links of the issues it reports and for a draft's text; refined or started issues keep the factory's copy. Intake reads through the project's tracker (D230): `tracker.Resolver.ForProject` returns a `tracker.Tracker` bound to the project's scope, which for a git host project is its primary repository, and intake uses its `List`, `Children` and `BlockedBy` (`domain.ExternalIssue`); a relation outside the tracker's scope is not followed. A git host becomes a tracker through one adapter over the connector's issue methods (`internal/tracker/githost.go`), and every other caller of those methods (the writers, the closer, flag cleanup, release bug issues, the spec editor) goes through the same tracker. The first write-back (D71) uses `Get`, `UpdateStatus` and `Comment`: when a person completes or cancels an issue (D70), the control plane comments on its provider issue naming who closed it and why, and closes it as completed or not planned. The other direction (D176): a `draft` whose provider issue is closed or deleted is canceled ("closed on <provider>") after the sync that no longer reports it, without a write back; a draft whose issue is open but lost its label, and every issue past `draft`, is left as it is. D153 adds `UpdateIssueBody` for GitHub and GitLab (D157): a member's edit of a draft is written to the provider issue with the `updated_at` the page read, and intake then reads that body back. D174 adds writing new issues: `CreateIssue` takes a `domain.NewExternalIssue` with a type (written as a label), a parent and blockers (GitHub sub-issue and dependency calls; GitLab and Bitbucket refuse them with `ErrIssueRelationUnsupported`), and the control plane records the written issue at once by `source_ref` (`issuewrite.Writer`), so the sync that reads it back changes nothing. Frankie therefore writes issues, not only reads them: from the board and the issue page first (`POST /api/projects/{project}/issues`), to the primary repository's host. The planner is the second way (D178): an epic's breakdown into stories and tasks waits on the epic (`issues.plan_proposal`: `proposed`, `approving` or `rejected`, with the items and what is already written), its status unchanged, until a person approves it, which writes the items through the same writer, or sends it back with feedback.

The `flux` release driver (D117) reads and writes a GitOps file through the GitHub connector's `ReadFile`, `WriteFile` and `FileCommits` (`domain.RepoFile`, `domain.Commit`); a write names the blob it replaces, so a concurrent change is refused, not overwritten.

A release whose verification failed opens its bug issue with the GitHub connector's `CreateIssue` and the provider-neutral `domain.NewExternalIssue` (D115), the first issue the factory creates on a source.

The merge queue's provider calls (D85) are implemented by the GitHub connector as `MergeChangeRequest`, `CloseChangeRequest` and `CommitStatus`, with the provider-neutral `domain.MergeRequest` and `domain.CommitStatus`.

`ReleaseDriver` is specified in `06-delivery.md`.

## Postgres conventions

- UUIDv7 primary keys generated by the application, `created_at/updated_at` on all tables (append-only tables such as `events` have only `created_at`), soft-delete only where UI needs undelete.
- Migrations are forward-only and run by the control plane at startup behind an advisory lock. Atlas also writes a `-- +goose Down` section; it is never executed.
- Columns arrive with the milestone that needs them; `internal/store/schema.sql` is the current schema.
- Event tables partitioned by month once volume warrants; large payloads (full transcripts) go to object storage with a reference (concrete profile: a PVC directory).
