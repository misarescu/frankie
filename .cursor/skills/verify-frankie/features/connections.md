# Git connections and repositories

Administrators manage git host connections (GitHub PAT or GitHub App, GitLab, Bitbucket) and tracked repositories on `/settings/connections` (M11). Credentials are encrypted at rest in Postgres using `FRANKIE_CREDENTIALS_KEY` and never returned by the API; repositories added or removed take effect immediately for projects, intake and the git proxy.

## Sub-features

- Connections list and CRUD (`/settings/connections`, admin only): view seeded Helm connection (`GitHub (migrated from Helm)`), add a new GitHub, GitLab or Bitbucket connection (with optional self-hosted host URL / API URL), edit metadata or rotate credentials, test a connection, and delete an unused connection (connections with repositories attached disable delete and return 409 from the API).
- Repositories list and CRUD (`/settings/connections`, admin only): view seeded repositories (`verify/demo`, `verify/other`), add a repository under any connection (with optional remote repository picker or manual `owner/repo` + issue key prefix + base branch), edit base branch or connection, and remove a repository (empty projects are cleaned up; projects with issues remain).
- A repository in several projects (D190): the Project column shows every project's key; Add repository with a path that is registered already (and a project chosen) links it to that project as a member instead of registering it again; the project's settings and Settings > Projects say where else each repository is ("Also in ..."); the delete confirmation names every project. `flows/shared-repository.json` drives it (desktop and phone, light and dark; it leaves `verify/other` linked to `oth` only, as it found it).
- Role enforcement: non-admins see an access-denied message on `/settings/connections` and get 403 on `/api/connections` and `/api/repositories`.

## How to get to it (user POV)

- Signed in as admin: sidebar `Settings` > `Git connections`, or sidebar footer `Account menu` > `Git connections`, or Cmd-K palette `Settings · Git connections`, or direct URL `/settings/connections`.

## Driving it with browser.mjs

```bash
export FRANKIE_VERIFY_FEATURE=connections
eval "$($S/frankie-verify env)"
B="node $S/browser.mjs"

# Sign in as admin first (see auth.md)
$B goto /settings/connections
$B expect --text "Git connections"
$B expect --text "verify/demo"

# 1. Add a GitLab connection
node $S/browser.mjs click --role button --name "Add connection"
node $S/browser.mjs fill --label "Name" --value "GitLab Demo"
node $S/browser.mjs select --label "Provider" --value "gitlab"
node $S/browser.mjs fill --label "Access token" --value "glpat-verify-demo-token"
node $S/browser.mjs click --role button --name "Add connection"
node $S/browser.mjs expect --text "GitLab Demo"

# 2. Add a repository under the GitLab connection
node $S/browser.mjs click --role button --name "Add repository"
CONN_ID="$(curl -fsS -H "Authorization: Bearer $API_TOKEN" "$API/api/connections" | node -e 'const d = JSON.parse(require("fs").readFileSync(0,"utf8")); console.log(d.find(c=>c.name==="GitLab Demo").id)')"
node $S/browser.mjs select --label "Connection" --value "$CONN_ID"
node $S/browser.mjs fill --label "Repository path" --value "acme/gitlab-demo"
node $S/browser.mjs fill --label "Key prefix" --value "gld"
node $S/browser.mjs click --role button --name "Add repository"
node $S/browser.mjs expect --text "acme/gitlab-demo"

# 3. Verify persistence in Postgres and API (no credential leaked)
$S/frankie-verify sql "SELECT name, provider, credential_hint FROM git_connections ORDER BY name"
curl -fsS -H "Authorization: Bearer $API_TOKEN" "$API/api/connections" | grep -qv "glpat-verify-demo-token"
curl -fsS -H "Authorization: Bearer $API_TOKEN" "$API/api/projects" | grep -q "acme/gitlab-demo"

# 4. Remove the added repository and connection: each opens a confirmation (D181) that names what is affected;
#    a repository whose project has issues also asks for its full name
node $S/browser.mjs click --role button --name "Remove acme/gitlab-demo"
node $S/browser.mjs expect --role alertdialog --name "Delete acme/gitlab-demo?"
node $S/browser.mjs click --role button --name "Delete repository"
node $S/browser.mjs expect --text "acme/gitlab-demo" --absent
node $S/browser.mjs click --role button --name "Delete GitLab Demo"
node $S/browser.mjs click --role button --name "Delete connection"
node $S/browser.mjs expect --text "deleted repository acme/gitlab-demo"   # under Recent changes
node $S/browser.mjs expect --text "GitLab Demo" --absent
```

## Gotchas

- `frankie-verify` launches the control plane with `FRANKIE_CREDENTIALS_KEY` set and `verify/demo` + `verify/other` in `config.json`, so the first launch exercises one-time Helm seeding (`GitHub (migrated from Helm)`).
- Live provider calls (`Test` and `Browse repositories`) against `example.invalid` or placeholder tokens fail with a provider error, which the UI surfaces inline; real provider verification requires valid credentials or an `httptest` mock.
- Webhook delivery freshness: a connection with a webhook secret shows `Receiving · N min ago` (the receiver last accepted a delivery that reported something Frankie uses) or `No deliveries in 7 days`; a repository shows `Last event N min ago`. Seed `webhook_deliveries` rows (with `repo`) and a `webhook_secret_ciphertext` through `docker exec ... psql` to see them.
