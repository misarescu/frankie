# Project access and roles

A project is visible only to its members and to the deployment's administrators (D187). A role is a named set of permissions an administrator defines under Settings > Roles (D188); a person holds one role in each project they belong to, and the UI hides what that role does not allow while the API refuses it.

## Sub-features

- Settings > Roles (`/settings/roles`, admin only): the roles with their member counts, new role, edit (name, description, permission checkboxes from the API's catalogue, `See the project` locked on), delete (disabled for presets and for a role someone holds, with the reason).
- Users & invites (`/settings/users`): an administrator checkbox per person, each person's projects and roles, and `Access` (administrator and a role per project) on `Add user` and `Create invite`.
- Project settings > Members (`/projects/<prefix>/settings`, for `members.manage`): change a member's role, remove a member, add anyone with an account.
- Account (`/settings/account`): `Your projects` with the role in each and what it allows.
- Invite page (`/invite/<token>`): shows `Administrator` and each `<project>: <role>` the invite gives.
- Hidden projects: the project switcher, the board, runs, approvals, palette and every list show only the person's projects; `/projects/<other>/board` says `No project "<other>"` and `/issues/<other-1>` is refused by the API.
- Hidden actions, each by its own permission: `issues.run` (Start, Retry, Complete, Cancel, Stop, the lanes' Run and Stop, Start and Stop selected, the backlog's Merge duplicates and Archive), `issues.write` (New issue, Plan, Split, plan decisions), `specs.edit` (the backlog's Mark ready), `gates.changes` (an issue's gate), `gates.releases` (a release's or a flag rollout's gate, Resume rollout), `agents.interact` (answer, steer, abort), `workflows.edit`, `project.settings`, `members.manage`.

## How to get to it (user POV)

- Administrator: sidebar `Settings` > `Roles` and `Users`; `/projects/vfy/settings` for the members.
- Everyone else: `Account` in the sidebar; the Settings entries that need an administrator are not listed.
- Launch seeds the custom role `releaser-less` (everything except `gates.releases`, `workflows.edit`, `project.settings` and `members.manage`), `dan` (preset `member` in `vfy` only) and `rae` (`releaser-less` in `vfy` only). `frankie-verify env` prints `DAN_USER`, `DAN_PASSWORD`, `RAE_USER` and `RAE_PASSWORD`. Neither belongs to `oth`.

## Driving it with browser.mjs

```bash
S=.cursor/skills/verify-frankie/scripts
mise exec -- $S/run-flows.sh --access        # access-admin, access-member and access-custom-role, every viewport and theme
mise exec -- $S/run-flows.sh --viewports desktop --themes light .cursor/skills/verify-frankie/flows/access-member.json
```

- `access-admin`: `/settings/roles` lists the roles, `releaser-less` has `Decide release gates` unchecked and `See the project` locked on, a new role is created and deleted, `/settings/users` shows each person's access and the invite dialog its `Access` group, the switcher lists `vfy` and `oth`, the members list names dan and rae.
- `access-member` (dan): the switcher lists `vfy` only, `/projects/oth/board` and `/issues/oth-1` are refused, `/settings/roles` and `/settings/users` say an administrator is required and the sidebar lists neither, project settings has no Members section.
- `access-custom-role` (rae): in `/approvals?kind=gate` the issue's gate has `Approve` and the release and flag gates say `Your role here does not include deciding this gate`; no `Resume rollout`; the board still starts issues.
- By hand: sign in as dan (`/login`, `$DAN_USER`, `$DAN_PASSWORD`), `curl` with his session cookie `GET $API/api/projects` lists `vfy` only and `GET $API/api/issues/oth-1` answers 403 or 404. Changing a role's permissions in `/settings/roles` changes what rae sees on the next refresh (the role is read on every request).

## Gotchas

- Needs the backend of M15.2: launch posts `/api/roles` and `/api/users` with `admin` and `projects`, and stops with that message on an older control plane.
- Decisions that need Temporal still answer `workflows are not running`; the flows check which buttons are shown, not the decision.
- A release gate does not name its project, so the UI shows it to a person who holds `gates.releases` in any project; the API decides.
- `access-admin` creates and deletes `tmp-role`; a failed run can leave it behind (delete it in `/settings/roles`).
