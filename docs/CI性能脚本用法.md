# CI 性能脚本用法

目标：让 CI/CD 直接调用一个脚本完成场景执行与阈值校验，不需要在流水线里手写长串 `go run` 参数。

入口脚本：

- `scripts/perf/run_ci_scenario.sh`

脚本职责：

- 读取环境变量
- 调用 `scripts/perf/cmd/perfrunner`
- 调用 `scripts/perf/cmd/assertthresholds`
- 输出报告目录
- 在 GitHub Actions 下写入 `GITHUB_OUTPUT`

## 1. 最小调用

```bash
SCENARIO=S1 \
BASE_URL=http://127.0.0.1:8080 \
AUTH_TOKEN=tk-demo \
scripts/perf/run_ci_scenario.sh
```

默认行为：

- `DURATION=5m`
- `RATE=200`
- `PROFILE` 按场景自动映射
- 报告输出到 `scripts/perf/report/runs/<date>/<scenario>/<time>/`

## 2. 场景与 profile 自动映射

- `S1` `S2` `S3` -> `baseline`
- `S4` `S8` -> `mixed`
- `S5` -> `fallback`
- `S6` `S7` -> `degrade`

也可以显式覆盖：

```bash
PROFILE=baseline scripts/perf/run_ci_scenario.sh
```

## 3. 常用环境变量

- `SCENARIO`
- `BASE_URL`
- `AUTH_TOKEN`
- `HOT_AUTH_TOKEN`
- `COLD_AUTH_TOKEN`
- `HOT_RATIO`
- `DURATION`
- `RATE`
- `CHAT_RATE`
- `STREAM_RATE`
- `EMBED_RATE`
- `WORKERS`
- `TIMEOUT`
- `CHAT_PATH`
- `EMBED_PATH`
- `ADMIN_RELOAD_PATH`
- `REQUEST_BODY_FILE`
- `CHAT_BODY_FILE`
- `STREAM_BODY_FILE`
- `EMBED_BODY_FILE`
- `REPORT_DIR`
- `PROFILE`

## 4. GitHub Actions 示例

```yaml
- name: Run S1 perf baseline
  id: perf
  run: scripts/perf/run_ci_scenario.sh
  env:
    SCENARIO: S1
    BASE_URL: http://127.0.0.1:8080
    AUTH_TOKEN: ${{ secrets.PERF_AUTH_TOKEN }}
    DURATION: 3m
    RATE: 200
```

后续步骤直接读取脚本写入的输出：

```yaml
- name: Upload perf report
  uses: actions/upload-artifact@v4
  with:
    name: perf-${{ steps.perf.outputs.perf_scenario }}
    path: ${{ steps.perf.outputs.perf_report_dir }}
```

## 5. GitLab CI 示例

```yaml
perf_s1:
  stage: test
  script:
    - scripts/perf/run_ci_scenario.sh
  variables:
    SCENARIO: "S1"
    BASE_URL: "http://127.0.0.1:8080"
    AUTH_TOKEN: "$PERF_AUTH_TOKEN"
    DURATION: "3m"
    RATE: "200"
  artifacts:
    when: always
    paths:
      - scripts/perf/report/runs/
```

## 6. 建议接法

建议在 CI 里至少保留两档：

- PR / merge request：`S1`
- nightly / pre-release：`S1 + S4 + S5`

如果要做退化回归，再加：

- `S6`：配置热更新稳定性
- `S7`：Redis 退化行为
