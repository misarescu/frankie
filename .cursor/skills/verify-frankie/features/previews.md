# Previews

`/projects/<prefix>/previews` lists a project's preview environments (M20.1, D219, D264): the environment of each open change request with the address people open, its status, what it runs, how long it has left, and for a member the buttons `Extend by <ttl>` and `Remove`; below, the queue of previews waiting for a place, with `Remove oldest` and `Leave queue`, and the latest removed ones with why. An issue's Overview shows `Open preview` (or the preview's state) next to each change request.

## Sub-features

- `previews-list` one card per preview that holds a place: key, status badge, `expires in <time>`, its addresses (a link once ready), change requests, heads (`(base)` for a repository the change does not touch, `(pending)` for one not yet deployed), last push.
- `previews-extend` `Extend by 3 days` (the stage's ttl, 72 h by default) moves the expiry to now plus the ttl; it never shortens it.
- `previews-remove` `Remove` asks in a window and evicts (reason `evicted`); the reconciler takes the environment down.
- `previews-queue` `Queue` section: position, key, change requests, since when; `Remove oldest (<key>)` on the first one evicts the preview pushed longest ago.
- `previews-removed` `Removed` section with the reason.
- `previews-viewer` a viewer sees everything and no buttons; `POST .../extend` and `.../remove` answer 403.
- `issue-preview` `Open preview` next to a change request on `/issues/<key>`.

## How to get to it (user POV)

- `Previews` in the sidebar, or the Cmd-K palette; `/projects/<prefix>/previews`; the issue page's `all previews`.

## Driving it with browser.mjs

Preconditions: fresh launch and signed in (`../SKILL.md`). Seeded by `scripts/seed-previews.sql` in `verify/demo`: `vfy-11` ready (entry points `vfy-11.xmischu.org` and `vfy-11-admin.xmischu.org`, `verify/api` at base), `vfy-17` failed (`image pull backoff`), `vfy-19` and `vfy-20` queued (positions 1 and 2), `vfy-15` removed (merged). Without a git host reachable the extension is 72 h.

- **List.** `$B goto /projects/vfy/previews`; `$B expect --role heading --name Previews`; `$B expect --in-section vfy-11 --text "ready"`; `$B expect --role link --name "vfy-11.xmischu.org"`; `$B expect --text "image pull backoff"`; `$B expect --text "api@1a2b3c4 (base)"`.
- **Queue.** `$B expect --text "Queue"`; `$B expect --role button --name "Remove oldest (vfy-17)"`.
- **Extend.** `$B click --role button --name "Extend by 3 days" --nth 0`; `$S/frankie-verify sql "select key, expires_at from previews order by key"` shows the later expiry.
- **Remove.** `$B click --role button --name "Remove" --nth 0`, confirm in the window; the sql shows `removing` and `evicted`.
- **Issue.** `$B goto /issues/vfy-11`; `$B expect --role link --name "Open preview"`.
- **API.** `curl -s -H "Authorization: Bearer $API_TOKEN" $API/api/projects/vfy/previews`.
