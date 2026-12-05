# 03 - Workflows, roles and gates

## Generic interpreter

One Temporal workflow, `Interpret`, executes a declarative workflow definition authored by the engineer. There is no hardcoded workflow per factory flavor.

Requirements:

- **FR-WF-1** The definition is snapshotted into the workflow input at start. Edits to YAML affect only new runs. This avoids Temporal determinism and versioning problems.
- **FR-WF-2** Every step is an Activity. Agent steps launch a pod and heartbeat while it runs; cancellation aborts the pod.
- **FR-WF-3** Human gates are Temporal Signals with a configurable timeout and an escalation policy.
- **FR-WF-4** Loops are bounded (`maxLoops`); exceeding the bound escalates (default: human gate).
- **FR-WF-5** Definitions are validated when saved (see "Validation").
- **FR-WF-6** Changes to interpreter code use Temporal versioning and ship with replay tests against recorded histories.
- **FR-WF-7** Every step transition emits an Event and updates `StepRun`.

## Definition schema

```yaml
name: default-build
version: 1
steps:
  - parallel:
      - id: implement
        agent: { role: coder, harness: claude-code, model: anthropic/opus }
      - id: e2e-tests
        agent: { role: e2e-test-writer, harness: opencode, model: anthropic/sonnet }
        inputs: [spec, acceptance_criteria]     # deliberately NOT the coder's diff
  - id: checks
    gate:
      type: command
      run: ["mise run lint", "mise run test"]
      policy: blocking
      onFail: { goto: implement, maxLoops: 3 }
  - id: review
    parallel:
      - agent: { role: security-reviewer, harness: opencode, model: openai/gpt-x }
      - agent: { role: code-reviewer,     harness: pi,       model: anthropic/sonnet }
    gate:
      type: agent-verdict
      require: all
      policy: blocking
      onFail: { goto: implement, maxLoops: 2 }
  - id: enqueue
    action: merge-queue.enqueue
```

Notes versus the earliest sketch: `implement` and `e2e-tests` are in a `parallel` group because the e2e test agent runs in parallel with the coder (D9). Since D122 the writers of such a group run at the same time: the first works on the issue's branch, each other one on `<issue branch>--<step id>` from the base branch, merged into the issue's branch once all succeeded. A group with more than one writer has no reviewers and no gate; reviewer groups still run one after another (D42). Model names above are placeholders; real refs are resolved against provider profiles.

### Where definitions come from (D39)

The platform ships built-in definitions, embedded from `workflows/` (`default-build` is the default). A project selects one with `workflow: <name>` in `.factory/config.yaml`, or one per issue type with `workflows: {bug: <name>}` (D94), or adds its own as `.factory/workflows/<name>.yaml`. The definition is read from the base branch head when a run starts, validated, and snapshotted into the workflow input (FR-WF-1); definitions in the repo are protected paths. The built-in `default-build` has no `e2e-tests` branch: a project opts into the e2e test writer with the built-in `build-e2e` (D122), which runs it next to the coder, keeps its tests (`preserve`) and runs `mise run e2e:local` as a gate, and, once the change request is open, checks it in a preview when the project declares a preview stage (D126). `default-build` has one Claude Code reviewer (M4); since M6 it ends with `change-request.open` and `merge-queue.enqueue` (D88), and since M7.1 (version 2) it checks the change request in a preview between them when the project declares a preview stage, as `build-e2e` does (D132). Issues labelled `flag-cleanup` run the built-in `flag-cleanup` instead of the project's workflow (D163). Issues of type `bug` run the built-in `bug-fix` instead unless their project names another (D96): investigate, a person's decision when no test can show the bug, a reproducing test that must fail, the fix (which must keep that test), checks, a review of the root cause and the test, and the merge queue.

Parsing fills in every default, so the snapshot is explicit: all inputs; `policy: blocking`; `onFail: fail` for blocking gates; `run: ["mise run lint", "mise run test"]` for command gates; `require: all`; human gates `timeout: 72h, onTimeout: fail`. An agent step's harness and budget are filled when the roles are resolved: the step's own, else its role's `default_harness` and `default_budget_usd`, else `claude-code` and the deployment's budget (D169).

### Editing in the web UI (D169)

