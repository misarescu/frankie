# Verify

A Verify run (M20, D217, D252) is an agent driving a deployed target like a user: it follows the project's feature map, saves evidence and reports journeys, findings and what it could not cover. `/projects/<prefix>/verify` is the project's page for it, `/verify-runs/<id>` one run, and a run's agent session is an ordinary run (`/runs/<id>`) headed `Verify run on <target>`.

`/projects/<prefix>/verify`: a card per target of `verify.targets` in `.factory/config.yaml` (name, URL, a status badge, when it starts in words, the next scheduled run, budget, the latest run linked as `<n> findings, <when>` or `running now`, and `Run now`, off while a run is going), the feature map (`.factory/verify/`, how many features it describes, the weekly check against the code, or `Write the feature map` when absent, `Update the feature map` when present: both write an issue and link it, flow `verify-map`) and a table of the project's Verify runs (cards at phone width): status, target and trigger, when it started, findings, duration, cost.

`/verify-runs/<id>`: heading `Verify run on <target>` with a status badge and crumbs back to the Verify page; the summary; `Journeys` (feature, journey, result, notes); `Issues proved` (M20.2, D286: one card per release issue the run proved, with its badge, notes, the steps the verifier walked and its evidence); `Findings` (severity, what Frankie did with it: `opened vfy-12` linked, or `commented on <ref>`, steps, expected, actual, and its evidence as thumbnails that open in a window); `Not covered`; `Evidence` (a gallery; a screenshot opens in a window, anything else downloads). `#evidence-<id>` scrolls to a piece of evidence. A running run refreshes itself.

`/projects/<prefix>/settings` has `Verify credentials`: per target, the secrets a run's session gets as environment variables, shown only as a hint (`…9c4e`), added, rotated and deleted in windows (D247). The production gate card in `/approvals` lists `Checks before this stage`, a badge per row: `passed` `Staging checks 12 of 12 requests passed` (the staging deployment's verification), then `failed` `Staging Verify on fedcba9: 2 findings, <when>` linked to the run the release started; a run of an earlier build shows `not run` and `Last run, <why it started>, on an earlier build: ...` muted, and no run at all `not run` `no Verify run yet` (D281).

## Sub-features

- `verify-targets` the target cards and `Run now` (off for a target without `onDemand` and while a run is going; a person without the project's run permission does not see it).
- `verify-map` the feature map card: present with a count, or absent with `Write the feature map`.
- `verify-runs-table` the table of runs.
- `verify-run` the run page: journeys, issues proved, findings, not covered, evidence.
- `verify-proofs` (M20.2, D286) `Issues proved`: a card per release issue the run proved, each with its badge (`verified`, `failed`, `inconclusive`, `not verifiable`), the verifier's notes, the steps it walked and its evidence (a screenshot opens in a window, a file downloads, each with a `#evidence-<id>` link). Absent when the run proved no issue.
- `verify-evidence` the gallery, the lightbox and the `#evidence-<id>` anchors.
- `verify-credentials` the settings section.
- `verify-gate` the staging line on a production gate.
- `verify-agent-run` `/runs/<id>` of the agent session: `Verify run on <target>` and a link back.

## How to get to it (user POV)

- `Verify` in the sidebar of a project; `Verify` in the Cmd-K list of pages.
- A run row on the Verify page, a target's latest link, the staging line on a production gate, `Agent run transcript` on a run, a finding's evidence.
- `Verify credentials` on Project settings.

## Seed and fixtures

`scripts/seed-verify.sql` (applied by launch) and `scripts/fake-github.mjs` (the config and feature map `verify/demo` reads: stages `staging` and `production`, targets `staging` (schedule, after a release), `api` (schedule, URL of its own) and `prod-smoke` (production, no on-demand)). Ids are `00000000-0000-7000-8000-<last 12>`.

| Id | What |
|---|---|
| `…0a01` | staging after release `fedcba9`: failed, 2 findings (`search-known-title-empty` opened vfy-12, `shelf-cover-overlaps-title` commented on `misarescu/frankie-dummy#41`), 3 journeys, 1 uncovered, 4 evidence (`…0b01`, `…0b02` screenshots, `…0b03` response, `…0b04` log), $1.42; agent run `…0d01`; proof `…0c10`: vfy-7 in release `fedcba9`, verified, with steps and 2 evidence |
| `…0a02` | staging on its schedule, passed, no findings; proof `…0c11`: vfy-7 in release `v0.1.0`, verified |
| `…0a03` | api, started by `admin`, running ($0.23, agent run `…0d03`) |
| `…0a04` | prod-smoke on its schedule, inconclusive, 2 uncovered |
| `…0a05` | api on its schedule, `error` (shown as `Could not run`), no report |
| `…0f01`, `…0f02`, `…0f03` | credentials `staging` `ADMIN_PASSWORD`, `staging` `API_TOKEN`, `api` `API_TOKEN` |

The evidence endpoint (`GET /api/verify/evidence/<id>`) and `POST /api/projects/<prefix>/verify/runs` are PR C2's. Until they exist the pictures do not load (the lightbox says so) and `Run now` answers `Could not start the run: Method Not Allowed`. A walk gives the pictures through a file mock: `{"url": "/\\/api\\/verify\\/evidence\\/<id>/", "file": "features/fixtures/verify-search-empty.png"}` (`walk.mjs` and `theme-check.mjs`; the fixtures are made by `scripts/make-evidence.mjs`). The control plane runs without Temporal, so no run advances.

## Driving it

- Pages: `features/m18-pages.json` has `verify`, `verify-run-failed` (with the file mocks), `-passed`, `-running`, `-inconclusive`, `-error` and `run-verify`; `walk.mjs` and `theme-check.mjs` over it cover both viewports and themes.
- Flows (`flows/`): `verify-run.json` (the target cards, `Run now`, the run page, the lightbox, the anchor, the agent run and the way back) and `verify-credentials.json` (add with an empty form refused, rotate, delete, the secret never shown again). Both mutate nothing but the prod-smoke credential, which the second removes again.
- Gate: `$B goto /approvals`; `$B expect --text "on fedcba9: 2 findings" --in-section "Deploy fedcba9 to production"` (it sits on the `Deploy fedcba9 to production` gate).
- `frankie-verify sql "select target, status from verify_runs order by id"` shows the rows.
