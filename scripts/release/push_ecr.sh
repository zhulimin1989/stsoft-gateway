#!/usr/bin/env bash

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
LOCAL_ENV_FILE="${ROOT_DIR}/scripts/release/push_ecr.local.env"

usage() {
  cat <<'EOF'
Usage:
  bash scripts/release/push_ecr.sh [options]

Options:
  --region <aws-region>          AWS region. Falls back to AWS_REGION or AWS_DEFAULT_REGION.
  --account-id <account-id>      AWS account ID. Falls back to STS lookup.
  --repository <name>            ECR repository name. Defaults to ECR_REPOSITORY or repo directory name.
  --tag <image-tag>              Image tag. Defaults to IMAGE_TAG or current git short SHA.
  --dockerfile <path>            Dockerfile path. Defaults to DOCKERFILE or Dockerfile.
  --gateway-config <path>        Config file baked into image. Defaults to GATEWAY_CONFIG_FILE or config/gateway.yaml.
  --context <path>               Docker build context. Defaults to BUILD_CONTEXT or repo root.
  --platform <platform>          Optional build platform, e.g. linux/amd64.
  --goproxy <value>              Go module proxy passed to docker build. Defaults to GOPROXY or https://goproxy.cn,direct.
  --image-name <name>            Optional local image name. Defaults to <repository>:<tag>.
  --create-repo                  Create the ECR repository if it does not exist.
  --no-cache                     Build with --no-cache.
  --help                         Show this help.

Environment variables:
  AWS_REGION / AWS_DEFAULT_REGION
  AWS_ACCESS_KEY_ID
  AWS_SECRET_ACCESS_KEY
  AWS_SESSION_TOKEN
  AWS_ACCOUNT_ID
  ECR_REPOSITORY
  IMAGE_TAG
  DOCKERFILE
  GATEWAY_CONFIG_FILE
  BUILD_CONTEXT
  IMAGE_NAME
  PLATFORM
  GOPROXY
  ECR_CREATE_REPO=1
  NO_CACHE=1

Private local credentials file:
  If present, scripts/release/push_ecr.local.env will be sourced automatically
  before argument parsing. It is ignored by git.

Examples:
  bash scripts/release/push_ecr.sh \
    --region ap-southeast-1 \
    --repository tokenplatform-gateway \
    --tag "$(git rev-parse --short HEAD)"

  AWS_REGION=ap-southeast-1 \
  ECR_REPOSITORY=tokenplatform-gateway \
  IMAGE_TAG=latest \
  ECR_CREATE_REPO=1 \
  bash scripts/release/push_ecr.sh
EOF
}

log() {
  echo "==> $*"
}

require_cmd() {
  local cmd="$1"
  if ! command -v "${cmd}" >/dev/null 2>&1; then
    echo "missing required command: ${cmd}" >&2
    exit 1
  fi
}

default_git_tag() {
  if git -C "${ROOT_DIR}" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
    git -C "${ROOT_DIR}" rev-parse --short HEAD
    return 0
  fi
  date +%Y%m%d%H%M%S
}

resolve_build_sha() {
	local sha
	if ! git -C "${ROOT_DIR}" diff --quiet --ignore-submodules -- ||
		! git -C "${ROOT_DIR}" diff --cached --quiet --ignore-submodules -- ||
		[[ -n "$(git -C "${ROOT_DIR}" ls-files --others --exclude-standard)" ]]; then
		echo "Gateway build tree is dirty; commit or remove all tracked and untracked changes before release" >&2
		return 1
	fi
	if ! sha="$(git -C "${ROOT_DIR}" rev-parse --verify HEAD 2>/dev/null)"; then
		echo "cannot resolve Gateway Git commit from ${ROOT_DIR}" >&2
		return 1
	fi
	if [[ ! "${sha}" =~ ^[0-9a-f]{40}$ ]]; then
		echo "invalid Gateway Git commit SHA: expected 40 lowercase hex characters" >&2
		return 1
	fi
	printf '%s\n' "${sha}"
}