A member changes a project's workflows and roles on its Workflows page (`/projects/{project}/workflows`): the built-ins and the repo's `.factory/` files side by side, a step graph next to the YAML, a role's harness, model and budget as form fields. Every edit is validated with the checks a run's snapshot makes (parse, `ResolveRoles`, `CheckSupported`, `CheckModels`), laid over the base branch head. Saving writes the changed files as one commit on a new branch and opens a change request, written by the control plane with the repository's connection, and creates a native issue labelled `config-change` that carries it: the built-in `config-change` workflow (`adopt`, `checks`, `open-change-request`, `merge`) runs the project's command gates on the branch, asks a person to approve it as a change to `.factory/**` (invariant 6) and has the merge queue merge it. Issues started after the merge use the new files; a run in flight keeps its snapshot. Editing a built-in writes the repo's own file of that name, which replaces it. A viewer cannot edit; the issue's Activity names the person.

### Step kinds

| Kind | Fields | Behavior |
|---|---|---|
| agent | `id, agent{role, harness, model}, inputs?, timeout?, budgetUSD?, when?` | Launch pod, run role via the harness, push result to the issue's `agent/*` branch. A role returning `bug-findings` reads without pushing; its findings reach later steps (input `findings`) and the change request, and `when: {step, field, equals}` on a later agent step or gate makes it run only if they say so (D94). |
| gate | `id, gate{type, ...}` | See below. |
| parallel | list of agent steps, optional trailing `gate`; `id` required when gated | Run branches concurrently; gate evaluates after all finish. A branch without an `id` is named after its role. |
| action | `id, action: <name>` | Built-in control plane action. M3 implements `change-request.open`, M6 `merge-queue.enqueue` (last step, after `change-request.open`, D88; takes `onFail: fail | {goto, maxLoops}` for what the queue sends back, D89); `config-change.adopt` (M14, D169) takes the branch the control plane wrote for the run as the work its later steps check, and is the first step of the built-in `config-change` only; `release.create` (M7) and `issue.comment` are rejected until they exist. |

