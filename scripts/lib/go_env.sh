#!/usr/bin/env bash

if [[ -n "${_GATEWAY_GO_ENV_LOADED:-}" ]]; then
  return 0
fi
_GATEWAY_GO_ENV_LOADED=1

required_go_version() {
  local root_dir="$1"
  local go_version_file="${root_dir}/.go-version"
  local go_mod="${root_dir}/go.mod"

  if [[ -n "${GATEWAY_GO_VERSION:-}" ]]; then
    printf '%s\n' "${GATEWAY_GO_VERSION}"
    return 0
  fi

  if [[ -f "${go_version_file}" ]]; then
    awk 'NF && $1 !~ /^#/ { print $1; exit }' "${go_version_file}"
    return 0
  fi

  if [[ -f "${go_mod}" ]]; then
    awk '/^go[[:space:]]+/ { print $2; exit }' "${go_mod}"
  fi
}

semver_norm() {
  local version="${1#go}"
  local major minor patch
  IFS='.' read -r major minor patch <<< "${version}"
  : "${major:=0}"
  : "${minor:=0}"
  : "${patch:=0}"
  printf '%d %d %d\n' "${major}" "${minor}" "${patch}"
}

semver_ge() {
  local a_major a_minor a_patch b_major b_minor b_patch
  read -r a_major a_minor a_patch <<< "$(semver_norm "$1")"
  read -r b_major b_minor b_patch <<< "$(semver_norm "$2")"

  if (( a_major != b_major )); then
    (( a_major > b_major ))
    return
  fi
  if (( a_minor != b_minor )); then
    (( a_minor > b_minor ))
    return
  fi
  (( a_patch >= b_patch ))
}

go_bin_version() {
  local bin="$1"
  local version_line version
  version_line="$("${bin}" version 2>/dev/null || true)"
  version="${version_line#* go}"
  version="${version%% *}"
  if [[ -n "${version}" && "${version}" != "${version_line}" ]]; then
    printf '%s\n' "${version}"
  fi
}

toolchain_platform_suffix() {
  local uname_s uname_m goos goarch
  uname_s="$(uname -s 2>/dev/null || true)"
  uname_m="$(uname -m 2>/dev/null || true)"

  case "${uname_s}" in
    Linux) goos="linux" ;;
    Darwin) goos="darwin" ;;
    MINGW*|MSYS*|CYGWIN*) goos="windows" ;;
    *) goos="linux" ;;
  esac

  case "${uname_m}" in
    x86_64|amd64) goarch="amd64" ;;
    aarch64|arm64) goarch="arm64" ;;
    *) goarch="amd64" ;;
  esac

  printf '%s-%s' "${goos}" "${goarch}"
}

cached_go_toolchain_path() {
  local root_dir="$1"
  local version="$2"
  local platform_suffix="${3:-$(toolchain_platform_suffix)}"
  local path="${root_dir}/.cache/gomod/golang.org/toolchain@v0.0.1-go${version}.${platform_suffix}/bin/go"
  if [[ "${platform_suffix}" == windows-* ]]; then
    path="${path}.exe"
  fi
  printf '%s\n' "${path}"
}

setup_go_env() {
  local root_dir="${1:-${ROOT_DIR:-$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)}}"
  local -a candidates=()
  local candidate=""
  local required_version=""
  local candidate_version=""
  local selected_version=""
  local platform_suffix=""
  local cached_toolchain=""

  : "${GOPATH:=${root_dir}/.cache/go}"
  : "${GOMODCACHE:=${root_dir}/.cache/gomod}"
  : "${GOCACHE:=${root_dir}/.cache/go-build}"
  : "${GOPROXY:=https://goproxy.cn,direct}"
  : "${GOSUMDB:=sum.golang.google.cn}"

  required_version="$(required_go_version "${root_dir}")"

  export GOPATH GOMODCACHE GOCACHE GOPROXY GOSUMDB
  mkdir -p "${GOPATH}" "${GOMODCACHE}" "${GOCACHE}"

  platform_suffix="$(toolchain_platform_suffix)"
  if [[ -n "${required_version}" ]]; then
    cached_toolchain="$(cached_go_toolchain_path "${root_dir}" "${required_version}" "${platform_suffix}")"
  fi

  if [[ -n "${GO_BIN:-}" ]]; then
    candidates+=("${GO_BIN}")
  fi

  if [[ -n "${cached_toolchain}" ]]; then
    candidates+=("${cached_toolchain}")
  fi

  candidates+=("${root_dir}/.tools/go/bin/go")

  if command -v go >/dev/null 2>&1; then
    candidates+=("$(command -v go)")
  fi

  candidates+=(
    "/usr/local/go/bin/go"
    "/usr/lib/go/bin/go"
    "/mnt/c/Program Files/Go/bin/go.exe"
    "/mnt/c/Program Files (x86)/Go/bin/go.exe"
  )

  for candidate in "${candidates[@]}"; do
    [[ -z "${candidate}" ]] && continue
    if [[ ! -x "${candidate}" ]]; then
      continue
    fi
    candidate_version="$(go_bin_version "${candidate}")"
    if [[ -n "${required_version}" && -n "${candidate_version}" ]] && ! semver_ge "${candidate_version}" "${required_version}"; then
      continue
    fi

    export PATH="$(dirname "${candidate}"):${PATH}"
    export GO_BIN_RESOLVED="${candidate}"
    selected_version="${candidate_version}"
    break
  done

  if [[ -z "${GO_BIN_RESOLVED:-}" ]]; then
    if [[ -n "${required_version}" ]]; then
      echo "no Go toolchain >= ${required_version} found." >&2
      echo "run ./scripts/setup_go_toolchain.sh ${required_version} to install a repo-local toolchain." >&2
    else
      echo "go not found; set GO_BIN or install Go" >&2
    fi
    return 1
  fi

  if [[ -n "${required_version}" && -n "${selected_version}" ]]; then
    export GOTOOLCHAIN="local"
  else
    export GOTOOLCHAIN="auto"
  fi
}
