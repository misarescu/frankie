# Releases

`/projects/<prefix>/releases` lists a project's releases newest first: version or short commit, bump, status, the issues it contains (with `N of M verified` when a Verify run proved any, D286) and when it was created and finished, with no stages (D229: they show on the release's page); at phone width each release is a card. `/releases/<id>` shows one release: header with name, repository, commit, bump and status; the production gate decided in place while it waits (D139); the pipeline; each stage's deployment with driver, status, times, reason, verification and failed tests; release notes and who wrote them; details (version text, provider release, commit, project, times); the issues, each with its proof when a Verify run proved it; the bug issue a failed verification opened; and the release agent's runs with steps and cost.

## Sub-features

- `releases-list` table (cards at phone width): name link, short commit, bump, status chip, issue count with links, created, finished; no `Stages` column and no pipeline (D229).
- `release-gate` a waiting stage gate as `<Stage> waits for you` with the reason, expiry, comment box, `Approve` and `Reject`.
- `release-stages` each deployment: stage, driver, status, started and finished, reason, `verification succeeded|failed|inconclusive` with its summary (`no verification` for a stage without a verify step; not in the seed), and the failed tests with their issue links and messages.
- `release-flag-states` (M13, D162) a stage verified with the release's flags off and then on lists one verification per state, each with a `flags off` or `flags on` label, and the failed tests under the one that failed (`Failed tests with the flags on`). Seeded by `scripts/seed-flag-states.sql`: `d1d1d1d`, rolled back at staging, `flags off` passed, `flags on` failed.
- `release-repositories` (M15.1, D185, D186) a release of a project of several repositories: the list names it by the primary's version, with the other repositories' versions beside it (`mobile v0.2.0`), or by theirs alone when the primary did not change; the page's Details list a version and provider release per repository and `no change since its last version` for one that got none, each stage names its repository, and each repository has its own notes card. Seeded by `scripts/seed-release-repositories.sql`: `…0620` (`v0.4.1` of verify/demo and `v0.2.0` of verify/mobile, a stage in each) and `…0621` (only verify/mobile changed: `v0.2.1`).
- `release-notes` the notes and `written by the release agent` (or the fallback text); `Not written yet.` while it is live, `None.` once finished without notes.
- `release-issues` the issues with their status; the header reads `N of M verified` (a release with no issues or from a control plane before D286 says nothing).
- `release-proofs` (M20.2, D286) each issue's proof: a badge (`verified`, `failed`, `inconclusive`, `not verifiable`, or `not verified` before any run proved it), a `Verify run` link, `on release <version>`, the verifier's notes, the steps it walked and its evidence (a screenshot opens in a window, a file downloads, each with a `#evidence-<id>` link to the run).
- `release-bug` the reason and `Bug issue <key> <title>` with a link `on the provider`.
- `release-agent-runs` `Run of <time>` links to `/runs/<id>`, its steps and cost; the card is absent when there are none.
- `releases-empty` `No releases yet` for a project without releases (`/projects/oth/releases`).
- `release-missing` `No such release` inside the page for an unknown or malformed id, with a button to the current project's releases.

## How to get to it (user POV)

- `Releases` in the sidebar, or the release page's breadcrumb (project > Releases > release).
- A row of the list (the whole row opens it), or `/releases/<release id>`.
- From the approvals inbox, a release gate's `Release <sha7> of <repo>` link.

## Driving it with browser.mjs

Preconditions: fresh launch. Seeded in `verify/demo`: `c0ffeec` (in progress, staging deploying, agent running), `fedcba9` (in progress, staging passed, production gate waiting, release run `…0208`), `b0b0b0b` (rolled back, 12 of 14 with two failed tests, bug issue vfy-13, agent cost $0.19), `v0.1.0` (succeeded, production pending).

- **List.** `$B goto /projects/vfy/releases`; `$B expect --in-row v0.1.0 --text succeeded`; `$B expect --in-row fedcba9 --text "waiting for you"`; `$B expect --in-row v0.1.0 --role link --name vfy-7`; `$B expect --in-row v0.1.0 --text "1 of 1 verified"` (D286: vfy-7's proof from the staging run); `$B expect --in-row b0b0b0b --text "0 of 1 verified"` (the rolled-back release's issue has no proof).
- **Proof card (M20.2, D286).** `$B goto /releases/00000000-0000-7000-8000-000000000602`; `$B expect --text "1 of 1 verified"`; `$B expect --text verified --exact`; `$B expect --role link --name "Verify run"`; `$B expect --text "Signed in as admin and opened the skeleton pages; the home page loaded."`; `$B expect --text "open /healthz"`; `$B expect --role link --name "#evidence-00000000-0000-7000-8000-000000000b01"`; `$B click --role button --name 'Open The results page for "dune": No books found.'` opens the picture in a window (the bytes may not load from the seed). An issue no run proved reads `not verified`: `$B goto /releases/00000000-0000-7000-8000-000000000603`; `$B expect --text "No Verify run proved this issue on a stage yet."`.
- **Gated release.** `$B click --role link --name fedcba9`; `$B expect --role heading --name "Production waits for you"`; `$B expect --in-section "Production waits for you" --text "The gate expires in"`; `$B expect --in-section "Production waits for you" --role button --name "Request changes" --absent`; `$B expect --text "Not written yet."`; `$B expect --role link --name "Run of"`; `$B click --in-section "Production waits for you" --role button --name Reject --exact` shows `workflows are not running` (unverified locally).
- **Rolled back.** `$B goto /releases/00000000-0000-7000-8000-000000000603`; `$B expect --text "verification failed" --exact`; `$B expect --role list --name "Failed tests"`; `$B expect --text "profile/upload avatar png"`; `$B expect --role link --name vfy-13` (the bug issue); `$B expect --role link --name "on the provider"`; `$B expect --text "no version: its issues are in the next release"`; `$B expect --text "written by the release agent"`; `$B expect --text "Release agent" --exact` (the card); `$B expect --text '$0.19'`. A plain `--text "12 of 14"` or `--text "Release agent"` lands first on the reason line or the header, not on what it names.
- **Flag states.** `$B goto /releases/00000000-0000-7000-8000-000000000610`; `$B expect --text "flags off"`; `$B expect --text "13 requests passed"`; `$B expect --text "flags on"`; `$B expect --role list --name "Failed tests with the flags on"`; `$B expect --text "search/new-search ranks by title"`.
- **Missing release.** `$B goto /releases/00000000-0000-7000-8000-000000000699`; `$B expect --text "No such release"`; the same for `/releases/not-a-uuid`. Empty: `$B goto /projects/oth/releases`; `$B expect --text "No releases yet"`.
- **Proof.** Screenshots under `$EVIDENCE_DIR/releases/` and `curl -s $API/api/releases/<id>`. The list endpoint needs the project: `curl -s "$API/api/releases?project=verify/demo"` (400 without it).

## Gotchas

- Everything but the gate is read-only; deployment, verification and the release agent are driven by Temporal and the Flux driver on the real factory. The seeded `v0.1.0` (succeeded with `production` pending) cannot happen in a real run; it is a render fixture.
- A stage waiting at its gate has no deployment row; the pipeline adds it from the pending approval of one of the release's runs.
- The list refreshes every 10 s and its gates every 5 s; a release page every 3 s while live, else 15 s.
- On a cold load a gated stage shows `waiting for you` and the gate banner only once `/api/approvals` answer; until then the pipeline of a live release (`c0ffeec`, `fedcba9`) ends with a pulsing `checking for a gate` (`role=status`), and a finished one shows none. The bug issue line shows its raw source link until the project's issues answer: wait with `expect` before a screenshot.
