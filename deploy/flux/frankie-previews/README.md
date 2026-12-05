# Frankie's light preview (M20.1, D266)

One seeded Frankie UI per Frankie change request: web, control plane and Postgres (emptyDir), with the
seed in `deploy/seed/frankie-preview` baked into the control plane image at `/seed`. No Temporal, agents,
model gateway or builds. The control plane runs `auth.previewUser`: every request is the seeded `preview`
administrator, shown under the name in the `X-Frankie-User` header the preview proxy sets.

- `resourceset.yaml` is a Flux Operator ResourceSet; entries are `{changeRequest, tag, sha, slot, key, hosts}`
  (`slot` and `hosts` are unused here). `inputs.yaml` is empty; Frankie's flux-preview driver writes it.
- Per entry, namespace `frankie-pr-<n>` (Pod Security restricted) with Services `frankie-web:3000` and
  `frankie-controlplane:8080`; about 320Mi requested, 640Mi limit, on pool `frankie-control-plane`.
- Only namespace `frankie` (the preview proxy) reaches web; only web reaches the control plane. Upstream for the
  proxy and the version URL: `http://frankie-web.frankie-pr-<n>.svc.cluster.local:3000` (`/api/version`).
- Kapsule runs it from the `frankie-previews` branch of this repository (directory `previews/`, a copy of this one), which
  the flux-preview driver commits to; frankie-cd applies it as restricted accounts (`applier`, `deployer` in namespace
  `frankie-previews`), so the ResourceSet must keep `serviceAccountName: deployer`.
