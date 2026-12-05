#!/usr/bin/env bash
# Smoke-tests the verifier image's browser (M20, D248), inside the image as a pod
# runs it (non-root, no capabilities): the runner's TestStartBrowserSmoke starts
# the real frankie-browser, reads a page as text, types into it and saves a
# screenshot; then each harness adapter's conformance "browser" test has the
# image's own claude, opencode, pi, codex and agy call the real browser server.
# No model is used. Usage: scripts/smoke-browser.sh [image]
# (default $FRANKIE_VERIFIER_IMAGE or frankie-verifier:local; CI passes the
# image it just built). Needs Docker.
set -euo pipefail
cd "$(dirname "$0")/.."

image="${1:-${FRANKIE_VERIFIER_IMAGE:-frankie-verifier:local}}"
arch="$(docker image inspect --format '{{.Architecture}}' "$image")"
out="$(mktemp -d)"
trap 'rm -rf "$out"' EXIT
# mktemp makes a private directory; the pod's user (10001) must read the test binaries.
chmod 755 "$out"

pkgs=(runner claudecode opencode pi codex antigravity)
for p in "${pkgs[@]}"; do
	dir="./internal/runner"
	[ "$p" = runner ] || dir="$dir/$p"
	CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -o "$out/$p.test" "$dir"
done

run() { # test binary, -test.run pattern
	echo "== $1 $2"
	docker run --rm --user 10001:10001 --cap-drop ALL --security-opt no-new-privileges \
		-v "$out:/smoke:ro" -e FRANKIE_BROWSER_BIN=/usr/local/bin/frankie-browser \
		--entrypoint "/smoke/$1.test" "$image" -test.run "$2" -test.v -test.count=1 -test.timeout 5m
}
run runner '^TestStartBrowserSmoke$'
for p in "${pkgs[@]:1}"; do
	run "$p" '^TestConformance/.*/browser$'
done
