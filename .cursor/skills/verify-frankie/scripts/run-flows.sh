#!/usr/bin/env bash
# run-flows.sh: run scripted flows (walk.mjs --flow) against the running verification instance.
#
#   mise exec -- .cursor/skills/verify-frankie/scripts/run-flows.sh [--viewports desktop,phone] [--themes light,dark] <flow.json>...
#   mise exec -- .cursor/skills/verify-frankie/scripts/run-flows.sh --workflows       # the Workflows editor's flows
#   mise exec -- .cursor/skills/verify-frankie/scripts/run-flows.sh --access          # project access and roles (M15.2)
#
# Reads the instance from frankie-verify env, exports ADMIN_USER, ADMIN_PASSWORD,
# API, FAKE_GH (the fake GitHub's URL), EVIDENCE_DIR and the DAN_ and RAE_ credentials for the flow files'
# ${NAME}s, makes sure model providers exist (the editor checks models; the
# provider list comes from fake-provider.mjs on port 18940 and prices from the
# catalogs, which needs the network) and writes <EVIDENCE_DIR>/flows-<time>/.
# Exit 0 when every flow passed in every viewport and theme, 1 when one did not.
set -euo pipefail

SCRIPTS="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
FLOWS="$SCRIPTS/../flows"
PROVIDER_PORT=18940

walk_args=()
files=()
while [ $# -gt 0 ]; do
	case "$1" in
	--viewports | --themes) walk_args+=("$1" "$2"); shift 2 ;;
	--workflows) files+=("$FLOWS"/workflows-*.json); shift ;;
	--access) files+=("$FLOWS"/access-*.json); shift ;;
	*) files+=("$1"); shift ;;
	esac
done
[ ${#files[@]} -gt 0 ] || { echo "run-flows: name flow files, --workflows or --access" >&2; exit 2; }

eval "$("$SCRIPTS/frankie-verify" env)"
# shellcheck disable=SC1090
. "$STATE_DIR/state.env"
export ADMIN_USER ADMIN_PASSWORD API API_TOKEN EVIDENCE_DIR DAN_USER DAN_PASSWORD RAE_USER RAE_PASSWORD
export FAKE_GH="http://127.0.0.1:${FAKE_GH_PORT:?the instance has no fake GitHub: launch again}"

# Model providers: one Anthropic provider whose list comes from the fake.
if ! curl -fsS "http://127.0.0.1:$PROVIDER_PORT/v1/models" -H 'x-api-key: sk-fake-good' >/dev/null 2>&1; then
	(cd "$SCRIPTS" && nohup node fake-provider.mjs "$PROVIDER_PORT" </dev/null >"$STATE_DIR/fake-provider.log" 2>&1 &)
	for _ in $(seq 1 30); do
		curl -fsS "http://127.0.0.1:$PROVIDER_PORT/v1/models" -H 'x-api-key: sk-fake-good' >/dev/null 2>&1 && break
		sleep 0.2
	done
fi
auth=(-H "Authorization: Bearer $API_TOKEN")
if ! curl -fsS "${auth[@]}" "$API/api/providers" | grep -q '"kind":"anthropic"'; then
	curl -fsS -X POST "${auth[@]}" -H 'Content-Type: application/json' \
		-d "{\"kind\":\"anthropic\",\"name\":\"Anthropic\",\"api_base\":\"http://127.0.0.1:$PROVIDER_PORT\",\"api_key\":\"sk-fake-good\",\"models\":[{\"id\":\"claude-sonnet-4-5\"},{\"id\":\"claude-haiku-4-5\"},{\"id\":\"claude-opus-4-5\"}]}" \
		"$API/api/providers" >/dev/null || { echo "run-flows: could not add the model provider (prices need the network)" >&2; exit 2; }
fi

out="$EVIDENCE_DIR/flows-$(date +%Y%m%d-%H%M%S)"
joined="$(IFS=,; echo "${files[*]}")"
exec node "$SCRIPTS/walk.mjs" --flow "$UI" "$joined" --out "$out" ${walk_args[@]+"${walk_args[@]}"}
