# M13 acceptance (2026-11-29)

The checks behind M13's "Done when" (`docs/spec/10-roadmap.md`), run on Kapsule at `https://frankie.xmischu.org` with Frankie `sha-86d82a8` (frankie-cd#50), on Goodreads-Clone, the proving project (D159). Requests used an admin personal API token, so decisions are recorded as `Admin`. Times are UTC.

## Setup on Goodreads

- **flagd per stage** (Goodreads-CD#5): a flagd v0.19.0 Deployment and Service in `goodreads-stg` and `goodreads-prd`, serving each stage's `flags.json` from a ConfigMap without a name suffix. flagd crash-looped at first: the Service named `flagd` made Kubernetes inject `FLAGD_PORT=tcp://<ip>:8013` into the pod, which flagd reads as its own port. Goodreads-CD#6 sets `enableServiceLinks: false` on it.
- **OpenFeature in the app** (gc-81, Goodreads-Clone#164, `no-flag`, run by the factory): the OpenFeature Go SDK with the flagd provider, `GET /api/flags` evaluated per visitor cookie and selected user's email, and `/ofrep/v1/` proxied to flagd. That proxy is how the flagd driver reads what each stage serves.
- **Configuration** (Goodreads-Clone#166): `flags: {enabled: true}`; staging's `flags` (flagd on staging's `flags.json`); and a `rollout` stage (flagd on production's `flags.json`). Internal users are emails at `goodreads.internal`, the test pool is emails starting with `beta`, and the steps are internal, test-pool, 25%, full, each gated by a person. The file passed save-time validation at `sha-86d82a8` before it merged.

## Flags in issues (D159)

- gc-82 (Goodreads-Clone#167), a story whose text starts with `Flag: new-ui`, was taken in with flag `new-ui`.
- gc-83, a story with no flag and no `no-flag` label: `POST /api/issues/start` answered 409 `gc-83 needs a flag: this project uses feature flags, so add a line Flag: <key> to its text, or label it no-flag if it cannot be flagged`. The issue stayed a draft with no start recorded. It was then canceled.
- gc-82 redesigned the UI behind the flag and merged in one pass (Goodreads-Clone#169). `App` renders the new UI when `useFlag('new-ui')` is true and the old one otherwise. Its API test asserts that `/api/flags` reports `new-ui` as the suite's `E2E_FLAG_STATE`.

## Both flag states (D162)

- **Release 0d06d76 (gc-82).** Frankie committed `new-ui` as `off` to staging's `flags.json` (21:09:17), and flagd served it at 21:10:41. The suite with the flags off passed 417 of 417. Frankie promoted the flag to full, served at 21:14:42, and the suite with the flags on failed 1 of 417: `gc-82 new-ui matches the flag state of the run`. Staging was rolled back with its flags, the release ended `rolled_back`, and bug gc-84 (Goodreads-Clone#170) was opened (D115).
- **The failure was real.** flagd's metrics in staging showed one `ResolveBoolean` from Goodreads for the whole run, `off`, reason `STATIC`. The flagd provider cached it, and no change event reached it after the ConfigMap's symlink swap. Locally, with a plain file, the cache is invalidated within 5 s. gc-84 ran `bug-fix` with that analysis in its text and merged (Goodreads-Clone#171): no provider cache, a bounded wait for the provider at start, and its events logged.
- **Release 45f9fe5 (gc-82, gc-84).** Staging passed with the flags off (417 of 417) and on (417 of 417), and then answered `/api/flags` with `new-ui: true`. Both verifications are recorded on the deployment.

## Rollout on production, through gates (D160, D161)

After the production gate (D139) was approved, the release deployed to production. The rollout stage then committed `new-ui` as `off` to production's `flags.json`, started the flag's rollout and passed. The release succeeded and was published as `v0.4.0`. The Flags page's API listed `new-ui` (gc-82, `off`) with its first gate, internal, open in the inbox.

Each step was checked by asking production's flagd (OFREP) for an internal user, a beta user and 200 anonymous visitors, and by asking the app's `/api/flags` with the matching cookies:

| Step | Decision | Served after | Internal | Beta | Anonymous |
|---|---|---|---|---|---|
| before | | | off | off | 0/200 |
| internal | approved | 107 s | on | off | 0/200 |
| test-pool | **rejected** | | on | off | 0/200 |
| test-pool (resumed) | approved | 62 s | on | on | 0/200 |
| 25% | approved | 123 s | on | on | 52/200 |
| full | approved | 132 s | on | on | 200/200 |

- **A rejected step leaves the flag unpromoted.** After the test-pool rejection, the flag stayed at `internal` with `held_reason` `step test-pool: rejected by Admin: ...`. Nothing was committed to `flags.json`, and production still ran 45f9fe5.
- **Resume.** `POST /api/projects/gc/flags/new-ui/rollout` answered 202 `{"from":1,"step":"test-pool"}`. A second resume while the rollout ran answered 409.
- **Nothing redeployed.** Production ran 45f9fe5 throughout. Production's `flags.json` got one commit per approved step and none for the rejected one. At full, `at_full_since` is 2026-11-29T22:29:11Z.
- The app agreed with flagd at every step.

## Cleanup (D154, D163)

- `PUT /api/projects/gc/settings` with `flagCleanupDays: 0` at 22:29:26 was recorded as `14 -> 0 by Admin`.
- The poller opened Goodreads-Clone#172, "Remove flag new-ui", at 22:32:43. It carries the labels `factory`, `task`, `no-flag` and `flag-cleanup`, and a spec naming the flag, the issue that introduced it (gc-82), what to remove and its acceptance criteria. It was recorded on the flag, first as the provider reference and then, once intake took it in, as gc-85.
- The setting was put back to 14 (`0 -> 14 by Admin`). The 14-day default and a viewer's 403 on the setting are covered by unit and HTTP tests, not live: this run had no viewer token.
- gc-85, started by hand (D62), ran the built-in `flag-cleanup@1` workflow chosen by its label.
- gc-85's change removes the old UI, its seven test files (77 tests, which covered only `new-ui` off) and `new-ui` from the code's flag registry (Goodreads-Clone#173, CI green). The deleted tests sent it to the protected-changes gate (D44), where it waits for a person. That decision is a person's by design, and the classifier refused to let the operator's agent take it.
