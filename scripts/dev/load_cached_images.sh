#!/usr/bin/env bash

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/../.." && pwd)"

default_cache_dir() {
  if [[ -d /mnt/d/cache ]]; then
    printf '%s\n' "/mnt/d/cache/tokenplatform-gateway/docker-images"
    return
  fi
  printf '%s\n' "${ROOT_DIR}/.cache/docker-images"
}

CACHE_DIR="${DOCKER_IMAGE_CACHE_DIR:-$(default_cache_dir)}"

if [[ "$#" -gt 0 ]]; then
  mapfile -t TARS < <(printf '%s\n' "$@")
else
  if [[ ! -d "${CACHE_DIR}" ]]; then
    echo "Cache dir not found: ${CACHE_DIR}"
    exit 1
  fi
  mapfile -t TARS < <(find "${CACHE_DIR}" -maxdepth 1 -type f -name '*.tar' | sort)
fi

if [[ "${#TARS[@]}" -eq 0 ]]; then
  echo "No cached image tar files found."
  exit 1
fi

for tar_path in "${TARS[@]}"; do
  if [[ ! -f "${tar_path}" ]]; then
    echo "Missing tar file: ${tar_path}"
    exit 1
  fi
  echo "Loading ${tar_path}"
  docker load -i "${tar_path}"
done

echo "Done."
