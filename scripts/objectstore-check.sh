#!/usr/bin/env bash
# Live check of the S3 object store (M20, D216, D245): puts, reads, stats and
# deletes one object each way against a real bucket. Needs the bucket's keys:
#
#   FRANKIE_OBJECTSTORE_ACCESS_KEY=... FRANKIE_OBJECTSTORE_SECRET_KEY=... \
#     scripts/objectstore-check.sh
#
# Defaults are the Kapsule bucket; override with FRANKIE_OBJECTSTORE_CHECK_ENDPOINT,
# _REGION, _BUCKET and _PATH_STYLE (true or false). Objects live under check/ and
# are deleted. Never prints the keys.
set -euo pipefail

: "${FRANKIE_OBJECTSTORE_ACCESS_KEY:?set FRANKIE_OBJECTSTORE_ACCESS_KEY}"
: "${FRANKIE_OBJECTSTORE_SECRET_KEY:?set FRANKIE_OBJECTSTORE_SECRET_KEY}"
export FRANKIE_OBJECTSTORE_CHECK_ENDPOINT="${FRANKIE_OBJECTSTORE_CHECK_ENDPOINT:-https://s3.fr-par.scw.cloud}"
export FRANKIE_OBJECTSTORE_CHECK_REGION="${FRANKIE_OBJECTSTORE_CHECK_REGION:-fr-par}"
export FRANKIE_OBJECTSTORE_CHECK_BUCKET="${FRANKIE_OBJECTSTORE_CHECK_BUCKET:-frankie-evidence-xmischu}"
export FRANKIE_OBJECTSTORE_CHECK_PATH_STYLE="${FRANKIE_OBJECTSTORE_CHECK_PATH_STYLE:-false}"

cd "$(dirname "$0")/.."
mise exec -- go test -count=1 -v -run '^TestS3Live$' ./internal/objectstore
