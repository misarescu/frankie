# 08 - Self-hosting (the factory builds itself)

Yes, and it is the strongest test of the design. The factory is a Go/React/Postgres/Helm repo, which matches its own toolchain and workflow model. But software that changes and deploys itself has failure modes an ordinary repo does not.

## Bootstrapping

Like bootstrapping a compiler: build the first version by hand (Claude Code locally, normal CI) up to roadmap milestone **M3** (one issue end to end, configurable workflows and gates). From then on the factory's own repo is one more project on its board and new features are specs handed to it. Before M3 it cannot do enough to be worth pointing at itself.

Onboarded in M3 (D46): the repo is project `misarescu/frankie` with key prefix `frk` (branches `agent/frk-<n>/...`, D22). Its `.factory/config.yaml` runs a Postgres sidecar on the port the store tests expect, and its issues run the built-in `default-build`. Its `.factory/protected-paths.yaml` adds Frankie's guardrails to the platform's defaults: all of `deploy/` (chart with NetworkPolicies, RBAC, Pod Security, the egress allowlist and LLM budgets; Flux; Kata; host configuration; platform images), the runner and its contract, the packages that enforce the sandbox and the gates (`internal/sandbox`, `egress`, `gitproxy`, `gateway`, `images`, `guard`, the default protected-paths list), the shipped workflows and roles, and the lint scripts. `TestFrankiesOwnConfigResolves` keeps both files valid. The command gate runs `mise run lint` and `mise run test`, which include the Temporal replay tests. Until FR-SH-1's two instances exist, the factory only opens change requests for its own repo and never deploys itself; the homelab is updated by hand.

## Main risk: breaking the thing that fixes things

If the factory ships a bad change to its own control plane, it can no longer run the workflow that would fix it. Rules:

- **FR-SH-1** **The factory never deploys over the instance doing the work.** Two instances: a stable `factory-prod` builds the next version; its staging target is a separate `factory-staging` instance, never itself.
- **FR-SH-2** **Promoting the factory itself always needs a human gate.** No auto-promotion for this repo, even where other projects allow it.
- **FR-SH-3** **Recovery does not depend on the factory.** Rollback is a revert commit in the GitOps repo, which Flux applies whether or not the factory runs. A break-glass path exists: the repo builds with plain CI and can be worked on with Claude Code locally. The factory is the normal path, not the only one.

## Gates specific to building the factory

- **Temporal replay tests** (most important). A change to workflow code that breaks determinism breaks in-flight workflows on deploy. A `command` gate replays recorded workflow histories against the new code with Temporal's replayer. The repo's agent docs state that workflow changes must use Temporal versioning (`GetVersion` or worker versioning); agents will not know this unaided and reviewers can miss it.
- **Guardrails are protected paths.** An agent working on the factory edits its own security boundaries. NetworkPolicies, RBAC, the Kata runtime class, the runner, gate definitions, gateway budgets and the protected-paths list always require a human gate.
- **The factory's e2e test is "can it build something?"** (M7.1) Each change request's preview deploys a complete factory, built from the change request, which builds a small service from scratch end to end. Unit tests cannot show the factory still works; building something does. See below.

## The factory's e2e run (M7.1)

Before a Frankie change request is enqueued, the `preview` gate (D126) checks it in a preview that is itself a factory (D131, D132):

1. CI publishes the head's images. The `flux-preview` driver adds the change request to the inputs of the `frankie-previews` ResourceSet in `misarescu/frankie-cd`, and Kapsule's Flux deploys the chart at the head's commit as release `frankie-pr-<n>`. That release has its own namespaces, control plane, Temporal, Postgres, LiteLLM, registry and sandboxes, sized for one issue, with ephemeral storage (its Verify evidence, D245, included: the filesystem object store is an `emptyDir`, gone with the preview).
2. The preview holds two credentials: a GitHub token for `misarescu/frankie-dummy` alone, and a budget-capped virtual key of the production gateway, which its own gateway uses as its provider. It holds no real provider key and nothing for Frankie's own repositories. Flux installs it with a service account bound only in the preview's own namespaces, never as cluster-admin (D138).
3. A setup Job from the GitOps repository resets the preview's base branch `e2e/pr-<n>` in frankie-dummy to the `seed` tag. It opens the fixed issue, "Build the todo service", with the label `e2e-pr-<n>`, and starts it. The preview's keys are `pr<n>dum-<m>`, so parallel previews share no branch, issue or merge queue.
4. Once the preview reports the head (`/api/version`), the verification pod runs Frankie's `mise run e2e:factory` against it. That command waits for the issue to merge into `e2e/pr-<n>`, through the preview's gates and merge queue, and reports each step as a test.
5. The preview is removed after the check, pass or fail. A failure goes back to the coder with the failing step; a preview that never ran escalates. An hourly CronJob removes what closed change requests left in frankie-dummy.

Since 2026-12-03 this check is off (D204): Frankie's `.factory/config.yaml` lists no preview stage, so its change requests go from the command gates and review to the merge queue. The steps below describe the check as built, for when the stage is restored.

The preview gate was first exercised on Frankie's own change requests on 2026-11-27. The preview Helm release installing as the namespaced ServiceAccount `frankie-preview` was checked live on 2026-11-27.

The preview is a second instance and never production (FR-SH-1). Frankie's only stage is this preview, so its releases deploy nothing, and production still moves only when a person merges a bump in `misarescu/frankie-cd` (FR-SH-2).

## Frankie's light preview (M20.1, D266)

A Frankie change request's preview is no longer a whole factory (D131): it is the UI with seed data, which a person opens through the preview proxy that already admitted them (D219 (5), D263). It is web, a control plane and a Postgres on an `emptyDir` in namespace `frankie-pr-<n>`, from the images CI pushed for the head, with no Temporal, agents, model gateway or builds. The control plane runs with `auth.previewUser`, so the proxy's admission is the only sign-in and the person acts as the seeded administrator under their own name (`X-Frankie-User`), and applies the seed in its image (`/seed`, from the verify-frankie seeds) once at start. `deploy/flux/frankie-previews/` holds the ResourceSet that renders it per entry of the flux-preview driver's inputs; the GitOps repository installs it. The full-factory preview below, its chart values and its `preview` gate stay for repositories that declare them.

## What it gives back

The best dogfooding signal available. If the factory struggles with its own issues (long loops, failed gates, weak specs), the metrics show where to improve. Several of its roles (Go coder, React coder, Helm reviewer, security reviewer) match the stack in other projects, so tuning them for the factory tunes them everywhere.
