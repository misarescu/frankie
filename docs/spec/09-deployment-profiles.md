# 09 - Deployment profiles

The same codebase supports two profiles: **full** and **concrete** (called "laptop" before D24; it is sized for a single 16 GiB laptop host). Differences are Helm values and driver/connector choices, not forks.

| Concern | Full profile | Concrete profile |
|---|---|---|
| Kubernetes | Full cluster | **k3s, single node** |
| Postgres | One instance, separate DBs for app/Temporal/LiteLLM | Same (shared instance) |
| Temporal | Production deployment on Postgres | **Single binary (`temporal server start-dev`) on SQLite, D29** |
| Event bus | NATS or Redis Streams | **Postgres LISTEN/NOTIFY, or in-process** |
| LLM gateway | LiteLLM | LiteLLM (kept: keeps API keys out of sandboxes) |
| Registry | Harbor (scanning, proxy cache) or Zot | **Plain `registry:2`** for toolchain images; platform images come from GHCR (D23) |
| Dependency proxies | Athens/Verdaccio/devpi or Nexus | **Egress to public registries + per-repo cache volumes** |
| Image building | BuildKit as a service | **One-off Job when a toolchain image changes**, appending a layer without BuildKit (D81) |
| Preview environments | One per change request | **At most one at a time, or off** |
| Observability | OTel + Tempo/Prometheus/Loki or Langfuse | **Temporal UI, factory run view, `kubectl logs`; VictoriaMetrics later** |
| Concurrency | Configurable | `maxConcurrentIssues = 1`; reviewers sequential |
| Remote access | Ingress + OIDC | Tailscale (or similar) |

Network allowlist differs accordingly: on the concrete profile, egress to public package registries is permitted in addition to the LLM gateway and git host, because there is no dependency proxy.

## Concrete profile sizing (one laptop: 16 GiB RAM, 4 cores)

Memory budget, GiB:

| Component | Min | Max | Change from the full design |
|---|---|---|---|
| OS + k3s (single node) | 1.5 | 1.5 | k3s instead of full Kubernetes |
| Postgres | 1.0 | 1.0 | One instance for app, Temporal and LiteLLM |
| Temporal | 0.15 | 0.5 | Single binary on SQLite (D29) |
| Control plane API + UI | 0.3 | 0.3 | |
| LiteLLM gateway | 0.5 | 0.5 | Kept: keeps API keys out of sandboxes |
| Flux | 0.3 | 0.3 | |
| Local registry | 0.1 | 0.5 | Plain registry:2; 128 MiB was OOM-killed receiving a dependency image (M5.2); collected daily (D84) |
| Egress proxy | 0.05 | 0.05 | D20; hostname allowlist for agent pods |
| Go module proxy (Athens) | 0.06 | 0.25 | D37; Go modules for sandboxes |
| **Platform total** | **4.31** | **5.4** | |

Available for agents, gates, previews: 16 - 5.4 = **10.6 GiB** (worst case).

Concurrent pods:

| Pod type | Limit each (GiB) | CPU request / limit | Count at once | Total (GiB) | Notes |
|---|---|---|---|---|---|
| Coder / test writer | 3 | 0.5 / 2 | 2 | 6 | Builders compile and run tests; **CPU is the real limit on 4 cores** |
| Reviewer, refiner | 3 | 0.25 / 2 | 0 | 0 | Run reviewers one after another, after the builders finish; same limits as a coder |
| Command gate | 3 | 1 / 2 | 1 | 3 | Fresh build and tests from the pushed commit |
| Image build | 4 | 0.25 / 2 | 0 | 0 | Only when a toolchain or dependency image changes; it takes a coder's place while the coder waits for it |
| **Total** | | | **3** | **9** | Fits in 10.6 GiB with 1.6 GiB headroom |

Memory is requested at its limit; CPU is requested below it (D77), from the M5.1 samples (`docs/notes/m5.1-resource-samples.csv`): agents used a median 0.86 CPU (p90 1.81) and up to 2.6 GiB, reviewers under 0.2 CPU and 0.3 GiB, gates a median 1.81 CPU and under 1 GiB, builds a median 0.15 CPU and up to 2.87 GiB. With requests equal to limits, pods waited `Pending` on a node using 2.5 of its 4 CPUs.