- `role` is a role name, optionally pinned as `name@version`.
- `model` is a model ref `<provider>/<model id>` (the id may contain slashes, as OpenRouter's `openrouter/openai/gpt-5.6-terra`); empty means the role's default model, then the platform's. A harness may use a provider only if it speaks the API that provider serves (D48): Claude Code reaches the `anthropic` provider only; opencode and pi reach every provider.
- `inputs` are `spec`, `acceptance_criteria`, `diff` and `feedback` (the findings of the gate that looped back). Until the native issue store (M5) separates them, `spec` and `acceptance_criteria` both come from the issue body. Every agent step, whatever its inputs, also gets the issue's answered ask-human questions (D56).
- A `goto` to a branch of an earlier parallel group re-runs only that branch, then continues with the step after the group.

### Gates

One concept, five types a definition declares (the merge queue also records `provider-checks`, D90):

| Type | Evaluation | Notes |
|---|---|---|
| `command` | Run commands in a **fresh pod** from the pushed commit with the project's toolchain image. Pass = all exit 0, as recorded by the kubelet per command (D33); with `expect: fail`, pass = a command ran and failed (D95). | Deterministic gates always run before LLM gates. Agent-reported results are never accepted. A gate that expects failure shows a bug before its fix; the merge queue never re-runs it. In `bug-fix` (2, D244) it selects the suites tagged `test`; when the change touches none of their paths nothing ran, which fails the gate (the reproducing test must sit where a suite covers it) and sends the run back to the reproducer. Across several repositories a command gate runs in every changed repository, unless it says `repos: primary`: then in the primary alone, for a gate that is the project's own such as its e2e suite, skipped when only other repositories changed, and in the primary's merge queue only (D184). |
| `agent-verdict` | A reviewer agent returns JSON validated against a schema (`verdict: pass|fail`, `findings[]` with severity, file, line, message). | `require: all|any|majority` for multiple reviewers. Only on a parallel group (its branches are the reviewers), and only after a `command` gate. |
| `human` | UI/CLI approval via Signal. | `timeout`, `onTimeout: fail|extend` (`escalate` needs a notification channel; not yet). Always blocking; a rejection fails the run; `sendBack: {goto, maxLoops}` adds request changes, which loops back with the comment (D95). Used for protected paths and production; spec approval is part of the issue lifecycle instead (D64). |
| `preserve` | `step: <earlier agent step>`: what that step's last execution wrote must still be there at the current head, compared on the provider (D95): each block of lines it added, in order and together; the files it added or changed may not be removed or renamed, and one with no diff (binary or too large) may not change at all (D97). | Keeps a reproducing test through the fix, while the fix may still edit other parts of the test's file. |
| `preview` | After `change-request.open`: wait for the head's provider checks (D90, recorded as the step `<id>-ci`), deploy the head to the project's preview stage, wait until it runs it, run the stage's `verify` against it, then remove it (D126). Pass = the suite passed. | Skipped when the project declares no preview stage. CI failures and failing tests go back as feedback; an inconclusive check (the preview never ran, the suite could not judge) escalates instead. Waits up to 30 minutes for a free preview slot. |

Every gate has:

- `policy: blocking | advisory`: advisory results are recorded and shown but do not stop the run, so advisory gates have no `onFail`.
- `onFail`: `{ goto: <step-id>, maxLoops: N }`, `fail`, or `escalate` (route to a human gate). `goto` targets an earlier agent step, parallel group or branch, never the gate's own group; `maxLoops` is 1 to 10.

### Test suites (M20, D215, D242)

A project names its test suites under `checks` in `.factory/config.yaml`; a command gate selects them instead of listing commands.

```yaml
checks:
  backend:unit:
    run: go test ./...             # a command or a list, run in order
    paths: ["**/*.go", go.mod, go.sum, "db/**"]   # globs from the repo root; omitted: always
    repos: [misarescu/Goodreads-Clone]            # default: the primary
    services: [postgres]           # from `services`; omitted: all of them; []: none
    phases: [run, queue]           # default [run, queue]; []: only when named
    tags: [test, backend]          # labels gates select by
    timeout: 20m                   # 10s to 2h; omitted: the gate's
    results: junit.xml             # JUnit path, read when a stage verifies with the suite
```

- **Names** match `^[a-z0-9][a-z0-9:._-]{0,62}$`; at most 50 suites. `config.Project.Suites()` is the effective list sorted by name: `checks`, or, when there are none, the implicit `lint` and `test` (`mise run lint`, `mise run test`); plus the suite `e2e` (the `e2e` section's command and results, run by no phase) unless `checks.e2e` exists.
- **Gate selection.** `gate: {type: command, suites: {phase: run}}`, `{tags: [test]}` or `{names: [a, b]}`: exactly one, exclusive with `run`, command gates only. A phase picks the suites that run in `run` (a run's gates) or `queue` (the merge queue's re-check); tags pick any suite carrying one of them, whatever its phases; names pick in the order given. A gate that names a suite the project lacks, or selects none, fails when the run starts and in the editor's validation.
- **Path filter.** A suite with `paths` runs only when a change touches a matching path (`config.MatchPaths`); one that cannot list the change completely runs. The interpreter selects the suites, then the activity `FilterSuites` lists the change from the run's base to the pushed head in each repository (`Provider.Compare`) and skips the suites it does not call for; a provider error also runs everything (D243).
- **Running them (D243).** One gate pod per repository with something to run, one container per command in suite order, each recorded with its suite. A suite runs in its `repos` (the primary by default) when the gate checks that repository; its pod gets the union of the selected suites' `services` and a deadline of their `timeout`s summed (or the gate's when one sets none). Suites the filter skipped are recorded `skipped`; a gate that skipped every suite passes. The verdict is unchanged: any command that does not exit 0 fails the gate.
- **Results (D243).** `CommandGateDetails.suites` lists each suite with `passed`, `failed`, `skipped` (paths not touched) or `not-run` (the gate could not run it) and a reason; the run page shows them and the coder's feedback names the failing suite.
- **Commit statuses (D243).** Each suite also sets `frankie/<suite>` on the gate's commit in each repository (pending when the pod starts, then success, failure, `skipped: no matching paths` as success, or `not run` as failure), linking to the run, so branch protection can require a suite by name. Best effort: a provider without commit statuses, or an error, never fails the gate. The merge queue's wait for the repository's CI ignores every `frankie/` status.
- **Merge queue (D244).** At enqueue a gate that selects suites hands the queue the suites in the `queue` phase (all of them when it selects by phase, so a suite with `phases: [queue]` runs only there; those of its tag or name selection that are in the phase otherwise), each with the head the run's gate passed it at (`CheckedSHA`; empty when the run skipped it for its paths). When the queue's update changed the branch, and for a revert, it runs every one on the new commit; otherwise it runs those the run did not pass at that head, and nothing when none is left. Path filters never apply in the queue. Each runs as a gate with a result and a `frankie/<suite>` status per suite. A batch's candidates are new code, so they run all.
- **Stage verification (D244).** `verify: e2e-suite` is the suite `e2e`; `verify: {suite: <name>}` runs any suite against the stage's URL: its commands in order, with its results path, timeout and services (spec 06).
- **Snapshot.** The effective suites are read from the base branch when a run starts and snapshotted into the workflow input (`Snapshot.Suites`, invariant 4). A snapshot taken before suites existed has none, and its gates run the commands they listed. `default-build`, `build-e2e`, `config-change` and `flag-cleanup` check with `suites: {phase: run}` since D243 and `bug-fix` (2) too since D244; the merge queue's re-check and stage verification select suites as above.

### Built-in protections

Regardless of the definition, the interpreter forces a human gate when a change touches **protected paths** or removes/skips tests (see `05-sandbox-and-toolchains.md`). A workflow author cannot disable this. The gate comes after the definition's last step, so after `change-request.open` (D44), or, in a definition that enqueues, right before `merge-queue.enqueue`, so a protected change is approved before it can merge (D88). A project can also require a person to approve every change before it merges (`mergeApproval: required`, or the `needs-merge-approval` label): the run then opens a `merge-approval` gate there instead. Both gates before a merge take approve, request changes (back to the coder with the comment, through the enqueue step's `onFail`) and reject (closes the change request with the comment) (D92).

