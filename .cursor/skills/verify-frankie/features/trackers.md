# Issue trackers

Administrators manage Jira Cloud and Linear connections on `/settings/trackers` (M19, D213, D237) and pick one per project in the project's settings. Tokens and OAuth client secrets are encrypted at rest (`FRANKIE_CREDENTIALS_KEY`) and never returned by the API.

## Sub-features

- Connections (`/settings/trackers`, admin only): a card per connection with its kind, authentication (API token or OAuth), state (`Connected`, `Not connected`, `Needs authorization`), who it acts as, the credential's hint, its webhook state and how many projects use it. New tracker, edit (name, Jira site and email, rotate the token), test, delete (a confirmation window; one a project names is blocked, and the API answers 409).
- OAuth apps (same page): Jira and Linear each show their registration, the client ID and the exact redirect URL to enter at the tracker (`<public URL>/api/trackers/oauth/callback`, D232). Register or change an app in a window; the secret is write-only. An OAuth connection's Connect button is a link to `/api/trackers/{id}/oauth/start`, disabled with a reason until the kind's app is registered and the control plane has a connector.
- A project's tracker (`/projects/{project}/settings`, card `Issue tracker`): the primary repository's host (the default), or a tracker connection with a scope (a Jira project or a Linear team; a list when the connector can read them, else typed) and an optional filter (JQL on Jira, an IssueFilter as JSON on Linear). Saved through `PUT /api/projects/{project}/tracker`; only an administrator edits it. A project that has issues can change its filter and nothing else (D231), and a connection's scope belongs to one project.
- A Linear OAuth connection's webhook (D241): Linear grants the scope that creates webhooks only to a user, so the card has no Register webhooks button and shows `Set up in Linear` until a signing secret is saved. The card then shows the webhook URL to set on the OAuth app in Linear (`<webhooks.publicURL>/hooks/<connection id>`; without `webhooks.publicURL` it says to set it) and a `Signing secret` field with `Save secret` (`PUT /api/trackers/{id}/webhook-secret`, write-only); afterwards the status reads `Set in Linear`.
- Not verifiable here: the control plane has the Jira and Linear connectors, but this instance reaches neither tracker, so Test, the scope list, Connect and the OAuth round trip against a real tracker are not exercised. The API tests drive the flow against a fake connector and token endpoint (`internal/api/trackers_test.go`, `internal/trackerconn`).

## Driving it

`flows/trackers.json` runs once per instance (desktop, light; set `SUFFIX` to 4 letters or digits): empty state, a Linear connection, a Jira OAuth connection, registering the Jira app, a project with issues refused a tracker, a fresh project taking one, a bad filter refused, and deleting (blocked, then allowed). `m18-pages.json` walks `/settings/trackers` and `/settings/trackers?error=denied` in both viewports and themes.

```bash
SUFFIX=ab12 mise exec -- $S/run-flows.sh $S/../flows/trackers.json
```
