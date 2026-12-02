# Settings > Projects

An administrator sees every project with its repositories in merge order and its issues, renames one, and deletes one whose work is done (D183). Key prefixes never change.

## Sub-features

- List (`/settings/projects`, admin only): key prefix, name, repositories in order with the primary marked, issues as `N open of M`, a Settings link to `/projects/<prefix>/settings`.
- Rename: the pencil opens a dialog; the key prefix stays; an empty name or another project's name is refused; the change shows in the project's settings history.
- Delete: the trash opens a dialog that asks the API what would go (`GET /api/projects/<prefix>/deletion`). While an issue is not merged/released/failed/canceled, or a run, open change request, change set or release is in progress, it lists what blocks and the Delete button is disabled (the seeded `vfy` has all of them). Otherwise it says what is deleted and that the repositories stay registered.
- Role: non-admins see an access-denied message and get 403 on the three routes.

## How to get to it

Sidebar `Settings` > `Projects`, sidebar footer `Account menu` > `Projects`, Cmd-K `Settings · Projects`, or `/settings/projects`.

## Driving it

`flows/settings-projects.json` (needs `SUFFIX`, 4 letters or digits) registers a scratch repository as a project of its own, renames it, deletes it, then removes the repository; it cleans up after itself, so it runs in every viewport and theme with one `SUFFIX`:

```bash
SUFFIX=ab12 mise exec -- $S/run-flows.sh $S/../flows/settings-projects.json
```

Screenshots per viewport and theme: `listed`, `blocked` (the seeded `vfy` cannot be deleted), `rename`, `delete`. Not verified here: a delete with history (a merged issue's runs and releases) needs Temporal-made rows; the store test `TestDeleteProjectPurgesHistory` covers it.
