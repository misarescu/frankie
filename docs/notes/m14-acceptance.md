# M14 acceptance (2026-12-01)

The checks behind M14's "Done when" (`docs/spec/10-roadmap.md`), run on Kapsule at `https://frankie.xmischu.org` on frankie-dummy (project `dum`). Frankie was at `sha-c992419` (frankie-cd#51), then `sha-c3cdd85` (frankie-cd#52), then `sha-6f8a881` (frankie-cd#53). Requests used an admin personal API token, so actions are recorded as `Admin`; Mihai approved the protected-path gates in the inbox. Times are UTC.

## Providers from Settings, Helm seeded once (D166, D170)

- **Seed.** On the first start of `c992419` (06:37:32) the control plane copied the chart's `llmGateway.providers`, Anthropic and OpenRouter with the keys from their existing Secrets, into Postgres (`seeded model providers from Helm into Postgres`), and at 06:38:03 registered their 7 models with the gateway. The first attempts went to the old gateway pod, still serving during the rollout, which answered `STORE_MODEL_IN_DB` errors; the 15-second retry reached the new one. No Secret was edited for the providers that followed.
- **Keys entered in the UI.** Mihai added an `openai` provider and a Gemini provider named `agy` in `/settings/providers`. After `c3cdd85` the provider dialog lists the provider's own models with the stored key: 57 from OpenAI and 49 from Gemini, each with its context window, the reasoning efforts it supports, and a price from the gateway's cost map (`gpt-5.6-terra` $2 / $12 per million tokens, `gemini-3.8-flash` $0.75 / $3.75).
- **A model with no price is refused.** Two models added before D170, `chatgpt-6.2-astra` and `chatgpt-6.2-sol`, were not in OpenAI's list and had no price; a save that kept them answered 400 `no catalog has a price for chatgpt-6.2-astra, and a model without a price is not capped by budgets`. They were removed and `gpt-5.6-terra` added; `gemini-3.8-flash` was added to `agy`. Both were served to the steps below with no chart change.
- **Prices refreshed.** The first refresh after `c3cdd85` replaced 10 seeded prices from the catalog and re-registered 12 gateway models.

## The workflow and role from the editor (D169)

Saving through the editor's API (the calls the Workflows page makes) opened `config-change` issues, each with its change request, checks, the protected-changes gate and the merge queue:

| Issue | Change request | Change |
|---|---|---|
| dum-14 | frankie-dummy#62 | `default-build` v3: three reviewers, Claude Code on `anthropic/claude-sonnet-5-5`, Antigravity on `gemini/gemini-3.8-flash`, opencode on `openrouter/moonshotai/kimi-k2.7-code`; role `coder` defaults to Codex on `openai/gpt-5.6-terra` |
| dum-15 | frankie-dummy#66 | role `coder` defaults to Antigravity on `gemini/gemini-3.8-flash` |
| dum-17 | frankie-dummy#72 | `default-build` v4: the OpenRouter reviewer on `openrouter/z-ai/glm-5.3` |

Each waited at the gate for `.factory/**` (invariant 6) until Mihai approved it, then merged through the queue.

## Codex finishes an issue (D167)