Sidecar services (FR-SB-9) do not add to these numbers: their limits are taken out of their pod's limit (D35). The concrete profile allows one service per pod at 0.5 GiB, leaving 2.5 GiB for the step.

Caveat: the sheet does not account for per-pod **Kata VM overhead** (guest kernel and agent, typically a few hundred MiB per pod) or page cache. Measure it in M1 and adjust limits (open question).

## Object store for Verify evidence (M20, D216, D245)

The control plane keeps the screenshots and response bodies of Verify runs in an object store; Postgres keeps their keys. `objectStore.kind` in the chart picks it. The concrete profile sets `fs`: a claim `<fullname>-objects` (`objectStore.fs.size`, 5Gi by default, in `persistence.storageClassName`) mounted at `/var/lib/frankie/objects` of the control plane, which runs with `fsGroup` 65532 so its user can write there. The claim adds disk, not memory, to the table above. `s3` names an S3-compatible bucket (`endpoint`, `region`, `bucket`, `pathStyle`) and a Secret (`existingSecret`, keys `accessKey` and `secretKey`); the chart then adds no claim. `none`, the chart's default, keeps no evidence and Verify runs still run. A chart with a kind that is none of these, or `s3` without its fields, fails to render.

## On a cluster with an autoscaled node pool

The concrete profile's sizing assumes one fixed node. On a managed cluster whose agent pool scales with demand (Scaleway Kapsule since M7), three settings keep the autoscaler from undoing work (D99): sandbox and build pods are never evicted when a node is removed (always set); `platform.nodeSelector` keeps the platform on a small fixed pool, which also carries the cluster's add-ons, while `agents.nodeSelector` keeps agent, gate and build pods on the autoscaled pool, so it can scale to zero (D100), and a taint on the agent pool that only those pods tolerate (`agents.tolerations`, D101) keeps the add-ons and Flux off it even while the platform pool has no node; and `persistence.storageClassName` picks a class that keeps volumes when their claims are deleted. The pool's nodes need `/dev/kvm` for Kata, and kata-deploy runs as a DaemonSet so nodes the autoscaler adds get Kata too; with a tainted agent pool it needs the same toleration. Kata VMs there get `agents.guestMemoryHeadroom` (D103) beyond their pods' memory limits.

## Scaleway Kapsule (the factory since M7, D105, D106, D119)

The cluster is `frankie-k8s-v2`, recreated on 2026-11-17 with pod CIDR `10.48.0.0/15` and service CIDR `10.32.0.0/20` (D119). A Kapsule pod CIDR must stay outside `100.64.0.0/10`, Tailscale's range; it can only be set when a cluster is created. There is no other Frankie instance: the homelab's was removed on 2026-11-17, and recovery is a new cluster from the GitOps repository plus a database restore (FR-SH-3).

| Pool | Instance | Size | Pool settings | Runs |
|---|---|---|---|---|
| `frankie-control-plane` | POP2-2C-8G | fixed 1 | no taints | platform, Flux, cluster add-ons |
| `frankie-agents` | POP2-4C-16G | autoscaled 0-5 | Taints: `frankie.dev/agents=true:NoSchedule`; Startup taints: `startup-taint.cluster-autoscaler.kubernetes.io/kata=installing:NoSchedule` | agent, gate, branch update and build pods |

Kapsule sets taints from a pool's own Taints and Startup taints settings, not from its tags. The startup taint's prefix makes the cluster autoscaler ignore it when it plans a scale-up; kata-deploy tolerates it and removes it (`startupTaints`) once Kata is installed on the node.

| Step | Memory limit | Guest headroom | Kata overhead | Reserved | CPU request / limit |
|---|---|---|---|---|---|
| Coder | 4Gi | 512Mi | 1Gi | 5.5Gi | 500m / 2 |
| Gate | 3Gi | 512Mi | 1Gi | 4.5Gi | 700m / 2 |
| Reviewer, refiner | 2Gi (D104) | 512Mi | 1Gi | 3.5Gi | 250m / 2 |

