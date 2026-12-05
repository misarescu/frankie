# 01 - Architecture

## Component overview

```
                  +-----------------------------------------------+
   Browser  ----> |  Web UI (React)  <->  Control plane API (Go)  |
                  +----------------------+------------------------+
                                         |
        +--------------------------------+---------------------------------+
        |                                |                                 |
   Postgres                        Temporal                          LLM gateway
 (domain state,                (durable workflows:                    (LiteLLM:
  events, metrics)              interpreter, merge queue)           virtual keys, budgets)
                                         |                                 ^
                              Activities launch pods                        |
                                         v                                 |
                  +-----------------------------------------------+        |
                  |  Agent pod (Kata runtime class, per step)      |--------+
                  |   runner (Go) <-gRPC-> harness (claude-code,   |
                  |   opencode, pi)   + toolchain from mise        |
                  +----------------------+------------------------+
                                         | git push agent/* only
                                         v
                                   Git provider (GitHub)

   Release drivers (in-process, gRPC contract; plugins later) <- executed only by control plane Activities
     flux, flux-preview, flagd, github-releases, gitlab-releases, (later: argocd, registries)
```

## Components

### Control plane (Go)
Single deployable with these internal modules:

- **api**: HTTP/JSON (and SSE/WebSocket for live streams) for the UI and CLI. Auth: Postgres-backed users, sessions (cookie + `Origin` check), SSO (Google, GitLab, GitHub), a deployment administrator flag, per-project roles that are permission sets (presets `admin`, `member`, `viewer`; a project is visible only to its members) and per-person API tokens (D144-D147, M10; D187, D188, D205, M15.2).
- **domain/store**: entities and Postgres repositories (see `02-domain-model.md`).
- **scheduler**: decides which ready issues start, honoring the DAG, concurrency limits, budgets and the "likely file overlap" warning.
- **workflow**: the Temporal workflow interpreter and Activities (see `03-workflows-and-gates.md`).
- **mergequeue**: one long-running Temporal workflow per repo (see `06-delivery.md`).
- **tracker**: the `Tracker` a project takes its issues from (D230): its primary repository's git host, Jira or Linear (`connectors/jira`, `connectors/linear`).
- **connectors**: `GitProvider`, `IssueSource` implementations (`github/`, `gitlab/`, `bitbucket/`) and the Postgres-backed `router/` that dispatches by repository (D149).
- **drivers**: the `ReleaseDriver` implementations the release workflow's Activities call. M7's `flux` and `flux-preview` run in-process; a host that loads out-of-process plugins over the same gRPC contract (hashicorp/go-plugin) comes with the first driver built outside this repository (D109).
- **events**: normalized event stream ingestion, persistence and fan-out.
- **images**: toolchain image hashing/building/registry lookup.
- **previewproxy**: the public reach of preview environments (M20.1, D263): a proxy on its own listener that serves `<key>.<domain>`, admits a signed-in person with `project.view` in the preview's project through a handshake with the API (`/api/previews/authorize`, forward-auth at `/api/previews/auth`) and reverse-proxies to the preview's upstream, never passing Frankie's session cookie or `Authorization` to it. Upstreams are limited to the administrator's `previews.upstreams` host patterns and are never dialed at a loopback, link-local, unspecified or multicast address; a request carrying the preview cookie is admitted only from the preview's own pages or as a top-level navigation; Frankie's responses forbid framing.
- **gitproxy**: git smart-HTTP proxy for agent pods (D21). Validates the per-step token, allows reads of the bound repo and ref updates only under `refs/heads/agent/<issue-key>/`, and forwards with the `GitProvider` credential.

### Runner (Go, runs inside every agent pod)
Small binary next to the harness. The control plane talks to it over one gRPC interface (`Start`, `Prompt`, `Steer`, `Abort`, `Events`). Details in `04-agents-harnesses-models.md`.

### Egress proxy (Go, separate deployment)
CONNECT-only forward proxy for agent pods with a hostname allowlist (D20). The only route from an agent pod to the internet; it never dials loopback, link-local or private addresses.

### Temporal
Runs the generic interpreter workflow and the per-repo merge queue workflow. Human gates are Signals with timeouts. Temporal's UI is kept for debugging.

### Postgres
Everything outside Temporal: issues, projects, workflow definitions (versioned), runs, step runs, gate results, change requests, merge queue entries, releases, deployments, flags, events, metrics. One instance serves the app, Temporal and LiteLLM (separate databases/schemas).

### LiteLLM gateway
All model traffic goes through it. Real API keys exist only here. Each run gets a short-lived virtual key with budget limits. Collects token/cost data regardless of harness.

### Delivery
FluxCD reconciles environments from a GitOps repo. Preview environments via Flux Operator ResourceSets keyed on change requests. Agents never touch the cluster.

## Boundaries (important for review)

