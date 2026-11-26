.PHONY: build run run-local run-wsl cache-docker-images load-docker-images test-unit test-dist test-perf test-all mockllm disttest clean local-seed repro-claude-code conformance-gate contracts-gate lint

GO := ./scripts/go.sh
GOLANGCI_LINT ?= $(GO) run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.12.2
LINT_BASE ?= origin/test

build:
	$(GO) build -o bin/gateway ./cmd/gateway

run: run-local

run-local:
	GATEWAY_CONFIG=config/gateway.local.yaml GATEWAY_ENV=local GATEWAY_ALLOW_UNVERIFIED_BUILD=true $(GO) run ./cmd/gateway

run-wsl:
	GATEWAY_CONFIG=config/gateway.wsl.yaml GATEWAY_ENV=local GATEWAY_ALLOW_UNVERIFIED_BUILD=true NODE_ID=wsl-gateway $(GO) run ./cmd/gateway

cache-docker-images:
	bash scripts/dev/cache_docker_images.sh $(IMAGES)

load-docker-images:
	bash scripts/dev/load_cached_images.sh $(TARS)

mockllm:
	mkdir -p bin
	$(GO) build -o bin/mockllm ./cmd/mockllm

disttest:
	mkdir -p bin
	$(GO) build -o bin/disttest ./cmd/disttest

local-seed:
	mkdir -p bin
	$(GO) build -o bin/local-seed ./cmd/local-seed

# repro-claude-code — one-command end-to-end repro of "claude-code talks
# to gateway, hits a bug". Starts mockllm + gateway, seeds Redis, runs
# `claude -p ...` in an isolated HOME, then validates the resulting
# .claude jsonl files (every assistant entry has uuid, all lines parse).
#
# Today's Claude Code crash (2026-05-25) couldn't be reproduced without
# this tool; built so the next "X SDK breaks against gateway" bug has a
# 5-minute repro path. Usage:
#   make repro-claude-code              # default prompt
#   make repro-claude-code PROMPT="hi"  # single custom prompt
repro-claude-code:
	@bash scripts/local/repro/repro-claude-code.sh $(PROMPT)

test-unit:
	$(GO) test -race -count=1 ./internal/...

test-dist:
	bash scripts/distributed/run.sh

test-perf:
	bash scripts/perf/run_ci_scenario.sh

test-all: test-unit test-dist test-perf

conformance-gate:
	$(GO) run ./cmd/conformance --release

contracts-gate:
	$(GO) test -race -count=1 ./internal/configsync -run 'TestVendoredContract|TestVendoredRuntimeSchema|TestVendoredGoldenRoundTrip'

lint:
	$(GOLANGCI_LINT) run --timeout=5m --new-from-rev=$(LINT_BASE) ./...

clean:
	rm -rf bin reports

vet:
	$(GO) vet ./internal/... ./cmd/...

check: vet

test: test-unit

# finish-task — one-line "finish this task" workflow. See the bash script
# for the full pipeline (static checks → tests → confirm → commit → push)
# and the DoD matrix it enforces. Usage:
#   make finish-task MSG='feat(scope): summary'
finish-task:
	@bash scripts/finish-task.sh "$(MSG)"

.PHONY: vet check test finish-task
