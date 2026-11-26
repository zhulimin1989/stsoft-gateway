# scripts/local — 本地联调一键启动

## 文件

| 脚本 | 用途 |
|---|---|
| `start-all.ps1` | 一键起 mockllm + control-server + worker + gateway + frontend，5 个独立 PowerShell 窗口 |
| `seed-price.ps1` | tmpconfig 配 model 后，一行命令为 gpt-4o 灌一条 price_policy |
| `stop-all.ps1` | 按 repo 路径关掉所有相关 go.exe / node.exe（不影响别的） |

## 使用流程

```powershell
# 1) 起服务（5 窗口）
cd D:\github\tokenplatform-gateway
.\scripts\local\start-all.ps1

# 2) 浏览器配 supply
# 注册 admin@gateway.io，进 /portal/tmpconfig，填 provider+model+route，发布

# 3) 灌价格
.\scripts\local\seed-price.ps1
# 默认配 gpt-4o $5/1M input + $15/1M output
# 自定义：.\seed-price.ps1 -ModelName gpt-4o-mini -InputPrice 0.00000015 -OutputPrice 0.0000006

# 4) 浏览器测试 tenant
# 注册 test@example.com → /balance 充值 → /keys 创 key → 拷贝 sk-xxx

# 5) 验证闭环
$SK = "<sk-xxx>"
curl.exe -X POST http://localhost:8082/v1/chat/completions `
  -H "Authorization: Bearer $SK" `
  -H "Content-Type: application/json" `
  -d '{\"model\":\"gpt-4o\",\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}],\"max_tokens\":50}'

# 6) 检查扣账
psql -U postgres -d tokenplatform_dev -c "SELECT balance_micro_usd FROM customer_balances"
redis-cli XLEN gateway.request_events
```

完整测试序列见 `docs/本地联调测试计划_2026-05-08.md`。

## 自定义环境变量

`start-all.ps1` 用 `Set-IfMissing`：你可以在调用前 export 想覆盖的，脚本不会强制重设：

```powershell
$env:DATABASE_URL = "postgres://myuser:mypwd@localhost:5432/my_db?sslmode=disable"
$env:REDIS_ADDR   = "127.0.0.1:6380"
.\scripts\local\start-all.ps1
```

## 依赖

- PostgreSQL 在 :5432，能用 `postgres:postgres` 登录（或自行覆盖 DATABASE_URL）
- Redis 在 :6379
- `redis-cli` 在 PATH（用 Memurai / Redis on Windows）
- `psql` 在 PATH
- Go 1.25+
- Node 18+，`npm install` 已在 frontend 跑过
- gateway repo 已编译过 cmd/mockllm + cmd/gateway（首次会下载依赖）

## 关掉

```powershell
.\scripts\local\stop-all.ps1
# 然后手工关掉 5 个 PowerShell 窗口（脚本只杀进程不关窗）
```
