#!/usr/bin/env bash

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

# shellcheck disable=SC1091
. "${ROOT_DIR}/scripts/lib/go_env.sh"

requested_version="${1:-}"
required_version="${requested_version:-$(required_go_version "${ROOT_DIR}")}"
if [[ -z "${required_version}" ]]; then
  echo "failed to detect required Go version from .go-version or go.mod" >&2
  exit 1
fi

if [[ ! "${required_version}" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "Go toolchain install requires an exact version like 1.25.7, got: ${required_version}" >&2
  exit 1
fi

platform_suffix="$(toolchain_platform_suffix)"
archive_ext="tar.gz"
case "${platform_suffix}" in
  windows-*) archive_ext="zip" ;;
esac

: "${GO_DIST_MIRRORS:=https://golang.google.cn/dl https://go.dev/dl https://dl.google.com/go}"
: "${TOOLS_GO_DIR:=${ROOT_DIR}/.tools/go}"

cached_toolchain="$(cached_go_toolchain_path "${ROOT_DIR}" "${required_version}" "${platform_suffix}")"
cache_root="$(dirname "$(dirname "${cached_toolchain}")")"
tools_bin_dir="${TOOLS_GO_DIR}/bin"

install_repo_wrappers() {
  local actual_go="$1"
  local actual_gofmt="${actual_go%/go}/gofmt"

  rm -rf "${TOOLS_GO_DIR}"
  mkdir -p "${tools_bin_dir}"

  cat > "${tools_bin_dir}/go" <<EOF
#!/usr/bin/env bash
exec "${actual_go}" "\$@"
EOF
  chmod +x "${tools_bin_dir}/go"

  cat > "${tools_bin_dir}/gofmt" <<EOF
#!/usr/bin/env bash
exec "${actual_gofmt}" "\$@"
EOF
  chmod +x "${tools_bin_dir}/gofmt"

  printf '%s\n' "${required_version}" > "${TOOLS_GO_DIR}/VERSION"
}

if [[ -x "${TOOLS_GO_DIR}/bin/go" ]]; then
  installed_version="$(go_bin_version "${TOOLS_GO_DIR}/bin/go")"
  if [[ "${installed_version}" == "${required_version}" ]]; then
    echo "Go ${required_version} already installed at ${TOOLS_GO_DIR}"
    "${TOOLS_GO_DIR}/bin/go" version
    exit 0
  fi
fi

if [[ -x "${cached_toolchain}" ]]; then
  install_repo_wrappers "${cached_toolchain}"
  echo "Go ${required_version} already cached at ${cache_root}"
  "${TOOLS_GO_DIR}/bin/go" version
  exit 0
fi

archive_name="go${required_version}.${platform_suffix}.${archive_ext}"
tmp_dir="$(mktemp -d)"
archive_path="${tmp_dir}/${archive_name}"
extract_dir="${tmp_dir}/extract"
downloaded=0

cleanup() {
  rm -rf "${tmp_dir}"
}
trap cleanup EXIT

download_file() {
  local url="$1"
  if command -v curl >/dev/null 2>&1; then
    curl -fL --connect-timeout 10 --retry 2 --retry-delay 1 -o "${archive_path}" "${url}"
    return
  fi
  if command -v wget >/dev/null 2>&1; then
    wget -O "${archive_path}" "${url}"
    return
  fi
  echo "curl or wget is required to download Go toolchain" >&2
  exit 1
}

echo "Installing Go ${required_version} to ${TOOLS_GO_DIR}"
for mirror in ${GO_DIST_MIRRORS}; do
  url="${mirror%/}/${archive_name}"
  echo "Trying ${url}"
  if download_file "${url}"; then
    downloaded=1
    break
  fi
done

if [[ "${downloaded}" != "1" ]]; then
  echo "failed to download ${archive_name}" >&2
  exit 1
fi

mkdir -p "${extract_dir}"

case "${archive_ext}" in
  tar.gz)
    tar -C "${extract_dir}" -xzf "${archive_path}"
    ;;
  zip)
    if command -v unzip >/dev/null 2>&1; then
      unzip -q "${archive_path}" -d "${extract_dir}"
    else
      echo "unzip is required to extract ${archive_name}" >&2
      exit 1
    fi
    ;;
esac

if [[ ! -x "${extract_dir}/go/bin/go" ]]; then
  echo "downloaded archive does not contain go/bin/go: ${archive_name}" >&2
  exit 1
fi

mkdir -p "$(dirname "${cache_root}")"
rm -rf "${cache_root}"
mv "${extract_dir}/go" "${cache_root}"

install_repo_wrappers "${cached_toolchain}"

"${TOOLS_GO_DIR}/bin/go" version
