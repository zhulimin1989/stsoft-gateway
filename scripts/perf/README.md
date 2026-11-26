# Performance Toolkit

This directory is now Go-first.

## Layout

- `cmd/perfrunner`
  - Go entrypoint for S1..S8 performance and degradation scenarios
- `cmd/assertthresholds`
  - Go threshold checker for local runs and CI
- `cmd/redisdelay`
  - Go wrapper for Redis `tc netem` delay injection
- `run_ci_scenario.sh`
  - CI wrapper that runs a scenario and threshold check with environment variables
- `pkg/loadgen`
  - scenario planning, HTTP execution, metrics aggregation, report I/O
- `requests/`
  - sample request bodies for initial scenarios
- `report/`
  - stable report directory conventions

## Notes

- The current implementation is a first-round Go skeleton, not the final distributed harness.
- Adjust URLs, auth headers, request bodies, rates, and durations before running.
- Keep results under a fixed report directory for repeatability.
- Pair this directory with `docs/性能与退化测试实施方案.md`, `docs/Go性能与退化Harness方案.md`, and `docs/CI性能脚本用法.md`.
