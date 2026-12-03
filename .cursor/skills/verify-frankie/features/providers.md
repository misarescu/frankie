# Model providers

Administrators set the model providers agents run on, their API keys and the models they serve, on `/settings/providers` (M14, D166, D170). The key is write-only: the API says `has_key` and never returns it. Everyone signed in can read the page; only an administrator sees Add, Edit and Delete (D146).

## Sub-features

- Provider list (`/settings/providers`, all roles): a card per provider with its name, kind (Anthropic, OpenAI, OpenRouter, Gemini), API base, `Key set` badge, each model variant by its label (`Claude Sonnet 4.5 - High, 1M`) and `<kind>/<variant id>` with its price per MTok and the catalog it came from (or `no price: budgets do not apply` on a row from before catalogs) and who last changed it.
- Add and edit (admin): dialog with Kind (fixed on edit), Name, API base, a password API key and the model picker (D170): `Load models` reads the provider's own list with the typed key (editing loads it with the stored key as the dialog opens), a searchable checklist shows each model with its catalog price or a `no price` badge, `Another model id` + `Look up price` adds an id the list lacks if a catalog prices it, and each picked model has `Reasoning` and `Context window` selects offering only what the model supports, a read-only price with its source, `+` for another effort or window of the same model and `x` to remove. No price is typed. Editing shows `Key set, leave empty to keep`; typing a key rotates it. A picked model no catalog prices is refused in the dialog with the reason; a bad form is refused with the reason.
- Gateway state after a save or delete: a banner says whether the gateway serves the models and shows `gateway_error` when it could not sync. The save stands either way. In verify there is no gateway, so every save reads `saved, gateway not updated` with `providers: the gateway is not configured`; that is the expected state here, not a failure.
- Delete (admin): confirm dialog. A provider that serves the platform default model (`agent.model`) answers 409 and the dialog shows the reason.
- Role enforcement: viewers and members get the read-only page with `Only an administrator can add, change or remove providers.`; the write endpoints answer 403.

## Fake provider for the model list

`scripts/fake-provider.mjs <port>` serves the model lists of a provider (OpenRouter's shape at `/models`, Anthropic's at `/v1/models`, key `sk-fake-good`, any other key answers 401), so no real key or money is involved. Start it, add a provider with API base `http://127.0.0.1:<port>`, and `Load models`. A save prices each model again from the catalogs: here that is OpenRouter's public list (needs the network; the gateway's cost map is not running), which is why the fake lists real ids and two (`acme/router`, `claude-brand-new`) that no catalog prices, to show the refusal.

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
  -d '{"username":"viewer1","display_name":"Viewer One","email":"v@example.com","admin":false,"projects":[{"project":"vfy","role":"viewer"}],"password":"viewer-pass-12345"}' $API/api/users
# sign in as admin (auth.md), then:
$B goto /settings/providers
$B expect --text "No model providers yet"
(node $S/fake-provider.mjs 18940 &)                 # the provider's model list, no real key
# 1. add with a key, picking models from the provider's list
$B click --role button --name "Add provider" --nth 0
$B fill --label "Name" --value "Anthropic"
$B fill --label "API base (optional)" --value "http://127.0.0.1:18940"
$B fill --label "API key" --value "sk-fake-bad"
$B click --role button --name "Load models"
$B expect --text "rejected the API key"            # the provider's 401, without the key
$B fill --label "API key" --value "sk-fake-good"
$B click --role button --name "Load models"
$B expect --text "Claude Sonnet 4.5"
$B check --role checkbox --name "Use Claude Brand New"
$B click --role button --name "Add provider"
$B expect --text "No catalog has a price for claude-brand-new"   # refused, nothing saved
$B click --role button --name "Remove Claude Brand New"
$B check --role checkbox --name "Use Claude Sonnet 4.5"
$B select --label "Reasoning of Claude Sonnet 4.5" --value high
$B select --label "Context window of Claude Sonnet 4.5 - High" --value 1000000   # only Anthropic offers 1M
$B fill --label "Another model id" --value "nope-model"
$B click --role button --name "Look up price"
$B expect --text "No catalog has a price for nope-model"
$B click --role button --name "Add provider"
$B expect --text "Added Anthropic: saved, gateway not updated"
$B expect --text "Claude Sonnet 4.5 - High, 1M"    # one entry per model and effort
$S/frankie-verify sql "$Q"                          # note key_md5
# 2. edit keeping the key: the list loads with the stored key; key_md5 must not change
$B click --role button --name "Edit Anthropic"
$B expect --placeholder "Key set, leave empty to keep"
$B expect --role checkbox --name "Use Claude Sonnet 4.5" --checked
$B select --label "Reasoning of Claude Sonnet 4.5 - High, 1M" --value low
$B click --role button --name "Save changes"
$B expect --text "Claude Sonnet 4.5 - Low, 1M"
$S/frankie-verify sql "select model_id, upstream_id, reasoning_effort, context_window, price_source from model_provider_models"
$S/frankie-verify sql "$Q"
# the role editor's model picker lists the variants by label
$B goto "/projects/vfy/workflows?role=coder"; $B text --label Model --exact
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
- The variant ids are unique across providers; a second provider cannot reuse an id.
- The seeded `agent.model` is `anthropic/claude-sonnet-4-5`, the variant at the default effort and window. A provider that serves it cannot drop it (409 `is the platform's default model`): keep that variant picked (effort and window `Default`) when editing such a provider.
- A 1M variant is priced at the long-prompt rate where the gateway's cost map has one; OpenRouter's list has none, so here it shows the base price.