dum-13 (frankie-dummy#52, due dates) ran `default-build@3` and merged as frankie-dummy#65:

| Step | Harness | Model | Cost |
|---|---|---|---|
| implement | Codex | `openai/gpt-5.6-terra` | $0.30 |
| checks | command gate | | |
| review-anthropic | Claude Code | `anthropic/claude-sonnet-5-5` | $0.04 |
| review-gemini | Antigravity | `gemini/gemini-3.8-flash` | $0.19 |
| review-openrouter | opencode | `openrouter/moonshotai/kimi-k2.7-code` | $0.08 |

- **Steer.** At 09:29:07, during a Codex `implement`, a steer asked for the flag `--overdue-only` named in the README; the step's branch had both when it finished ($0.29).
- **Abort.** At 10:05:31 an abort stopped a running Codex `implement` within 3 seconds: `aborted by Admin: M14 live check: abort a running Codex step`, $0.14 recorded, run failed.
- The issue cost $1.48 in all, including two runs whose Gemini reviewer failed (below) and the aborted run.

## Antigravity finishes an issue, after a role change in the UI (D168)

dum-12 (frankie-dummy#53, tags) was started after dum-15 merged, with no other change: its `implement` ran on Antigravity with `gemini/gemini-3.8-flash`, the role's new default. It merged as frankie-dummy#69:

| Step | Harness | Model | Cost |
|---|---|---|---|
| implement | Antigravity | `gemini/gemini-3.8-flash` | $0.70 |
| review-anthropic | Claude Code | `anthropic/claude-sonnet-5-5` | $0.04 |
| review-gemini | Antigravity | `gemini/gemini-3.8-flash` | $0.27 |
| review-openrouter | opencode | `openrouter/moonshotai/kimi-k2.7-code` | $0.07 |

- **Steer.** At 10:51:15 a steer during the Antigravity `implement` asked for the flag `--with-tag` in the README; the step's branch had it ($0.73).
- **Abort.** At 11:07:48 an abort stopped the running Antigravity reviewer within 7 seconds, $0.03 recorded, run failed.
- The issue cost $1.85 in all.

## A running issue keeps its snapshot (invariant 4)

dum-16 (frankie-dummy#70, priorities) started on `default-build@3`. dum-17's change, the OpenRouter reviewer on GLM 5.3, merged at 11:52:22 while dum-16's `implement` still ran. dum-16's `review-openrouter` then ran on `openrouter/moonshotai/kimi-k2.7-code` ($0.09), its run still recorded as `default-build@3`, and it merged as frankie-dummy#74 ($0.74). Issues started after 11:52 take v4.

## Found and fixed during acceptance

- **A bump raced Flux** (frankie#213). frankie-cd#51 changed `images.tag` and the chart commit together; the upgrade started with the new images and the old chart about two seconds before Flux packaged the new one, and the control plane crash-looped on the old provider format until the 15-minute timeout retried it. The chart now takes `sha-<commit>` from the version Flux gives it, and frankie-cd sets no tag (frankie-cd#52, #53 deployed this way).
- **Frankie's toolchain build lost `agy`** (frankie#214): mise downloads it from `storage.googleapis.com`, which the egress proxy refused; CI's open network hid it. Frankie's `.factory/config.yaml` allows the host.
- **The registry filled** (frankie-cd#52): Frankie's toolchain is about 2 GB per version with Codex and Antigravity, and 10Gi was full, so every build failed at push. The volume grew to 30Gi in place; the filesystem resize needed a restart of the registry pod.
- **One refused command failed an Antigravity reviewer** (frankie#216). Headless `agy` ends the turn at an action nothing approved; the reviewer ran `find`, which `bash:readonly` does not allow, and the run failed twice on dum-13. The session now answers a refusal with the allowed commands and continues, at most 3 times in a row, and a read-only session states them up front.
- **The editor** (D171, frankie#217, #218): after review of the first editor, the page became a visual flow with a step inspector and a code view (CodeMirror 6), with new workflow and role dialogs and removal; verify-frankie walks it with scripted flows (`run-flows.sh --workflows`, 12 of 12).

## Open

- **A steer does not outlive its run.** The steered flags (`--overdue-only`, `--with-tag`) are not on frankie-dummy's main: the run retried after each abort started a new coder session from the issue's text, which saw the earlier work as out of scope and removed it. Carrying steers into later runs of the issue, as answers are (D56), is a follow-up.
- **Codex has no `apply_patch`.** Frankie drops the freeform tool, which only OpenAI's Responses API serves (D167); Codex's own instructions still name it, and the model says so once, then edits through `git apply`.
- **Not live-checked:** the editor's approval and merge path from the browser (the runs above saved through its API), CodeMirror on a real phone, and Anthropic's 1M context window on a live key.
- **Previews' keys.** `frankie/previews/{openai,gemini}-key` in Scaleway Secret Manager are unused: previews chain to the production gateway (D131).