load_local_env() {
  if [[ -f "${LOCAL_ENV_FILE}" ]]; then
    log "Loading local release env from scripts/release/push_ecr.local.env"
    set -a
    # shellcheck disable=SC1090
    source "${LOCAL_ENV_FILE}"
    set +a
  else
    log "Local release env not found, using current shell/AWS CLI config"
  fi
}

load_local_env

REGION="${AWS_REGION:-${AWS_DEFAULT_REGION:-us-east-1}}"
ACCOUNT_ID="${AWS_ACCOUNT_ID:-654654182678}"
REPOSITORY="${ECR_REPOSITORY:-token-gateway}"
IMAGE_TAG="${IMAGE_TAG:-$(default_git_tag)}"
DOCKERFILE_PATH="${DOCKERFILE:-Dockerfile}"
GATEWAY_CONFIG_FILE="${GATEWAY_CONFIG_FILE:-config/gateway.yaml}"
BUILD_CONTEXT="${BUILD_CONTEXT:-${ROOT_DIR}}"
PLATFORM="${PLATFORM:-}"
GO_PROXY="${GOPROXY:-https://goproxy.cn,direct}"
IMAGE_NAME="${IMAGE_NAME:-}"
CREATE_REPO="${ECR_CREATE_REPO:-1}"
NO_CACHE_FLAG="${NO_CACHE:-0}"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --region)
      REGION="${2:?missing value for --region}"
      shift 2
      ;;
    --account-id)
      ACCOUNT_ID="${2:?missing value for --account-id}"
      shift 2
      ;;
    --repository)
      REPOSITORY="${2:?missing value for --repository}"
      shift 2
      ;;
    --tag)
      IMAGE_TAG="${2:?missing value for --tag}"
      shift 2
      ;;
    --dockerfile)
      DOCKERFILE_PATH="${2:?missing value for --dockerfile}"
      shift 2
      ;;
    --gateway-config)
      GATEWAY_CONFIG_FILE="${2:?missing value for --gateway-config}"
      shift 2
      ;;
    --context)
      BUILD_CONTEXT="${2:?missing value for --context}"
      shift 2
      ;;
    --platform)
      PLATFORM="${2:?missing value for --platform}"
      shift 2
      ;;
    --goproxy)
      GO_PROXY="${2:?missing value for --goproxy}"
      shift 2
      ;;
    --image-name)
      IMAGE_NAME="${2:?missing value for --image-name}"
      shift 2
      ;;
    --create-repo)
      CREATE_REPO="1"
      shift
      ;;
    --no-cache)
      NO_CACHE_FLAG="1"
      shift
      ;;
    --help|-h)
      usage
      exit 0
      ;;
    *)
      echo "unknown option: $1" >&2
      usage >&2
      exit 1
      ;;
  esac
done

require_cmd aws
require_cmd docker
require_cmd git

# The production binary rejects placeholder build identity. Resolve from the
# repository explicitly (rather than IMAGE_TAG or caller environment), and
# reject a dirty tree because HEAD cannot identify uncommitted build inputs.
BUILD_SHA="$(resolve_build_sha)"

if [[ -z "${REGION}" ]]; then
  echo "AWS region is required. Use --region or set AWS_REGION/AWS_DEFAULT_REGION." >&2
  exit 1
fi

if [[ ! -f "${ROOT_DIR}/${DOCKERFILE_PATH}" && ! -f "${DOCKERFILE_PATH}" ]]; then
  echo "Dockerfile not found: ${DOCKERFILE_PATH}" >&2
  exit 1
fi

