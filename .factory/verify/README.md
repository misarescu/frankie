# Frankie's Verify map

What a Verify run (D217) walks on Frankie staging: a whole Frankie factory on the
homelab, deployed from each commit of misarescu/frankie that merges, with one
project, `stgdum`, on the `e2e/staging` branch of misarescu/frankie-dummy.

## Signing in

The web UI opens on a sign-in page. Sign in with the username in
`STAGING_USER` and the password in `STAGING_PASSWORD`. `DUMMY_GITHUB_TOKEN`
reads the project's GitHub issues (see Data). The account is an
administrator of the staging deployment.

## Data

- Safe to create: issues in project `stgdum` whose title starts with
  `Verify journey`. Cancel each one you create before you finish; canceling
  closes its GitHub issue.
- Do not start an issue (no agent runs), approve or reject anything in the
  approvals inbox, change settings, connections, providers, roles or users,
  or touch issues you did not create.
- GitHub: the project's issues live in misarescu/frankie-dummy, a private
  repository. Read one with
  `curl -s -H "Authorization: Bearer $DUMMY_GITHUB_TOKEN" https://api.github.com/repos/misarescu/frankie-dummy/issues/<number>`;
  `state` is `open` or `closed`. Use the token only to read issues. Do not
  browse github.com, and never print the token.

## API

The same factory answers on `/api/` at the target URL; `features/api.md`
reads it with `curl` and only reads.

## Pages

The sidebar holds the project button, search and the account menu. Project
pages: Board (lanes Ready, Running, In queue, Merged), Backlog, Queue,
Releases, Verify, Settings. Settings (the gear at the foot of the sidebar)
holds account, users, connections, providers and roles.