### Validation (at save time)

Structural checks are in `internal/config` (`ParseWorkflow`); the cross-checks against roles and the repo arrive with them.

- All `goto` targets exist and are earlier steps; each loop has `maxLoops`.
- Step IDs are unique (branches included); each step is exactly one kind; gate fields match the gate type.
- Harnesses and actions exist and are implemented.
- Roles exist, a pinned version matches, a role's default model suits the step's harness (its own, else the role's `default_harness`, D169), the harness provides every tool the role allows (pi has no `web-fetch`, D50), and verdict roles sit exactly in `agent-verdict` groups (`config.ResolveRoles`).
- Harness/model compatibility (D48): the provider of each model ref is known and serves an API the step's harness speaks (Claude Code: Anthropic; opencode and pi: Anthropic and OpenAI-compatible; Codex: OpenAI-compatible; Antigravity: Gemini). When a run starts, every agent step's effective model (the step's, else the role's default, else the platform's) must also be served by one of the deployment's provider profiles (`config.CheckModels`); otherwise the run fails with the reason.
- Referenced release driver capabilities (rollback, progressive) are supported by the chosen driver.
- A `preview` gate is a step of its own (not a parallel group's gate) after a `change-request.open` action (D126). When a run starts, the project's stages are checked against their drivers if its workflow has a preview gate, and the preview stage, if any, is snapshotted with the run; only a preview stage's `url` may name `{changeRequest}`. Change requests no run opened get the same check as the `PreviewCheck` workflow, which runs the gate's Activities through the same code and sets the commit status `frankie/preview`; the project's `previewChecks` (`auto`, the default, `human` or `off`) says whether it starts by itself, waits for a person, or does not run (D158).
- Gate commands reference tasks that exist in the repo's `mise.toml` (warning, not error, if the repo is not yet cloned).

## Roles

A role is a versioned file in `roles/` (or the project repo's `.factory/roles/`):

```yaml
name: code-reviewer
version: 3
system_prompt_file: prompts/code-reviewer.md
skills: [go-review, helm-review]              # not available yet
allowed_tools: [read, grep, glob, bash:readonly]
mcp_servers: []                                # not available yet
default_model: anthropic/claude-sonnet-5-5
default_harness: claude-code                    # optional; a step that names none runs on it (D169)
default_budget_usd: 5                           # optional; a step that sets no budgetUSD (D169)
open_issue: false                               # optional; true offers a step the open-issue tool (D177)
factory_driver: false                          # optional; true offers the factory-driver server, for the release agent (D211)
output_contract:
  schema: review-verdict                       # required for agent-verdict roles
```

Roles are parsed by `internal/config` (`ParseRole`); the built-ins are embedded from `roles/` (D40). Paths in a role file are relative to its directory and may not leave it. The system prompt is read when the role is loaded and the resolved role (prompt text included) is snapshotted into the run's input with the workflow, so a running workflow never sees a later prompt. A pinned ref (`code-reviewer@3`) must match the role's `version`; an unpinned one takes the current version, recorded in the snapshot.

- `allowed_tools` uses harness-neutral names: `read`, `grep`, `glob`, `edit`, `write`, `bash`, `bash:readonly`, `web-fetch`. Empty means the harness's defaults.
- `output_contract.schema` names a contract the platform knows, not a file: the gate must understand the result, so a repo cannot define its own. The only one is `review-verdict` (`domain.ReviewVerdict`, JSON Schema in `roles/schemas/review-verdict.json`): `{verdict: pass|fail, summary?, findings: [{severity: blocker|major|minor|info, file?, line?, message}]}`, at most 100 findings, and a passing verdict carries no blocker. The platform appends the contract's instructions and schema to the role's system prompt.
- `open_issue: true` offers a step of the role the open-issue tool (D177, docs/spec/04): the agent opens a follow-up issue, written at once as a draft labelled `agent-proposed`. It is the role's choice, validated at save time like the other fields; a role returning a refined spec cannot set it. The built-in `coder` and `code-reviewer` set it; `refiner`, the bug roles, `e2e-test-writer`, `release-agent` and `flag-cleanup` do not. A run recorded before it never offers the tool (`workflow.GetVersion("open-issue")`).
- `factory_driver: true` offers a session of the role the `factory-driver` MCP server (D211, docs/spec/04, docs/spec/06): tools that read a release's stages and a flag's rollout and propose a rollout step, recorded as advice on the gate. Only the release agent's sessions offer it, which the built-in `release-agent` role sets; a workflow step of a role with it is not offered the server.
- `verify: true` offers a session of the role the `verify` MCP server (D246, docs/spec/06, Verify runs): tools to save evidence and to list the open findings of the target under test. Only a Verify run's session offers it, which the built-in `verifier` role sets; a workflow step of a role with it is not offered the server. The `verify-report` output contract (`domain.VerifyReport`, `roles/schemas/verify-report.json`) belongs to the verifier alone: a workflow naming a role that returns it is rejected, as for `refined-spec` and `issue-breakdown`.
- A role returning a verdict runs only as a branch of a parallel group judged by an `agent-verdict` gate, and such a group's branches all return verdicts.

M3 ships `coder` and `code-reviewer`. M5 ships `refiner` (D65): read-only like a reviewer, it returns the `refined-spec` contract (`domain.RefinedSpec`, `roles/schemas/refined-spec.json`): `{spec, acceptance_criteria: [1..30], file_hints?, summary?}`. Only refinement runs it; a workflow definition naming it is rejected, and refinement rejects a role without that contract. Refinement is the `Refine` workflow (D66): it runs the snapshotted `refine@1` agent step with the same machinery as `Interpret`'s agent steps (read-only session, steer, abort, ask-human, transcript, budget), then records the result for approval. A refinement that fails before its agent starts (image build, pod) is started again rather than held, up to three in a row (D79). Its prompt carries the issue's dependencies (D69): its own and its ancestors', each with its status, change requests (URL, branch, status) and spec, as they stood when the refinement started, so the refiner writes the spec against what they deliver and reads an unmerged one's branch instead of calling the issue blocked.

M15 ships `planner` (D178), read-only like the refiner: it returns the `issue-breakdown` contract (`domain.IssueBreakdown`, `roles/schemas/issue-breakdown.json`): `{summary?, items: [1..60]}` with each item `{id, type: story|task|bug, title, body, parent?, blocked_by?, flag?}`, where `id` is the planner's temporary name and `parent` and `blocked_by` name other items. Only planning runs it. Planning is the `Plan` workflow, a one-step `plan@1` like `Refine` with workflow ID `plan-<key>`, started by a person on an epic (`POST /api/issues/{key}/plan`, or `POST /api/projects/{project}/ideas`, which writes an epic first); it leaves the epic's status as it is and records the breakdown on it (`issues.plan_proposal`) for the approvals inbox, where a person edits it and approves it (the items are written to the git host through `issuewrite.Writer`, parents and blockers first) or sends it back with feedback (the planner runs again with it). Its prompt carries the epic's existing issues and, after a rejection, the feedback and the breakdown it replaces. The same role and workflow also split a story across the project's repositories (D198): the task then names the repositories, and the `issue-breakdown` result carries on each item a `repository` and a `contract` and, beside `items`, `edges: [{from, to, mode: together|released}]`; the proposal is `kind: split` on the story and its approval writes one sub-issue per repository with its `Repo:` line and the edges with their modes.

Initial roles: `refiner`, `coder` (Go, React variants), `e2e-test-writer`, `code-reviewer`, `security-reviewer`, `helm-reviewer`, `release-agent`, `flag-cleanup`. The `flag-cleanup` role is bound to the built-in `flag-cleanup` workflow, which is `default-build` with that role as the coder; an issue labelled `flag-cleanup` runs it instead of the project's workflow (D163). Each role's prompt tells it about the repo's `CLAUDE.md`/`AGENTS.md`, ADRs and coding standards, which live in the repo and are read every run. Agents may propose changes to those documents through a normal change request.

## Run-level semantics

- **Scheduling.** "Start" on one issue creates a Run. "Start many" asks the scheduler to run all ready issues respecting the DAG and concurrency limits (`maxConcurrentIssues`). Independent issues run in parallel. Implemented (D62): `POST /api/issues/start` with issue keys records a start request on each (a request on a parent covers everything under it, including children synced later); every 5 s the scheduler starts each requested leaf that is `ready`, not busy, and whose own and inherited dependencies are done (a leaf when `merged` or `released`, a parent when all its non-canceled children are), by priority and then number, while fewer than `maxConcurrentIssues` issues hold an active run (a run waiting on a human gate holds its slot). The reply shows what starts and what waits, with why. `POST /api/issues/{key}/retry` re-arms a failed issue and requests it. `POST /api/issues/stop` stops running issues (D226): their runs are canceled, they go back to `ready` and the scheduler leaves them until they are started again. Intake only syncs; it starts nothing.
- **Overlap warning.** Before launching parallel issues, the scheduler compares `file_hints` and recent diffs by package; likely overlap produces a UI warning (and optionally serialization). Implemented (D63) as a warning: an issue's paths are its `file_hints` (paths its text names in backticks, until refinement sets them) and `changed_paths` (the files its latest change touched, recorded when the guard diffs it); two issues overlap when a directory of one equals or contains a directory of the other. Issues about to start are compared with the in-flight issues of their project (running, awaiting a person, queued) and with each other. The start reply and the issue page list the overlaps and the scheduler logs them; nothing is serialized yet.
- **Budgets.** Per-step, per-issue and per-release token/cost budgets enforced at the LLM gateway. Exceeding a budget aborts the step and escalates. Implemented (D53): per step (`budgetUSD`, default `controlPlane.agent.budgetUSD`) and per issue (`budgets.issueUSD` in `.factory/config.yaml`, default `controlPlane.agent.issueBudgetUSD`), across all the issue's runs; each session's virtual key is capped at the lower of the step's budget and what is left of the issue's. A used-up budget fails the step, and so the run, naming the budget; escalating to a person who can grant more is not built yet. A release's agent sessions share a per-release budget (D129).
- **Loop counts** are recorded per issue. High loop counts usually indicate a weak spec and surface in metrics.
- **Concurrency of reviewers** is configurable; on the concrete profile reviewers run sequentially.

## Implementation

### IssueRun: the M1/M2 workflow

`internal/workflow.IssueRun` ran every issue the same way until `Interpret` took over (D41, D42); intake no longer starts it: `StartRun` (Run + `implement` StepRun, issue `ready -> running`), `EnsureToolchainImage`, `LaunchAgentPod` (Kata pod from `internal/sandbox`), `RunAgentSession` (mints the git proxy token and gateway virtual key, passes them to the runner over gRPC so they never enter the pod spec or the workflow history, persists every event, heartbeats the last stored `seq` so a retry resumes the stream), `DeleteAgentPod` (always, on a disconnected context), `RunCommandGate`, `OpenChangeRequest` (idempotent), `FinishRun` (issue `awaiting_human` on success, `failed` otherwise). Workflow ID `issue-<key>` with "use existing" on conflict, so intake polls never start a second concurrent run. `IssueRun` stays registered, with its replay fixtures, until its in-flight runs drain.

### Interpret (D41, D42, D43, D44)

`internal/workflow.Interpret` is a new workflow type rather than a changed `IssueRun`, so it needed no `workflow.GetVersion`. Its input is the issue plus a `snapshot.Snapshot`: the definition, the resolved roles (prompt text included), where the definition came from, and the base branch commit they were read at. The control plane's starter resolves the snapshot before starting the workflow (`internal/snapshot`), so the definition is in the workflow input itself (invariant 4). If the project's configuration is invalid, or selects something the interpreter cannot run yet (`workflow.CheckSupported`), the snapshot carries the error instead and the run fails with it, visibly, before any step. A failure to read the repo is retried on the next intake poll.

The interpreter walks the top-level steps in order:

- **Agent step**: `StartStep` creates a StepRun per execution (`attempt` counts executions of that step in the run). `EnsureToolchainImage`, `LaunchAgentPod`, `RunAgentSession` and `DeleteAgentPod` are IssueRun's Activities, given the step's role prompt, gateway model (the model ref without its provider), budget, timeout and inputs through `StartRunResult.Step`. `FinishStep` ends the StepRun. The step continues the issue's agent branch (D36). A coding step that pushes nothing fails ("agent session made no changes"), unless it ended on work an earlier run left on the branch: no other step of the run recorded that commit and it changes files over the base branch. A retried run then reviews and gates that work (D82). A step a failed gate sent back that pushes nothing disputes the failure instead (D128, below). While the session runs, the workflow relays people's steers and aborts for this StepRun to its runner (D52); an abort fails the run with who aborted it and why.
- **Command gate**: `RunGate` runs the definition's commands, with its timeout, from the last pushed commit, sharing `RunCommandGate`'s implementation. Its outcome carries `Feedback`: each failed command with the end of its output.
- **Parallel group**: the branches run one after another, in definition order, on every profile for now (D42). A branch whose role has an output contract is a **reviewer**: it runs on the last pushed commit with a read-only git token and a read-only workspace (the runner never commits or pushes it), the role's `allowed_tools`, and no feedback input; its final message is its result. Other branches are coding steps as above. A group's trailing command gate runs like a standalone one.
- **Agent-verdict gate**: `RunVerdictGate` parses each reviewer's final message against the `review-verdict` contract (a code fence or a sentence around the JSON object is tolerated), checks that each reviewer read the commit under review, combines the verdicts with `require`, and records one `gate_results` row whose details list every review (`domain.AgentVerdictDetails`). The feedback for a loop back is the failing reviews' findings, most severe first. A reviewer that returns no valid verdict makes the gate **inconclusive**: the run fails with the reason instead of sending the coder back, since the coder cannot fix the reviewer.
- **onFail**: a failed blocking gate fails the run, escalates, or with `goto` jumps back to the target step after `RecordLoop` stores the gate's loop count on the Run (`runs.loop_counts`). The next coding step that takes the `feedback` input gets the gate's feedback in its prompt. A `goto` to a branch runs only that branch of its group, then continues after the group. A gate that has used its `maxLoops` escalates (FR-WF-4; `workflow.GetVersion("escalate-exhausted-loops")`, runs from before failed there).
- **Human gate** (FR-WF-3): `StartStep`, then `OpenHumanGate` writes an `approvals` row (reason, the last pushed commit, the change request if one is open, expiry) and the run waits for the `human-gate-decision` signal or the timeout. A decision for any other gate is ignored. `CloseHumanGate` records the decision on the approval, a `human` gate result (pass only when approved) and the StepRun's end; the first decision stands. Rejected fails the run; on timeout `onTimeout: fail` fails it and `extend` waits another period (`ExtendHumanGate`). A run canceled while waiting closes the approval as rejected.
- **Protected changes** (invariant 6): once the definition's steps have passed, `DetectProtectedChanges` inspects the provider's diff from the snapshot's base commit to the last push against the snapshot's protected-path patterns (docs/spec/05). Any finding forces a `protected-changes` human gate (72 h, then fail), opened after any change request so the diff can be read there; the definition cannot turn it off. Behind `workflow.GetVersion("protected-changes")`.
- **Escalation**: `onFail: escalate`, or a used-up loop, opens a human gate named `<gate>-escalation` (72 h, then fail) explaining what failed. Approving accepts the change despite the failure and continues after the gate; rejecting fails the run.
- **Disputes** (D128; `workflow.GetVersion("disputed-changes")`): a coding step that a failed gate's `goto` sent back and that pushes nothing succeeds, disputing the failure; its final message says why. When it is the first writer of a group of writers (the coder in `build-e2e`), the group's other writers run again with the gate's feedback and the coder's report, and their fixes are merged as after the group's first run; the run then continues after the group, so every gate checks the result again. Their preserve range is then their whole side branch. When they too change nothing, or the step sent back is not a group's first writer, the gate escalates as above with every agent's report; approving continues after the gate on the commit it failed. A step sent back by the merge queue or a person's request for changes still fails when it pushes nothing.
- **Action**: `change-request.open` opens (or finds) the change request for the last pushed commit. `merge-queue.enqueue` moves the issue to `queued`, puts the change request on the repo's merge queue (D87) and waits for its outcome; merged ends the run with the issue `merged` (D88).
- `FinishRun` ends the Run and the issue, without a StepRunID.

**Across several repositories** (M15, D175; `workflow.GetVersion("multi-repo")`). A project with several repositories gives the run `IssueRunInput.Repos`, and the snapshot a `Members` entry per repository (base commit, protected paths, egress hosts). The interpreter then keeps, per repository in the declared order, the head of the issue's branch, its change request and its merge, and the steps above work on all of them: an agent step is one session in every repository (`EnsureReposStepImage` for the combined image, D164) and succeeds if it pushed to any; a command gate is one StepRun whose `RunGate` runs a pod in each changed repository, in that repository's own image, and records one result (only in the primary for a gate with `repos: primary`, D184); the protected-changes inspection judges each changed repository by its own patterns; `change-request.open` opens one change request per changed repository; `merge-queue.enqueue` puts them on their own repositories' queues as step `<id>/<dir>`: two or more are one change set (D179, `workflow.GetVersion("change-sets")`), handed to the project's coordinator, which has every member wait in its queue until all are green, then merges them in the declared order, and reverts the ones that merged when a later merge fails; one alone goes to its queue by itself, after the one before it merged; the issue is merged with the last change request. A red member sends the whole run back to the coder, as a single change request does (D89). The definition, the roles and every setting come from the primary.

**In the repository an issue names** (M15.1, D189, D195). An issue whose text has a `Repo: <owner/name>` line (a repository its project links) is a single-repository run in that repository, in a project of one repository or several: the scheduler gives it `IssueRunInput.Repo` and `BaseBranch` of that repository and no `Repos`, so the snapshot is that repository's own `.factory/` (its workflow, roles, gates, protected paths, egress hosts, dependencies and toolchain image, read as the run starts, invariant 4), the branch `agent/<key>/<slug>`, the change request and the merge queue `merge-queue/<repo>` are in it, and nothing is built across repositories. This needs no change to the interpreter, which already takes everything from `Repo`: the recorded history `interpret_sub_issue_repository` pins it. Project-level policy stays the primary's (D175): the snapshot takes merge approval (D92), the issue budget (D53), the merge method, the CI log limits, the preview stage and the end-to-end suite from the primary's `.factory/config.yaml` (`IssueRunInput.PrimaryRepo`, `snapshot.ResolveForRepository`), and Postgres holds per project whether flags are on and whether a spec needs approval (synced from the primary's, D64, D159); the issue's refinement runs in the primary where its text lives. An issue whose text names a repository its project does not link fails when the scheduler starts it, with the reason on the issue, rather than running in the primary. The issue's source issue stays in the primary's tracker (D172), so its change request names no `Closes #N` (that number is the primary's) and Frankie closes the source issue itself when the issue merged or was released (D71, D195). An issue with no `Repo:` line in a project of several repositories keeps the run across all of them above.

**Dependencies with a mode** (M15.1, D191, D199). The sub-issues of a split wait for each other through `issue_dependencies.mode`. `blocks` is D62's: the dependent starts once the other is merged. `together` never holds the start: the scheduler starts both, each as a single-repository run in its own repository, and the run's input names the group (`IssueRunInput.Joint`: the story, the members in merge order, the partners). A member's `merge-queue.enqueue` step then does not enqueue alone: it hands its change request to the project's `ChangeSets` coordinator (`SubmitJointPart`, behind `workflow.GetVersion("joint-change-set")`) and waits for the set's outcome under its own run, step and attempt. The coordinator forms the set when every member's part is in (spec 06, "Merge queue"). An outcome that blames another member, with nothing merged, makes the member hand its part over again (at most ten times); one that blames the member, or that reverted its merge, sends the run back to the coder like a conflict does (D89). `released` makes the dependent wait until the blocker is `released` (a succeeded release carried it, D110), or `merged` where its repository declares no stage so that no release deploys it (`issues.release_not_needed_at`, set when a release is prepared); the run's input then carries what each blocker came out as (`IssueRunInput.Released`: the repository, its version, its commit), and the coder's prompt tells it to move the repository's module, package or schema version to it. The scheduler and the start reply's plan read the same `domain.PlanSchedule`, so the wait reads "waits for X to be released".

Decisions come from the approvals inbox in the web UI (`/approvals`; it also lists the agents' ask-human questions, docs/spec/04 and D55), through the API: `GET /api/approvals` lists pending approvals, and `POST /api/gates/{step-run-id}/decision` with `{"decision": "approve" | "reject", "comment", "by"}` checks that the approval is pending and signals the run's workflow (202). The workflow is the only writer of approvals; the API only reads them. The endpoint accepts JSON only, so a cross-site form cannot post a decision, and like every write it needs the API token (D58); who decided is still what the client says (open question 7).

Replay fixtures are recorded from `Interpret` with stub Activities on a local Temporal dev server by `internal/workflow/record_test.go` (build tag `record`).

Workflow types live one per file in `internal/workflow`, sharing `TaskQueue` and Activity options from `workflow.go`. Their Activities are in `internal/workflow/activities`, one per file.
