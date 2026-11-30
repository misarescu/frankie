# Model providers

Administrators set the model providers agents run on, and their API keys, on `/settings/providers` (M14, D166). The key is write-only: the API says `has_key` and never returns it. Everyone signed in can read the page; only an administrator sees Add, Edit and Delete (D146).

## Sub-features

- Provider list (`/settings/providers`, all roles): a card per provider with its name, kind (Anthropic, OpenAI, OpenRouter, Gemini), API base, `Key set` badge, each model as `<kind>/<id>` with its prices per MTok (or `no price: budgets do not apply`) and who last changed it.
- Add and edit (admin): dialog with Kind (fixed on edit), Name, API base, a password API key and model rows (id, input and output USD per MTok). Editing shows `Key set, leave empty to keep`; typing a key rotates it. Prices are both or neither; a bad form is refused in the dialog with the reason.
- Gateway state after a save or delete: a banner says whether the gateway serves the models and shows `gateway_error` when it could not sync. The save stands either way. In verify there is no gateway, so every save reads `saved, gateway not updated` with `providers: the gateway is not configured`; that is the expected state here, not a failure.
- Delete (admin): confirm dialog. A provider that serves the platform default model (`agent.model`) answers 409 and the dialog shows the reason.
- Role enforcement: viewers and members get the read-only page with `Only an administrator can add, change or remove providers.`; the write endpoints answer 403.

## How to get to it (user POV)

- Sidebar `Settings` > `Model providers` (every role), the sidebar footer `Account menu` > `Model providers`, Cmd-K `Settings · Model providers`, or the URL `/settings/providers`.

## Driving it with browser.mjs

Launch sets `agent.model` to `anthropic/claude-sonnet-4-5` in its config, so a provider serving that model cannot be deleted. Run under `bash`.

```bash
S=.cursor/skills/verify-frankie/scripts; eval "$($S/frankie-verify env)"; B="node $S/browser.mjs"
export FRANKIE_VERIFY_FEATURE=providers
Q="SELECT name, md5(api_key_sealed) AS key_md5, updated_by FROM model_providers ORDER BY name"
# make a viewer for the read-only check
curl -fsS -X POST -H "Authorization: Bearer $API_TOKEN" -H 'Content-Type: application/json' \
  -d '{"username":"viewer1","display_name":"Viewer One","email":"v@example.com","role":"viewer","password":"viewer-pass-12345"}' $API/api/users
# sign in as admin (auth.md), then:
$B goto /settings/providers
$B expect --text "No model providers yet"
# 1. add with a key
$B click --role button --name "Add provider" --nth 0
$B fill --label "Name" --value "Anthropic"
$B fill --label "API key" --value "sk-ant-verify-one"
$B fill --label "Model 1 id" --value "claude-sonnet-4-5"
$B fill --label "Model 1 input USD per MTok" --value "3"
$B fill --label "Model 1 output USD per MTok" --value "15"
$B click --role button --name "Add provider"
$B expect --text "Added Anthropic: saved, gateway not updated"
$S/frankie-verify sql "$Q"                          # note key_md5
# 2. edit keeping the key: key_md5 must not change
$B click --role button --name "Edit Anthropic"
$B expect --placeholder "Key set, leave empty to keep"
$B fill --label "Model 1 input USD per MTok" --value "2.5"
$B click --role button --name "Save changes"
$B expect --text "in \$2.5 / out \$15 per MTok"
$S/frankie-verify sql "$Q"
# 3. rotate: key_md5 must change, and the API never echoes a key
$B click --role button --name "Edit Anthropic"
$B fill --label "API key" --value "sk-ant-verify-rotated"
$B click --role button --name "Save changes"
$S/frankie-verify sql "$Q"
curl -fsS -H "Authorization: Bearer $API_TOKEN" $API/api/providers | grep -c "sk-"   # 0
# 4. delete: the default model's provider is refused, any other goes
$B click --role button --name "Delete Anthropic"
$B click --role button --name "Delete provider"
$B expect --text "is the platform's default model"
# viewer: sign out, sign in as viewer1, then
$B goto /settings/providers
$B expect --text "Only an administrator can add, change or remove providers."
$B expect --role button --name "Add provider" --absent
```

`walk.mjs` takes `"auth": {"username": ..., "password": ...}` per path, so one paths file can walk the page as admin and as `viewer1` in both viewports and themes.

## Gotchas

- Nothing registers with a gateway here, so `gateway_synced` is always false. Registration itself is not verified by this skill.
- The first `Add provider` button on an empty page is the header's, the empty state has a second; with the dialog open only the dialog's submit is reachable by role, so drop `--nth` for it.
- The model ids are unique across providers; a second provider cannot reuse an id.
