# M12 acceptance (2026-11-29)

The checks behind M12's "Done when" (`docs/spec/10-roadmap.md`), run on Kapsule at `https://frankie.xmischu.org`. Frankie ran `sha-d5cc3b9` (frankie-cd#45) and then `sha-54da9c7` (frankie-cd#49). Requests used an admin and a viewer personal API token. Times are UTC.

## Webhooks (D152, D155)

The receiver runs as `frankie-webhooks` behind the tunnel's proxy at `/hooks/<connection id>`.

- **Registration.** The control plane registered the GitLab hook on `mischu-group/mischu-project` by itself (hook 94021192). GitHub refused it with 403 until the PAT got the Webhooks permission. After that, `POST /api/connections/{id}/webhooks/register` adopted the hooks created by hand on `misarescu/frankie`, `frankie-dummy` and `Goodreads-Clone` (same hook IDs, no duplicates). The GitHub App connection's webhook is set in the App, with a secret Frankie generated (16:06, logged as Admin).
- **Accepted, GitHub.** On frankie-dummy, an issue (#20, `issues` opened and labeled), a change request (#21, `pull_request` opened) and a commit status (`status`) were each answered 200 by the receiver (15:21:22-15:21:26).
- **Accepted, GitLab.** Editing mp-2's spec from Frankie (16:52:28) changed the GitLab issue, and the receiver logged `webhook: recorded` for its Issue Hook two seconds later (`kind: issue`, `number: 2`, delivery `655e527c`). mp-2 was then extended with a one-job `.gitlab-ci.yml` and started. The receiver recorded GitLab pipeline deliveries for each pushed commit (`kind: ci`, 17:00:01 for 823fb39, then 402ba13 and 63da3ae), and a Merge Request Hook when Frankie opened merge request !2 (`kind: change_request`, `number: 2`, 17:08:41). mp-2 then waited at the protected-changes gate (D44) for `.gitlab-ci.yml` and `mise.toml`, a person approved it, and mp-2 merged through the merge queue (run finished 17:15:41).
- **Dropped.** A forged `X-Hub-Signature-256` and an unsigned delivery got 401 (`webhook: bad signature, dropped`). A wrong `X-Gitlab-Token` got 401. An unknown connection got 404. A validly signed delivery sent twice with one delivery ID was recorded once; the second was logged `webhook: replay, dropped` (15:24:12).
- **Missed delivery.** With the frankie-dummy hook switched off, issue #22 sent no delivery, and intake still took it in as dum-7 seven seconds after it was opened (15:24:22 to 15:24:29), on its 30 s poll.
- **Hint latency.** GitHub's labeled-issues list showed a new issue about 6 s after its webhook (frankie-dummy#15), so the sync on the hint missed it, and issues arrived only on the next poll (16 to 24 s). frankie#194 syncs a hinted project again 10 s after the hint. On `sha-54da9c7`, frankie-dummy#27 and #29 were taken in 14 s and 17 s after they were opened, the recheck catching them about 10 s after their hints (#29: hints at 3-4 s, in GitHub's list at 7 s). #28 took 32 s, one poll later; why its recheck did not take it in is not settled. It may be that a recheck still waiting when the poll comes due is dropped. That is a follow-up, not part of this milestone's acceptance.

Two problems found and fixed on the way. The tunnel's nginx sidecar never loaded the `/hooks/` route, because it reads its ConfigMap only at start, so deliveries were answered 200 by the web UI instead of the receiver (frankie-cd#46 rolls the pod on a config change). The receiver logged only what it dropped (frankie#196 logs each recorded delivery).

## Merge queue view (D156)

`GET /api/projects/{dum,frk,gc,mp}/merge-queue` answered from each repository's queue workflow (`"source":"workflow"`). dum-8's change request (frankie-dummy#25) passed through the frankie-dummy queue at 16:05 and merged.

## Spec editing (D153, D157)

- As Admin, dum-2's draft spec was saved (200). The GitHub issue body changed (frankie-dummy#12, 14:46:09), and the edit is listed with `by: Admin`.
- A save carrying an older `base_updated_at` got 409 `source_changed` with the newer text.
- The viewer `dan-the-man` got 403 on `PUT /api/issues/dum-7/spec` and on `POST /api/issues/start`.

## Preview checks of change requests opened outside a run (D151, D158)

- frankie#193, opened by hand, got a `PreviewCheck` run on its own at 14:35. It waited for CI, published the preview `frankie-pr-193`, and waited until the preview was ready (14:43).
- A second push to frankie#194 canceled its first check (14:49:18) and started one for the new head.
- The first verification was refused: the pod spec rejected the head branch `docs/m12-implemented` as not an agent branch (fixed in frankie#195). The commit status was refused with 403 until the PAT got Commit statuses write. After that, the status carried the reason and linked to the run page.
- On `sha-54da9c7`, the push of 75d9c85 to frankie#193 canceled the check of its previous head (16:48:22-16:56:38) and started one for the new head. That check waited for CI, deployed `frankie-pr-193`, ran Frankie's e2e suite in it (D132) and removed it. It succeeded at 17:19:35, and the `frankie/preview` status on 75d9c85 reads "The change request passed in a preview: 10 tests passed".
- `previewChecks: human` waiting at a gate is covered by the workflow tests and replay fixture `preview_check_human_approved.json`, not live.

## M10 and M11 live checks

- **SSO.** GitHub sign-in through the MisarescuFrankie App's OAuth client (frankie-cd#47). An unlinked GitHub identity is refused ("not invited or on the allowlist"). After Admin linked GitHub in Settings > Account, `/api/auth/me` lists `github: misarescu`, and signing in with GitHub works.
- **Viewer refused a gate.** `dan-the-man` got 403 deciding dum-7's pending `checks-escalation` gate (01a22802), which stayed pending.
- **A decided gate records the person.** dum-2's escalation was rejected with the request body's `by` set to `not-the-signed-in-person`. The run's events say `rejected by Admin`.
- **GitHub App.** The MisarescuFrankie installation (187175919) passed the connection test. frankie-dummy was moved to it, and dum-8 (the todo spec of D132, frankie-dummy#24) ran from sync through the merge queue in 6.7 minutes for 0.15 USD. Change request #25 was opened and merged by `app/misarescufrankie`, and the issue closed.
