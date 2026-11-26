# Performance Report Conventions

Store run outputs under a stable path so runs are comparable:

`scripts/perf/report/runs/<yyyy-mm-dd>/<scenario>/<timestamp>/`

Recommended files per run:

- `summary.json`: Go runner summary export
- `stdout.log`: raw console output
- `env.txt`: environment variables and scenario metadata
- `notes.txt`: manual notes, failure injection details, config deltas

Suggested scenario mapping:

- `S1`: nonstream baseline
- `S2`: hot key / hot tenant
- `S3`: SSE baseline
- `S4`: mixed workload
- `S5`: fallback pressure
- `S6`: config reload under load
- `S7`: Redis degradation
- `S8`: long soak

Suggested degradation mapping:

- `D1`: upstream degradation
- `D2`: Redis degradation
- `D3`: client disconnect
- `D4`: emitter backpressure
- `D5`: config chain degradation

Keep the directory immutable after a run. Comparisons should be done by adding
new run directories, not editing old ones.
