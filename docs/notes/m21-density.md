# M21 density measurements (D277)

The tools are built (`mise run density`, chart `agents.prePull`); the measurements are taken on the live cluster and recorded here.

## Procedure

1. Token: create a personal API token (Settings > Account) and keep it in a file outside the repository.
2. Baseline, with the current deployment and a normal load (at least 20 agent steps, from a window that includes scale-ups):

   ```
   mise run density -- measure --url https://frankie.xmischu.org --token-file ~/.frk-token \
     --project frk --since 2026-12-08T00:00:00Z --until 2026-12-09T00:00:00Z --out before.json
   ```

3. Make one density change (for example `agents.prePull.enabled: true` in frankie-cd), let it run a comparable load, measure again with `--out after.json`.
4. `mise run density -- compare --before before.json --after after.json`. Keep the change only for a phase that prints `keep`; an unchanged phase prints `not kept` with its p.

## Results (Goodreads-Clone on Kapsule, 2026-12-06)

### Organic load, before and after sizing

The first sizes were applied at about 20:35 UTC from the suggestions on gc's settings (13 to 14 samples each): `code-reviewer` 300m / 1 / 512Mi and `triage` 200m / 1 / 512Mi. `coder` kept the chart's size, since its suggestion (1200m request) would raise its CPU request and lower density.

| phase | 17:00-20:36 UTC (n 47) | 20:36-22:05 UTC (n 16) |
|---|---|---|
| queue | 5.9 s (p90 741 s) | 6.1 s |
| boot | 6.0 s (p90 87 s) | 5.0 s |
| first output | 12.6 s | 11.0 s |
| total | 28.0 s (p90 827 s) | 21.9 s |
| peak steps on a node | 3 | 2 |

`compare` kept boot, first output and total, but the two windows are not alike: the first had about ten issues in flight and node scale-ups, the second ran two issues on one warm node, and only 3 of its 16 steps belonged to a resized role. Nothing is concluded from it. The p90 queue of 741 s was the autoscaler adding nodes.

### Triage bursts, one warm node

Eight throwaway Goodreads-Clone issues started at once with `triage: confirm`, each stopping at its pick (about 30 s of triage), then canceled. Each run started with one warm agent node (POP2-4C-16G, 3.8 CPU and 14 GiB allocatable) and no agent pods.

| run | triage size | issues | peak triage steps on a node | nodes added |
|---|---|---|---|---|
| A | chart default (reviewer) | gc-133..gc-140 | 3 | 2 |
| B | 512Mi set, not applied (D279) | gc-141..gc-148 | 3 | 2 |
| C | 512Mi applied (Kapsule `7c854e1`) | gc-149..gc-156 | 5 | 1 |

Run B found the bug fixed in D279: only `Interpret` took a project's sizes, so the triage pods kept the reviewer size and the scheduler reported insufficient memory at three. With B's size not applied, A and B are two samples of the same configuration. C ran after a warm-up issue (gc-157) brought a node up, as A and B had one.

`compare --before AB.json --after C.json` (triage steps only):

| phase | before (n 16) | after (n 8) | gain | p | verdict |
|---|---|---|---|---|---|
| queue | 2.6 s | 2.8 s | -6.8% | 0.74 | not kept |
| schedule | 29.0 s | 6.5 s | 77.6% | 0.040 | keep |
| boot | 5.0 s | 6.0 s | -20.0% | 0.99 | not kept |
| first output | 12.8 s | 14.4 s | -12.2% | 0.96 | not kept |
| total | 50.8 s | 34.8 s | 31.5% | 0.12 | not kept (noise) |

Kept: per-role sizes from the suggestions. They cut the wait for a node by three quarters and fit five triage steps on a node instead of three, with one scale-up instead of two. Total startup is lower but within noise at eight steps. Boot and first output rose slightly as more VMs shared a node's CPU. A triage pod peaked at 270-315 MiB, so 512Mi leaves room; with the 512Mi guest headroom and Kata's 1Gi overhead it still reserves 2Gi, and pods tearing down hold theirs for a few seconds, which is why five rather than seven shared a node.

### Pre-pull

Not turned on. Boot (pod scheduled to ready, which holds the image pull) had a median of 5 to 6 s in every window; the slow starts were waits for a node. A DaemonSet on a fresh node pulls at the same moment as the pod that triggered the scale-up, so it would not shorten that wait.