gateway_config_check_path="${GATEWAY_CONFIG_FILE}"
if [[ "${gateway_config_check_path}" != /* ]]; then
  gateway_config_check_path="${ROOT_DIR}/${gateway_config_check_path}"
fi

if [[ ! -f "${gateway_config_check_path}" ]]; then
  echo "gateway config file not found: ${GATEWAY_CONFIG_FILE}" >&2
  exit 1
fi

if [[ "${DOCKERFILE_PATH}" != /* ]]; then
  DOCKERFILE_PATH="${ROOT_DIR}/${DOCKERFILE_PATH}"
fi

if [[ "${BUILD_CONTEXT}" != /* ]]; then
  BUILD_CONTEXT="${ROOT_DIR}/${BUILD_CONTEXT}"
fi

if [[ ! -d "${BUILD_CONTEXT}" ]]; then
  echo "build context not found: ${BUILD_CONTEXT}" >&2
  exit 1
fi

if [[ -z "${ACCOUNT_ID}" ]]; then
  ACCOUNT_ID="$(aws sts get-caller-identity --query Account --output text)"
fi

if [[ -z "${IMAGE_NAME}" ]]; then
  IMAGE_NAME="${REPOSITORY}:${IMAGE_TAG}"
fi

ECR_REGISTRY="${ACCOUNT_ID}.dkr.ecr.${REGION}.amazonaws.com"
REMOTE_IMAGE="${ECR_REGISTRY}/${REPOSITORY}:${IMAGE_TAG}"

log "AWS account (expected): ${ACCOUNT_ID}"
log "AWS region: ${REGION}"
log "ECR repository: ${REPOSITORY}"
log "Local image: ${IMAGE_NAME}"
log "Remote image: ${REMOTE_IMAGE}"
log "Gateway config: ${GATEWAY_CONFIG_FILE}"
log "Go proxy: ${GO_PROXY}"
log "Gateway build SHA: ${BUILD_SHA}"

log "Checking AWS credentials"
if ! current_account="$(aws sts get-caller-identity --query Account --output text 2>/dev/null)"; then
  echo "AWS credentials are not available. Configure ~/.aws/credentials or scripts/release/push_ecr.local.env." >&2
  exit 1
fi
log "AWS credentials OK, current account: ${current_account}"
if [[ -n "${ACCOUNT_ID}" && "${current_account}" != "${ACCOUNT_ID}" ]]; then
  echo "AWS account mismatch: expected ${ACCOUNT_ID}, got ${current_account}" >&2
  exit 1
fi

if [[ "${CREATE_REPO}" == "1" ]]; then
  log "Ensuring ECR repository exists"
  if ! aws ecr describe-repositories --region "${REGION}" --repository-names "${REPOSITORY}" >/dev/null 2>&1; then
    aws ecr create-repository --region "${REGION}" --repository-name "${REPOSITORY}" >/dev/null
  fi
fi

log "Logging in to ECR"
aws ecr get-login-password --region "${REGION}" | docker login --username AWS --password-stdin "${ECR_REGISTRY}"

build_cmd=(docker build -f "${DOCKERFILE_PATH}" --build-arg "GATEWAY_CONFIG_FILE=${GATEWAY_CONFIG_FILE}" --build-arg "GOPROXY=${GO_PROXY}" --build-arg "BUILD_SHA=${BUILD_SHA}" -t "${IMAGE_NAME}")
if [[ "${NO_CACHE_FLAG}" == "1" ]]; then
  build_cmd+=(--no-cache)
fi
if [[ -n "${PLATFORM}" ]]; then
  build_cmd+=(--platform "${PLATFORM}")
fi
build_cmd+=("${BUILD_CONTEXT}")

log "Building image"
printf '==> Docker build command:'
printf ' %q' "${build_cmd[@]}"
printf '\n'
"${build_cmd[@]}"

log "Tagging image"
docker tag "${IMAGE_NAME}" "${REMOTE_IMAGE}"

log "Pushing image"
docker push "${REMOTE_IMAGE}"

log "Done"
echo "${REMOTE_IMAGE}"
