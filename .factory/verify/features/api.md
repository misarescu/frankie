# The API

Why it matters: scripts, the CLI and personal API tokens drive the factory
through its HTTP API; a broken API stops that automation even when every page
loads.

All requests go to the target URL with `curl -s`. Keep the session cookie in
a file (`-c` to store it, `-b` to send it). Use the password only inside the
request body; never print it.

## Journey: read the factory over the API

1. `GET /api/projects` without signing in.
   Expected: status 401.
2. Sign in: `POST /api/auth/login` with `Content-Type: application/json` and
   the body `{"username": "<STAGING_USER>", "password": "<STAGING_PASSWORD>"}`
   built from the two variables, storing the cookie.
   Expected: status 200.
3. `GET /api/auth/me` with the cookie.
   Expected: status 200 and a JSON object with `admin` true and a `user`
   naming the signed-in account.
4. `GET /api/version` with the cookie.
   Expected: `{"version": "<commit>"}`, a full 40-character commit SHA.
5. `GET /api/projects` with the cookie.
   Expected: a JSON list with a project whose key prefix is `stgdum`, on the
   repository `misarescu/frankie-dummy`.
6. `GET /api/issues?project=misarescu/frankie-dummy` with the cookie, then
   `GET /api/issues/<key>` for the first issue in the list.
   Expected: a JSON list of issues whose keys start with `stgdum-`, and the
   single issue with that key, its `status`, and a `source_ref` that is a
   https://github.com/misarescu/frankie-dummy/issues/ URL.