A POP2-4C-16G has about 14.2 GiB and 3.7 CPUs for step pods: two steps in a mix, three when all are gates. With `maxConcurrentIssues: 6`, a batch spreads over about three agent nodes.

What the sizing rests on (measured 2026-11-16, Kata 4.3.1 `qemu-runtime-rs`, Kubernetes 1.37):
- A guest's RAM equals its pod's memory limit; `default_memory` and `memory_offset` do not change it. Without headroom the guest runs out before its container reaches its limit (D103).
- The host cgroup holds the guest's RAM, kernel memory and the page cache of the guest's writes through virtiofsd. When it is full, KVM can fail to fault in guest memory (`kvm run failed Bad address` in the shim's log) and the VM stops without an OOM kill; D102 fails the step within a minute.
- The scheduler charges a running Kata pod its CPU request plus twice the RuntimeClass's 250m overhead; memory overhead is charged once.
- Kata costs file I/O, not CPU: on one POP2 node a gate took 91 s without Kata and 187 s with it, CPU-bound work ran at nearly native speed, and small-file operations were 10 to 15 times slower through virtiofs. Three gates at once on one node took 418 s each.
- Frankie's secrets come from Scaleway Secret Manager through External Secrets (D107); the only secret made by hand is the store's read-only API key.
- Verify evidence goes to the Scaleway Object Storage bucket `frankie-evidence-xmischu` in `fr-par` (`objectStore.kind: s3`, endpoint `https://s3.fr-par.scw.cloud`, keys from a Secret that External Secrets fills from `/frankie/prd/evidence-access-key` and `/frankie/prd/evidence-secret-key`; D216, D245).
- Frankie's own previews (M7.1) run here; projects' previews and long-lived stages do not. Goodreads-Clone's staging, production and previews run on the homelab (D124), which Frankie changes only through their GitOps repository and reaches over Tailscale (D108, D118); the Tailscale operator's egress proxies forward pods' traffic into the tailnet, which tailscaled's firewall drops when it comes from `100.64.0.0/10` (D119).
- DEV1 instances were too slow for the factory (gates about 4 times the homelab's) and, on their older hosts, Kata VMs failed to boot.

## Measured usage and startup (M21, D275)

Sizes were set by hand from `kubectl top` samples (`docs/notes/m7.1-sizing.md`). Every agent step now records, on its `step_runs` row, what its pod used and how the pod came up, which per-role sizes (D221 (2)) and the density changes (D221 (3)) are judged by.

| Recorded | Source | Notes |
|---|---|---|
| `peak_memory_bytes` | the runner's cgroup v2, `memory.peak` or the highest 5-second `memory.current` sample | what the kernel charges the container, page cache included; counted from the cgroup's creation |
| `cpu_seconds`, `peak_cpu_millicores` | `cpu.stat` `usage_usec`, from `Start` to `done`; the peak is the busiest window between two samples | a window shorter than a second is not a rate |
| `pod_created_at`, `pod_scheduled_at`, `pod_ready_at` | the pod's `creationTimestamp` and the transition times of its `PodScheduled` and `Ready` conditions | whole seconds; scale-up, image pull and Kata boot are inside created-to-ready and are not separated |
| `first_output_at` | the stamp of the session's first event | after the clone and the harness start |
| `role` | the step's role, set when its pod is ready | `verifier` for a Verify session, `release-agent` for the release agent |

What the memory figure means under Kata: it is the container's cgroup as the guest kernel sees it. It does not include the guest kernel, the VM or the page cache the host holds for virtiofsd, which the Kapsule sizing table above (guest headroom 512Mi, Kata overhead 1Gi) and the host-side measurements under it account for. Read it against the container's limit (a step at 90% of 4Gi is near an OOM kill in the guest), not against the node: a size taken from it keeps the headroom and overhead on top. Steps recorded before M21, command, merge and build pods, which run no runner, and a pod whose cgroup the runner could not read have no values and are left out of statistics. The run page shows each step's figures; the run's steps API (`resources`, `startup`) carries them.

## Pod sizes per role (M21, D276)

The chart sizes a pod by its kind: coder, reviewer, verifier (`podResources`). A project sizes the pods of its agent steps per role in its settings (Project settings > Sizes by role, `GET`/`PUT`/`DELETE /api/projects/{project}/sizes`), in Postgres, not in `.factory/config.yaml` (D276 amends D221 (2)). A size is a CPU request, a CPU limit and a memory limit, within `podResources.max {cpu, memory}`, which defaults to the coder's limits and is the most a project may ask for; the cap is checked at save and again when a run starts. A role with no size keeps the chart's size for its pod type.

The card suggests a size per role from its last 30 finished agent steps within 30 days (at least 5 with every D275 reading): memory is the p95 peak times 1.25, rounded up to 256Mi (at least 512Mi); the CPU request is the median average cores (CPU seconds over duration) rounded up to 100m; the CPU limit is the p95 peak cores rounded up to 500m. A person applies a suggestion with one click, or resets a role to the chart's size. The memory figure is the container's, so the guest headroom and Kata overhead above come on top of what a size requests. Runs take the sizes as they start, issue runs as well as triage, refinement and planning (D279); a run in flight keeps the ones it started with.

## Measuring density and pre-pulling images (M21, D277)

Density changes (smaller requests, more steps per node, warm nodes) are kept only when a measurement shows they beat noise. `mise run density -- measure ...` reads `GET /api/metrics/steps` for a project and a time window and prints, per phase, the median and p90 in seconds: queue (pod created - step created), schedule (scheduled - pod created, the scale-up), boot (ready - scheduled, image pull plus Kata boot), first output (first output - ready) and total. It also prints the peak number of agent steps that held one node at once, from the overlap of each step's ready-to-finished span per node. Take one measurement before a change and one after, over comparable windows, then `compare --before A.json --after B.json` applies the benchmark gate's rule to each phase: lower is better, a median gain of at least 5% and a one-sided Mann-Whitney p below 0.05 keep the change. Compare windows with a like load.

`agents.prePull.enabled` adds a runc DaemonSet to the agent pool whose init containers pull the runner image and `agents.prePull.images`, so a Kata pod on a freshly scaled node finds its layers there. It carries no RBAC or token, requests 10m and 16Mi, and sits below sandboxes (PriorityClass -10, no preemption). The images pulled change with each deploy, which rolls the DaemonSet. Listed images need `/bin/sh`. Leave it off until a measurement shows the boot phase dominated by pulls.

## Previews of the factory (M7.1, D131)

`values-preview.yaml` is an overlay for a preview of the factory, applied over the profile of the cluster it runs on (`values-concrete.yaml` on Kapsule). A preview is a whole factory that lives for one check:
- **Storage:** `persistence.ephemeral` gives Postgres, Temporal, the registry, the Go module proxy and the filesystem object store an `emptyDir` each, sized like their claims, instead of claims.
- **No web UI:** `web.enabled: false`.
- **Small and serial:** one issue at a time, and agent and gate pods limited to 2Gi each (`docs/notes/m7.1-sizing.md`).

What differs per preview comes from the GitOps repository's ResourceSet:
- the agents' and builds' namespaces;
- the registry's NodePort;
- the repo and intake label (D132);
- scheduling on the agent pool;
- the provider, which is the production gateway (`llmGateway.providers[].apiBase`, which seeds the preview's provider table once, D166, with `llmGateway.egressTo` to reach it);
- the secrets.

The production factory admits the previews' gateways with `llmGateway.ingressFrom` (D133), and its verification pods reach the previews' APIs through an `agents.verify.stageEgress` entry with `namespaceLabels` (D136). `deploy/helm/chart_test.go` renders a preview beside production and checks that the two share no object or NodePort, and that the preview creates nothing cluster-scoped but its own namespaces.

## Reaching previews (M20.1, D219, D263)

A preview is opened at `https://<key>.<domain>`, one label under `previews.domain` (a wildcard DNS record and certificate; `*.xmischu.org` on Kapsule, through the tunnel). With `previews.domain` set (it needs `controlPlane.auth.publicURL`), the control plane serves a preview proxy on `previews.proxy.port` (8083) beside its API and the git proxy, and the chart adds Service `<release>-previews` to that port. The proxy admits a person only when they are signed in to Frankie with `project.view` in the preview's project (D187), and passes `X-Frankie-User` and `X-Frankie-Project` to the preview.

- **Kapsule:** cloudflared routes `*.xmischu.org` (a wildcard tunnel hostname and DNS record, set in Cloudflare) to `frankie-previews.frankie.svc:8083`; `frankie.xmischu.org` stays first and goes to the web UI. No ingress controller is needed.
- **A cluster with an ingress controller:** `previews.ingress.enabled` renders one wildcard Ingress (`*.<domain>`, class `traefik` by default, optional `tlsSecretName`) to the same Service. A gateway that proxies the hosts itself can instead ask `GET /api/previews/auth` (Traefik ForwardAuth, `authResponseHeaders: X-Frankie-User, X-Frankie-Project`); the handshake's callback path must still reach the proxy's Service, which alone redeems a ticket.
- **Upstreams:** `previews.upstreams` lists the hosts a preview's upstream may be (patterns where `*` is any run of characters: `goodreads-previews.stages.svc.cluster.local`, `*.frankie-pr-*.svc.cluster.local`). A preview's address comes from a preview stage's config, which a change request can reach, so the proxy connects only to these, and never to a loopback, link-local (the node's metadata service), unspecified or multicast address whatever a name resolves to. The list is empty by default and allows none: every preview then answers an error page naming the setting. Add the entries when turning `previews.domain` on.
- **Network:** the control plane's pod has no NetworkPolicy, so it reaches preview upstreams as it does every other address; a deployment that adds a policy for it must allow the preview stage's upstreams (the `stages` namespace, a preview's namespace) and the port 8083 from the tunnel or ingress.
- **Cookies and framing:** the preview cookies and Frankie's session cookie are `__Host-` prefixed over HTTPS, so a sibling host cannot plant them (everyone signs in once after the upgrade that introduces the prefix). Frankie's responses forbid framing; a gateway that does its own forward-auth routes `/_frankie/callback` of the preview hosts to the proxy's Service, since forward-auth does not redeem the handshake's ticket.
- **Limits:** the proxy runs in the control plane's process, so a preview's traffic shares its CPU and memory. A preview's upstream is refused when it is a loopback, link-local or unspecified address.

## Dropped or deferred in the concrete profile

| Dropped or deferred | In the concrete profile instead |
|---|---|
| NATS | Stream events through Postgres LISTEN/NOTIFY, or in-process |
| Observability stack | Temporal UI, the factory's run view and kubectl logs; a small VictoriaMetrics later for metrics |
| Dependency proxies / Nexus | Egress to public registries, plus per-repo cache volumes |
| Separate BuildKit service | Build toolchain images rarely, as a one-off Job |
| Preview environments | At most one at a time, or off until later |
| Harbor / Zot registry | Plain registry:2 |

## Laptop host checklist

- [ ] **Virtualization for Kata**: enable VT-x / AMD-V in the BIOS and check that `/dev/kvm` exists.
- [ ] **Sleep and power**: no sleep on lid close; power profile always on; the battery acts as a UPS.
- [ ] **Disk**: SSD with at least 200 GB free.
- [ ] **Image garbage collection**: set kubelet image GC thresholds so the disk does not fill.
- [ ] **Thermals**: keep it ventilated; do not give one agent all 4 cores.
- [ ] **Remote access**: Tailscale or similar, to watch agents and approve gates from elsewhere.
- [ ] **AppArmor signal fix** on Ubuntu 26.04+: install `deploy/host/sysctl.d/99-frankie-apparmor.conf` (D28, `deploy/host/README.md`).
- [ ] **Concurrency settings**: `maxConcurrentIssues = 1`; run reviewers sequentially.

## Profile-driven requirements

- **FR-PR-1** Interfaces (event bus, registry client, dependency proxy config) are abstracted so a profile swaps implementations by Helm value.
- **FR-PR-2** The platform must start and pass the M1 acceptance test on the concrete profile within the memory budget above.
- **FR-PR-3** Resource requests/limits for platform and pod types are Helm values with the concrete-profile numbers as the documented baseline.
