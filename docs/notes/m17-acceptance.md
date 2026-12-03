# M17 acceptance (2026-12-03)

These are the checks behind M17's "Done when" (`docs/spec/10-roadmap.md`): the `argocd` (D208), `registry` (D209) and `gitlab-releases` (D210) drivers, driver credentials in Settings (D207), and the `factory-driver` MCP server (D211) with the release agent's advice on each rollout step (D212). They ran on Kapsule at `https://frankie.xmischu.org`.

- **Frankie version.** `38be116` (frankie-cd#67) for the GitLab release; `c783a01` (frankie-cd#68) for the dum releases; `53abeb9` (frankie-cd#69) for the rollback and the rollout advice.
- **Argo CD.** v3.6.2 (chart 10.18.2) on the homelab, installed by its Flux from `misarescu/Goodreads-CD` (Goodreads-CD#7): only frankie-dummy's staging (`dummy-stg`) runs on it, Goodreads stays on Flux. The local account `frankie` may read and sync the applications of the project `stages` only; its API key is the driver credential `homelab-argocd`. Kapsule reaches the API at `http://argocd.stages.svc.cluster.local` through a Tailscale egress Service (frankie-cd#66).
- **Credentials.** Entered through `POST /api/driver-credentials`: `homelab-argocd` (kind `argocd`) and `ghcr` (kind `oci-registry`, host `ghcr.io`, user `misarescu`, a classic token with `write:packages`). The API answers with the hints only.
- **Projects.** `mp` (`mischu-group/mischu-project` on GitLab) gained `release: {agent: true}` and a stage `published` with driver `gitlab-releases` (its MR !3). `dum` (`misarescu/frankie-dummy`) gained an image built on every push to main (frankie-dummy#187), the release agent, a stage `staging` (`argocd`, `rollback: true`) and a stage `published` (`registry`, `ghcr.io/misarescu/frankie-dummy` to `ghcr.io/misarescu/frankie-dummy-released`) (frankie-dummy#188).

## A GitLab repository's release is published as a GitLab Release

mp-4 (add `GET /healthz`, $0.11) ran from the board and merged through the queue as !4 at 16:16:59 UTC. Its merge asked for a release of `c00fb6d`. The release agent proposed `minor` and wrote the notes (mp-1, mp-2 and mp-4, the project's first version), and the `published` stage tagged `v0.1.0` and published it at 16:17:30: https://gitlab.com/mischu-group/mischu-project/-/releases/v0.1.0. The release took 30 seconds from request to success.

## A release deploys to a stage through `argocd`

dum-35 (add `GET /healthz`, $0.43) merged as frankie-dummy#190 at 17:03:28. Release `01a23cdc` of `93f7a4a`:

| Time (UTC) | What |
|---|---|
| 17:03:30 | The driver committed `fc8af1c` "Release 93f7a4a to staging" to `misarescu/Goodreads-CD` (`apps/dummy/staging/kustomization.yaml`, `sha-c28f5e9` to `sha-93f7a4a`, marker `Frankie-Deployment`) and asked Argo CD to refresh. |
| until ready | Status read the application `dummy-stg`: progressing while Argo CD listed both images, ready once it reported `Synced`, `Healthy` and `ghcr.io/misarescu/frankie-dummy:sha-93f7a4a` only. |
| 17:05:22 | `published` succeeded (below) and the release succeeded as `v0.1.0`. |

## ... and rolls it back

dum-36 moved `GET /version` to `GET /api/version` ($0.34, frankie-dummy#192, merged 17:33:15). Its own gates passed, but the stage's readiness probe still reads `/version`, so the new pod never became ready. With `progressDeadlineSeconds: 120` (Goodreads-CD#8) Argo CD reported the application `Degraded`.

| Time (UTC) | What |
|---|---|
| 17:33:17 | Release `01a23cf7` of `e3ffac0`: commit `a601170` "Release e3ffac0 to staging". |
| 17:35:24 | Status failed: "argo cd reports sync Synced, health Degraded, images ...:sha-93f7a4a, ...:sha-e3ffac0: the application is degraded with ...:sha-e3ffac0". The driver committed `4e8df85` "Roll back staging to sha-93f7a4a". |
| 17:35:28 | The release ended `rolled_back`; `published` never ran. Argo CD synced back to `Synced`, `Healthy`, `sha-93f7a4a` only. |

- The release agent's notes named the break before the stage did: "Update clients, scripts and health or readiness probes that read `/version` ... such as the homelab stage's readiness probe", with a `major` bump.
- A rollback after a failed deployment opens no bug issue: D115's bug issue follows a failed verification, and `staging` has no `verify`.

## A release is promoted through `registry`

The `published` stage of release `01a23cdc` copied `ghcr.io/misarescu/frankie-dummy:sha-93f7a4a` to `ghcr.io/misarescu/frankie-dummy-released:v0.1.0` (cross-repository mounts on the same host). Both answer with the same digest, `sha256:1416ecd78734d2c87ad94f33291c8a46abe4290c96c90b91f03395fd222a3267`, read with `HEAD /v2/<repo>/manifests/<tag>`.

## The release agent reads a stage's status and proposes a rollout step

Goodreads-Clone (`gc`) ran it, since its last stage, `rollout`, rolls flags out (D161). gc-106 showed the app version in the footer behind the flag `version-footer`. Its first release, `1f78e1f`, failed its flags-on verification on staging and was rolled back. Frankie opened bug gc-107, whose fix (Goodreads-Clone#201: SQLite's `PRAGMA foreign_keys` was set on one pooled connection only) let release `6f522b1` (`01a23d21`, `v0.9.0`) pass staging with the flag off and on. Mihai approved production at 19:20:38 and the `FlagRollout` of `version-footer` started at 19:23:13, with steps `internal`, `test-pool`, `percentage-25` and `full`.

For each step, the release agent ran beside the step's human gate (D212) and its tools went through the `factory-driver` MCP server (D211):

| Step | Advice session (UTC) | Tools called | Advice on the gate | Decided |
|---|---|---|---|---|
| `internal` | started, canceled at 19:25:09 | none | none | Mihai approved at 19:25:09, before the session had its pod; the session was canceled and the step finished `canceled` |
| `test-pool` | 19:27:02 to 19:27:18, $0.041 | `flag_rollout_status`, `stage_status` (`rollout`), `release_status`, `propose_rollout_step` | `advance`: "Staging verification passed with the flag both off and on (519 tests passed each) ... risk to the test pool is low." | Mihai approved at 19:30:18 |
| `percentage-25` | 19:32:21 to 19:32:37, $0.042 | the same four | `advance`: "... The internal and test-pool steps were approved and finished, and the flag is at the test pool as expected. The rollout and production stages are \"not verified\", so there are no post-deploy tests there ... the risk to 25% of users is low." | Mihai approved at 19:35:35 |

The `full` step is Mihai's to decide in the same way; it does not change what these steps showed.

- Each tool call shows in the release run's events as a `tool_call`, the runner's `factory_call` to the control plane and the `tool_result`. `propose_rollout_step` answered `recorded: true`, and the approval carried the advice (`by: agent:release-agent`, `decision`, `reason`, `at`) when the inbox showed it.
- The advice reflected what the tools returned: the flag's state (`internal`, then `test_pool`), the steps already decided, and stages without verification.
- The canceled `internal` session left its pod running: the workflow canceled `LaunchAgentPod` before the pod was ready, so it never learned the pod's name to delete it. The launch activity now deletes its own pod when it is canceled or times out (frankie#276), and the leaked pod was deleted by hand.

## Found on the way

- A fine-grained GitHub token cannot push to GHCR (403 on a blob upload); the registry credential is a classic token.
- The homelab could not pull the private `frankie-dummy` image until the package was made public.
