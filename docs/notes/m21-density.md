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

## Results

None yet.
