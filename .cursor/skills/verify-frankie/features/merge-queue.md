# Merge queue

`/projects/<prefix>/queue` shows a project's merge queue (D156): each change request waiting to merge in the order it merges, with its issue, a link to the change request, and what the queue is doing with it or waiting on (updating the branch, re-running a gate, waiting for the repo's CI, merging) and since when. The first entry is the one being worked on; the others read `Waiting for the entries ahead` and the time they joined.

## Sub-features

- `queue-list` table (cards at phone width): position chip, issue link with title, change request link `#<n>` and short commit, what it is doing and since when.
- `queue-ci-checks` while an entry waits for the repo's CI, a summary `<n> of <m> checks passed` and one chip per check (name and state), read from the provider; not in the seed.
- `queue-empty` `The merge queue is empty` for a project whose queue has nothing (`/projects/oth/queue`).
- `queue-unknown-project` `No project "<prefix>"` for a prefix no project has.

## How to get to it (user POV)

- `Merge queue` in the sidebar, or the Cmd-K palette.
- `/projects/<prefix>/queue`; picking another project in the switcher keeps the page.

## Driving it with browser.mjs

Preconditions: fresh launch and signed in (`../SKILL.md`). Seeded in `verify/demo`: `vfy-17` first, its `enqueue-update` and `enqueue-checks` steps done and `enqueue-ci` running (the repo's CI), then `vfy-19` and `vfy-20` waiting, ordered by when their change requests (#17, #19, #20) were opened.

- **List.** `$B goto /projects/vfy/queue`; `$B expect --role heading --name "Merge queue"`; `$B expect --in-row vfy-17 --text "Waiting for the repo's CI"`; `$B expect --in-row vfy-19 --text "Waiting for the entries ahead"`; `$B expect --in-row vfy-20 --role link --name "#20 (opens the change request)"`. From the sidebar: `$B click --role link --name "Merge queue"`.
- **Empty and unknown.** `$B goto /projects/oth/queue`; `$B expect --text "The merge queue is empty"`; `$B goto /projects/nope/queue`; `$B expect --text 'No project "nope"'`.
- **Walk.** A paths file with the three pages above and `"present"` texts, run with `node $S/walk.mjs "$UI" paths.json --out "$EVIDENCE_DIR/merge-queue/walk"`: both viewports and both themes.
- **Proof.** Screenshots under `$EVIDENCE_DIR/merge-queue/` and `curl -s -H "Authorization: Bearer $API_TOKEN" $API/api/projects/vfy/merge-queue` (`state`, `step`, `since` and `position` of each entry; `source` is `database` here).

## Gotchas

- There is no Temporal behind this instance, so the page reads the queue from the change requests Postgres records (`source: database`, said on the page) and the entry order is the order the change requests were opened. On the factory the queue workflow answers (`source: workflow`) and the page does not say so.
- The checks of a running CI wait come from the git provider; this instance has none, so the entry shows no check chips.
- The page refetches every 5 s; an entry that merges leaves the list on the next read.
