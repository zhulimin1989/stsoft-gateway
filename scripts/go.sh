#!/usr/bin/env bash

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

# shellcheck disable=SC1091
. "${ROOT_DIR}/scripts/lib/go_env.sh"
setup_go_env "${ROOT_DIR}"

exec "${GO_BIN_RESOLVED:-go}" "$@"
