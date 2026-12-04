# Backlog

`/projects/<prefix>/backlog` (D225, D227) lists a project's drafts that do the work themselves (not parents, whatever their type label, D214): key, title, labels, `spec written` or `no spec`, and age in days, sortable by key, title, spec and age (each column header is a button; `aria-sort` says the order). `Search drafts` (key, title or label) and `Spec` (`Any spec`, `No spec`, `Spec written`) narrow them; `<n> drafts · showing <m>` counts both. `New draft` opens the board's `New issue` dialog. The sidebar's `Backlog` and the board's `<n> drafts in backlog` link here; at phone width the tab bar keeps `Board` current.

## Sub-features

- `backlog-ready` select drafts (`Select <key>`, or `Select all drafts`) and `Mark ready (<n>)` (needs `specs.edit`): their specs are approved as written by the signed-in person and they become ready; the notice says `Marked ready: <keys>.`
- `backlog-merge` `Merge duplicates (<n>)` (two or more, `issues.run`) confirms `Merge <n> drafts?`, keeps the oldest and cancels the others with `Duplicate of <key> (<title>), merged from the backlog.`; the kept issue gets one comment at the git host listing each duplicate's text (`GET $FAKE_GH/_control/state`). The notice says `Merged <keys> into <key>.`
- `backlog-archive` `Archive (<n>)` (`issues.run`) confirms `Archive <key>?` and cancels the drafts with `Archived from the backlog.`; the notice says `Archived <keys>.`
- `backlog-refused` an issue that stopped being a draft refuses the lot with 409 (`Nothing changed: <reason>`), and nothing changes.
- `backlog-empty` `No drafts` when a project has none (`/projects/oth/backlog` after its drafts are gone).

## Driving it with browser.mjs

Seed: drafts `vfy-18`, `vfy-23`, `vfy-24`, `vfy-27`..`vfy-31` (the epics `vfy-27`..`vfy-29` have no sub-issues, so since D214 they are listed like any leaf). `vfy-30` and `vfy-31` are the split flows' stories, so act on them only after those flows ran, or on a fresh launch. `E=$EVIDENCE_DIR/backlog`.

- `$B goto /projects/vfy/backlog`; `$B expect --role heading --name Backlog`; `$B expect --role region --name "Drafts table"`.
- Mark ready: `$B check --role checkbox --name "Select vfy-23"`; `$B click --role button --name "Mark ready (1)"`; `$B expect --text "Marked ready: vfy-23."`; `$S/frankie-verify sql "select status, spec_approved_by from issues where key='vfy-23'"` is `ready|verifier`.
- Merge: tick `vfy-24` and `vfy-31`; `$B click --role button --name "Merge duplicates (2)"`; `$B expect --role alertdialog --name "Merge 2 drafts?"`; `$B click --role button --name Merge --exact`; `$B expect --text "Merged vfy-31 into vfy-24."`; `sql` shows vfy-31 `canceled` with the duplicate reason; the fake GitHub's issue 102 has the comment.
- Archive: tick `vfy-18`; `Archive (1)`, then `Archive` in the dialog; `$B expect --text "Archived vfy-18."`.
