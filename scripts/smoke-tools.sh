#!/usr/bin/env bash
# frk-18 (D285): checks that the everyday developer tools are in the runner
# image, or in any image built on it (toolchain, dependency, verifier), and run
# as a pod runs them (non-root, no capabilities). Usage: scripts/smoke-tools.sh [image]
# (default $FRANKIE_RUNNER_IMAGE or frankie-runner:local). Needs Docker.
set -euo pipefail

image="${1:-${FRANKIE_RUNNER_IMAGE:-frankie-runner:local}}"

docker run --rm --user 10001:10001 --cap-drop ALL --security-opt no-new-privileges \
	--entrypoint bash "$image" -c '
set -u
fail=0
check() { # name, command...
	local name="$1"; shift
	if out="$("$@" 2>&1)"; then echo "ok   $name"; else echo "FAIL $name: $out" >&2; fail=1; fi
}
check ps ps --version
check pgrep pgrep --version
check pkill pkill --version
check top top -V
check free free -V
check uptime uptime -V
check killall killall --version
check fuser fuser --version
check pstree pstree --version
check lsof lsof -v
check ss ss --version
check ip ip -V
check nc bash -c "nc -h 2>&1 | grep -qi openbsd"
check fd fd --version
check tree tree --version
check file file --version
check patch patch --version
check unzip unzip -v
check zip zip -v
check xz xz --version
check bzip2 bzip2 --help
check time /usr/bin/time -v true
check bc bc --version
check sqlite3 sqlite3 --version
check python3 python3 --version
# Left out on purpose (invariant 1, egress): none of these may appear.
for t in kubectl gh ssh dig strace; do
	if command -v "$t" >/dev/null; then echo "FAIL $t must not be installed" >&2; fail=1; fi
done
exit $fail
'
