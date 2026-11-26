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

sanitize_image_name() {
  local image="$1"
  image="${image//\//_}"
  image="${image//:/_}"
  image="${image//@/_}"
  printf '%s\n' "${image}"
}

CACHE_DIR="${DOCKER_IMAGE_CACHE_DIR:-$(default_cache_dir)}"
mkdir -p "${CACHE_DIR}"

if [[ "$#" -gt 0 ]]; then
  IMAGES=("$@")
else
  IMAGES=(
    "redis:7-alpine"
    "postgres:15-alpine"
  )
fi

echo "Cache dir: ${CACHE_DIR}"

for image in "${IMAGES[@]}"; do
  if ! docker image inspect "${image}" >/dev/null 2>&1; then
    echo "Missing local image: ${image}"
    echo "Pull or build it first, then rerun this script."
    exit 1
  fi

  tar_name="$(sanitize_image_name "${image}").tar"
  tar_path="${CACHE_DIR}/${tar_name}"

  echo "Saving ${image} -> ${tar_path}"
  docker save -o "${tar_path}" "${image}"
done

echo "Done."