| Boundary | Rule |
|---|---|
| Control plane <-> agent pod | gRPC to the runner; the pod reaches back only to the git proxy. Pod egress goes through the egress proxy (D20). |
| Agent pod <-> git | Clone + push through the control plane git proxy with a short-lived per-step token, limited to `agent/<issue-key>/*` (D21). Git history is the workspace handoff between steps. |
| Core <-> provider | Neutral interfaces; no GitHub/Flux types in `internal/domain`. |
| Workflow <-> world | All I/O in Activities. Workflow code is deterministic. |
| Agent <-> deployment | None directly. Optional MCP server exposes scoped driver tools: reversible/harmless calls (e.g. `Status`, publish to beta) allowed; irreversible ones (publish to stable) block on a human gate. |

## Repository layout (target)

```
cmd/
  controlplane/     main for API + workers
  runner/           in-pod runner
  factoryctl/       CLI (start issues, approve gates, tail runs)
  egress-proxy/     hostname-allowlisting CONNECT proxy for agent pods
  imagebuild/       frankie-imagebuild, in the runner base image: builds an image by appending a layer (D81)
  webhooks/         the internet-facing provider webhook receiver, shipped in the control plane image (D152, D155)
internal/
  api/              HTTP API for the UI and CLI: runs, transcript replay, live stream (SSE)
  domain/           entities, state machines (no provider types)
  store/            storetest/ (fresh test databases), schema.sql (desired state), migrations/ (goose format,
                    generated by Atlas), queries/ (sqlc input), db/ (sqlc output)
  scheduler/
  workflow/         Temporal workflow types, one per file (issue_run.go, interpret.go; later
                    merge_queue.go, release.go), replay fixtures in testdata/ (record_test.go records them)
    activities/     Temporal Activities, one per file (all workflow I/O)
  intake/           issue intake: polls the IssueSource, starts runs (D27)
  hints/            provider hints from the receiver to the polling loops (D155)
  webhooks/         the receiver: checks signatures, drops replays, records hints (D155)
  webhookreg/       per-connection webhook secrets and registering webhooks on the provider, for git connections and tracker connections (D155, D238)
  snapshot/         resolves a run's workflow definition and roles from the base branch (D41)
  configedit/       the workflow and role editor: effective view, validation through the snapshot, save as a change request (D169)
  mergequeue/
  previewenv/       keeps each change request's preview environment: creates, redeploys, queues and removes (D262)
  controlplane/     process wiring: store, git proxy, API (cmd/controlplane is just config)
  connectors/
    github/
    gitlab/
    bitbucket/
    router/
  secrets/          AES-256-GCM credential encryption for git connections (D148)
  drivers/          driver host + built-in drivers (flux, flux-preview, flagd)
  gateway/          LiteLLM admin client (virtual keys, budgets)
  events/
  images/           which image a step runs in; builds missing ones with a one-off Job (D30, D45, D81)
  imagebuild/       the layer and push steps of an image build (D81)
  gitproxy/         git smart-HTTP proxy for agent pods
  egress/           egress proxy policy and server
  config/           YAML schemas, validation
  runner/           in-pod runner: RunnerService server, event log, harness adapters (claudecode/), git workspace (workspace/)
  sandbox/          agent pod spec builder (Kata, no SA token, non-root, limits, proxy env)
proto/              frankie/runner/v1/runner.proto, frankie/driver/v1/driver.proto
gen/                generated protobuf/gRPC Go code (committed; public so external drivers can import it)
web/                React + Bun UI (shadcn/ui, Tailwind, TanStack Router and Query, D141), its own deployment; its Bun server serves the app on every path and proxies /api to the control plane
deploy/
  images/           Dockerfiles of platform images, built by CI and published to GHCR (D23)
  helm/frankie/     the platform chart; values.yaml + values-<profile>.yaml
  flux/clusters/    Flux manifests per cluster (bootstrap path)
  kata/             kata-deploy values for the cluster runtime (protected)
roles/              built-in roles, prompts and output contract schemas, embedded in the control plane (D40)
workflows/          built-in workflow definitions, embedded in the control plane (D39)
scripts/            helpers called by mise tasks
e2e/                cluster acceptance tests (build tag e2e)
docs/
mise.toml, mise.lock
atlas.hcl, buf.yaml, buf.gen.yaml, sqlc.yaml, .golangci.yml
```

## Cross-cutting concerns

- **Config validation at save time**: workflow definitions are validated for schema, step references, loop bounds, harness/model compatibility, and driver capabilities (e.g. a stage requiring rollback on a driver that cannot roll back is rejected).
- **Versioning**: roles, workflows and platform base image are versioned. A run records the exact versions used.
- **Idempotency**: every Activity is idempotent or carries an idempotency key; pods are labeled with run/step IDs so retries reuse or clean up.
- **Secrets**: Kubernetes Secrets managed through the GitOps repo (SOPS or external-secrets; open question). Never in Postgres plaintext.
