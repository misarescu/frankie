# Flags and project settings

`/projects/<prefix>/flags` lists a project's feature flags (M13, D159): the flag's key, who sees it (off, internal users, test pool, a percentage, everyone), the issue that named it, once it reaches everyone since when, and the issue that removes it once it stayed there (D163). `/projects/<prefix>/settings` is what a member changes about the project in the UI: how many days a flag stays at everyone before its cleanup issue opens (D154), with who changed it. The issue page names the issue's flag in its header.

## Sub-features

- `flags-list` table (cards at phone width): flag key, rollout badge, held reason when a step was rejected, issue link, `At everyone since`, `Cleanup`.
- `flags-cleanup` (D163) the `Cleanup` column (`Cleanup:` line on a phone card): `none yet`, `Opened, syncing` (a link to the provider's issue, opened but not yet synced) or the `Remove flag <key>` issue's key linking to its page.
- `flags-rollout` (D161) under the badge, the rollout's steps as a progress row (`Internal users`, `Test pool`, `25%`, `Everyone`; a person icon marks a step someone approves), a line `Waiting for a person to approve the rollout to <who>` with the link `Approve in the inbox` while a gate is open, and for a member the button `Resume rollout` (`Start rollout` for a flag never started) when the rollout is held or idle.
- `flags-empty` `No flags yet` for a project with flags on and none introduced; `This project does not use feature flags` for one that has them off and none (`/projects/oth/flags`).
- `settings-cleanup-days` the field `Days a flag stays at everyone before its cleanup issue opens`, with a sentence saying when the issue opens; Save is enabled once the value changed and is valid (0 to 365).
- `settings-changes` `Changes made here`: each change with the signed-in person and when.
- `settings-viewer` a viewer sees the value, a disabled field and `Your role here does not include editing the project settings.`
- `issue-flag` `flag <key>` in the issue header's first line.

## How to get to it (user POV)

- `Flags` and `Project settings` in the sidebar, or the Cmd-K palette.
- `/projects/<prefix>/flags`, `/projects/<prefix>/settings`; picking another project in the switcher keeps the page.
- An issue's flag shows on `/issues/<key>`.

## Driving it with browser.mjs

Preconditions: fresh launch and signed in (`../SKILL.md`). Seeded by `scripts/seed-flags.sql` in `verify/demo`: `new-search` (vfy-7, test pool, its rollout waiting at the gate to 25% of users), `shelf-v2` (vfy-9, everyone since three days ago, its cleanup issue opened on the provider as `https://github.com/verify/demo/issues/104` and not synced) and `dark-mode` (vfy-10, internal users, held: `the test pool step was rejected: accessibility review is open`); each keeps the rollout stage internal, test pool (no gate), 25%, full. `verify/demo` has flags.enabled off, so starting its other issues is not refused. `verify/other` has none.

- **List.** `$B goto /projects/vfy/flags`; `$B expect --role heading --name "Flags"`; `$B expect --in-row new-search --text "Test pool"`; `$B expect --in-row new-search --text "Waiting for a person to approve the rollout to 25% of users"`; `$B expect --in-row new-search --role link --name "Approve in the inbox"`; `$B expect --in-row dark-mode --role button --name "Resume rollout"` (`Resume rollout` answers `workflows are not running` here: no Temporal); `$B expect --in-row shelf-v2 --text "Everyone"`; `$B expect --in-row dark-mode --text "Held: the test pool step was rejected"`; `$B expect --in-row new-search --role link --name vfy-7`. Cleanup: `$B expect --in-row new-search --text "none yet"`; `$B expect --in-row shelf-v2 --role link --name "Opened, syncing"`. Empty: `$B goto /projects/oth/flags`; `$B expect --text "This project does not use feature flags"`.
- **Issue.** `$B goto /issues/vfy-7`; `$B expect --text "flag new-search"`. An issue without a flag shows none (`/issues/vfy-2`).
- **Settings.** `$B goto /projects/vfy/settings`; `$B expect --role heading --name "Project settings"`; `$B expect --label "Days a flag stays at everyone before its cleanup issue opens" --value 14`; `$B fill --label "Days a flag stays at everyone before its cleanup issue opens" --value 30`; `$B click --role button --name Save`; `$B expect --text "Flag cleanup changed from 14 days to 30 days by verifier"`. A value out of range disables Save and shows `At most 365 days.`
- **Side effect.** `$S/frankie-verify sql "select setting, old_value, new_value, changed_by from project_setting_changes"` shows the change with `verifier`; `curl -s -H "Authorization: Bearer $API_TOKEN" $API/api/projects/vfy/settings` and `.../flags` show the same.
- **Viewer.** Sign in as a viewer (`auth.md`), `$B goto /projects/vfy/settings`, `$B expect --label "Days a flag stays at everyone before its cleanup issue opens" --disabled`; `PUT /api/projects/vfy/settings` with the viewer's token answers 403.
- **Cleanup issue synced.** No seeded flag has a cleanup issue in Frankie (one would change the board's issue count). Prove it with a `walk.mjs` path on `/projects/vfy/flags` whose `mock` answers `/\\/api\\/projects\\/vfy\\/flags(\\?|$)/` with the real response, shelf-v2 given `"cleanup_issue_key": "vfy-25"` and no `cleanup_issue_ref`, `"present": [{"role": "link", "name": "vfy-25"}]` and `"absent": ["Opened, syncing"]`. Report that it used a mock.
- **Walk.** A paths file with `/projects/vfy/flags`, `/projects/oth/flags`, `/projects/vfy/settings` and `/issues/vfy-7`, with `"present"` texts, run with `node $S/walk.mjs "$UI" paths.json --out "$EVIDENCE_DIR/flags/walk"`: both viewports and both themes.

## Gotchas

- Nothing rolls a flag out here: there is no Temporal, so the rows come from the seed and the page only reads them. Deciding the rollout gate (`Approve` in the inbox) and `Resume rollout` need the workflow: they answer `workflows are not running`, which is the boundary of this stand-in, not a pass.
- At phone width the column is a `Cleanup: <value>` line, so a walk's exact `present` text `Cleanup` only matches the desktop header: check the values (`none yet`, `Opened, syncing`) instead.
- Nothing opens a cleanup issue here: that is a daily activity of the live factory; the column only reads the seeded or mocked reference.
- The flags page refetches every 10 s; the settings page does not poll.
- The settings are kept in Postgres, not in the repo's config, so a relaunch resets them to 14.
