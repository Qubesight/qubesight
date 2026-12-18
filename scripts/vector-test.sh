#!/usr/bin/env bash
# Unit tests of Vector's parse_raw transform (Vector's own test framework): Guardium LEEF/JSON templates, all alert variables, malformed input.
# Works with the Vector version the product uses (docker-compose.yml); only docker is needed. To try another version: QS_VECTOR_IMAGE=timberio/vector:<version>
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
REPO="$(cd "$HERE/.." && pwd)"
IMAGE="${QS_VECTOR_IMAGE:-timberio/vector:0.64.0-alpine}"
exec docker run --rm -e VECTOR_DANGEROUSLY_ALLOW_ENV_VAR_INTERPOLATION=true -v "$REPO/pipeline/vector":/w "$IMAGE" test /w/vector.yaml /w/tests/parse_raw.yaml /w/tests/parse_raw_selfmanaged.yaml
