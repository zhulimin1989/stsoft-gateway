# ECS (EC2) + ElastiCache + CloudWatch 部署操作手册

> 适用于 tokenplatform-gateway v0.1 首次上线。  
> 运行时：ECS EC2 launch type，Redis 使用 ElastiCache，密钥通过 Secrets Manager 注入。  
> 按章节顺序执行，每节末尾有验证命令。

---

## 0. 前置变量（全文通用）

```bash
export AWS_REGION=ap-northeast-1       # 替换为你的区域
export AWS_ACCOUNT=123456789012        # 替换为真实 Account ID
export ECR_REPO=tokenplatform/gateway
export ECS_CLUSTER=tokenplatform
export ECS_SERVICE=gateway
export LOG_GROUP=/ecs/tokenplatform-gateway
export TASK_FAMILY=tokenplatform-gateway
export ELASTICACHE_ENDPOINT=your-cluster.xxxxxx.ng.0001.apne1.cache.amazonaws.com
```

---

## 1. 构建并推送镜像到 ECR

```bash
# 整段必须在同一个 fail-closed shell 中执行；任一校验、构建或推送失败都会立即终止。
(
set -euo pipefail

# 1a. 创建 ECR 仓库（首次，已存在则跳过）
aws ecr describe-repositories \
  --repository-names "$ECR_REPO" \
  --region "$AWS_REGION" >/dev/null 2>&1 \
  || aws ecr create-repository \
    --repository-name "$ECR_REPO" \
    --region "$AWS_REGION"

# 1b. 登录 ECR
aws ecr get-login-password --region $AWS_REGION \
  | docker login --username AWS --password-stdin \
    $AWS_ACCOUNT.dkr.ecr.$AWS_REGION.amazonaws.com

# 1c. 构建并标记（IMAGE_TAG 用 git commit hash）
test -z "$(git status --porcelain)"  # 正式制品禁止包含未提交输入
BUILD_SHA=$(git rev-parse --verify HEAD)
IMAGE_TAG=$(git rev-parse --short HEAD)
docker build --build-arg BUILD_SHA="$BUILD_SHA" -t $ECR_REPO:$IMAGE_TAG .
test "$(docker run --rm --entrypoint /gateway $ECR_REPO:$IMAGE_TAG --build-sha)" = "$BUILD_SHA"
docker tag $ECR_REPO:$IMAGE_TAG \
  $AWS_ACCOUNT.dkr.ecr.$AWS_REGION.amazonaws.com/$ECR_REPO:$IMAGE_TAG
docker tag $ECR_REPO:$IMAGE_TAG \
  $AWS_ACCOUNT.dkr.ecr.$AWS_REGION.amazonaws.com/$ECR_REPO:latest

# 1d. 推送
docker push $AWS_ACCOUNT.dkr.ecr.$AWS_REGION.amazonaws.com/$ECR_REPO:$IMAGE_TAG
docker push $AWS_ACCOUNT.dkr.ecr.$AWS_REGION.amazonaws.com/$ECR_REPO:latest

)
```

**验证**：`aws ecr describe-images --repository-name $ECR_REPO` 看到对应 tag。

---

## 2. CloudWatch Log Group

```bash
aws logs create-log-group \
  --log-group-name $LOG_GROUP \
  --region $AWS_REGION

aws logs put-retention-policy \
  --log-group-name $LOG_GROUP \
  --retention-in-days 30 \
  --region $AWS_REGION
```

**验证**：`aws logs describe-log-groups --log-group-name-prefix /ecs/tokenplatform`

---

## 3. IAM 角色

### 3a. Task Execution Role（拉取镜像 + 写日志 + 读 Secrets）

```bash
# 创建角色（已存在则跳过）
aws iam create-role \
  --role-name ecsTaskExecutionRole \
  --assume-role-policy-document '{
    "Version":"2012-10-17",
    "Statement":[{"Effect":"Allow","Principal":{"Service":"ecs-tasks.amazonaws.com"},"Action":"sts:AssumeRole"}]
  }'

# 附加 AWS 托管策略（ECR 拉取 + CloudWatch 写入）
aws iam attach-role-policy \
  --role-name ecsTaskExecutionRole \
  --policy-arn arn:aws:iam::aws:policy/service-role/AmazonECSTaskExecutionRolePolicy

# 追加 Secrets Manager 读取权限（Execution Role 注入 secrets 字段需要）
aws iam put-role-policy \
  --role-name ecsTaskExecutionRole \
  --policy-name gateway-secrets-read \
  --policy-document "{
    \"Version\":\"2012-10-17\",
    \"Statement\":[{
      \"Effect\":\"Allow\",
      \"Action\":\"secretsmanager:GetSecretValue\",
      \"Resource\":\"arn:aws:secretsmanager:$AWS_REGION:$AWS_ACCOUNT:secret:gateway/*\"
    }]
  }"
```

### 3b. Task Role（应用运行时权限）

```bash
aws iam create-role \
  --role-name ecsGatewayTaskRole \
  --assume-role-policy-document '{
    "Version":"2012-10-17",
    "Statement":[{"Effect":"Allow","Principal":{"Service":"ecs-tasks.amazonaws.com"},"Action":"sts:AssumeRole"}]
  }'

# KMS 解密权限（读取上游 API Key，初期明文模式可跳过）
aws iam put-role-policy \
  --role-name ecsGatewayTaskRole \
  --policy-name gateway-kms \
  --policy-document "{
    \"Version\":\"2012-10-17\",
    \"Statement\":[{
      \"Effect\":\"Allow\",
      \"Action\":[\"kms:Decrypt\",\"kms:DescribeKey\"],
      \"Resource\":\"arn:aws:kms:$AWS_REGION:$AWS_ACCOUNT:key/YOUR_KMS_KEY_ID\"
    }]
  }"
```

---

## 4. Secrets Manager — 存储 HMAC 签名密钥

```bash
# 生成强随机密钥（32 字节 hex = 64 字符）
HMAC_SECRET=$(openssl rand -hex 32)
echo "HMAC_SECRET=$HMAC_SECRET"   # 保存好，后续 Redis 初始化也要用这个值

# 写入 Secrets Manager
aws secretsmanager create-secret \
  --name gateway/hmac-secret \
  --secret-string "$HMAC_SECRET" \
  --region $AWS_REGION

# 查询 ARN（任务定义里要填）
aws secretsmanager describe-secret \
  --secret-id gateway/hmac-secret \
  --query 'ARN' --output text
```

---

## 5. ElastiCache Redis — 写入初始配置数据

网关启动时从 Redis 读取全量配置。Redis 为空则启动直接 fatal，**必须先完成此步**。

通过与 ElastiCache 同 VPC 的 EC2 实例（或 ECS 临时任务）执行以下脚本。

```bash
# 在 EC2 上安装依赖
pip3 install redis
```

将以下内容保存为 `seed_redis.py`，**填入你的实际值**后执行：

```python
import redis, json, hmac, hashlib

# ── 填入你的实际值 ──────────────────────────────────────────
REDIS_HOST   = "your-cluster.xxxxxx.ng.0001.apne1.cache.amazonaws.com"
REDIS_PORT   = 6379

# 与 Secrets Manager 中 gateway/hmac-secret 的值保持一致
HMAC_SECRET  = "your-64-char-hex-secret"

# 真实厂商信息（以 OpenAI 为例，按实际修改）
PROVIDER_ID       = "openai"                          # openai/anthropic/deepseek/...
PROVIDER_BASE_URL = "https://api.openai.com"
UPSTREAM_API_KEY  = "sk-xxxxxxxxxxxxxxxxxxxxxxxx"     # 真实上游 API Key（明文，v0.1）

# 逻辑模型名（对外暴露的名字）和上游实际模型名
LOGICAL_MODEL  = "gpt-4o"
UPSTREAM_MODEL = "gpt-4o"

# 客户端 API Key（调用网关用，自己定，建议 tk- 前缀）
CLIENT_API_KEY = "tk-your-first-test-key-abc123"
CLIENT_KEY_ID  = "key-001"
TENANT_ID      = "tenant-001"
# ───────────────────────────────────────────────────────────

def hmac_sha256(key: str, secret: str) -> str:
    return hmac.new(secret.encode(), key.encode(), hashlib.sha256).hexdigest()

r = redis.Redis(host=REDIS_HOST, port=REDIS_PORT, decode_responses=True)

ACCOUNT_ID = f"{PROVIDER_ID}-main"

# 1. gw:providers
r.hset("gw:providers", PROVIDER_ID, json.dumps({
    "id": PROVIDER_ID, "name": PROVIDER_ID.capitalize(),
    "base_url": PROVIDER_BASE_URL, "auth_type": "bearer", "status": "active"
}))

# 2. gw:model_catalog
r.hset("gw:model_catalog", LOGICAL_MODEL, json.dumps({
    "model_id": LOGICAL_MODEL, "display_name": LOGICAL_MODEL,
    "capabilities": ["chat"], "context_window": 128000,
    "max_output": 16384, "owned_by": PROVIDER_ID
}))

# 3. gw:routes
r.hset("gw:routes", LOGICAL_MODEL, json.dumps({
    "model_id": LOGICAL_MODEL,
    "providers": [{
        "provider_id": PROVIDER_ID, "account_id": ACCOUNT_ID,
        "upstream_model": UPSTREAM_MODEL,
        "priority": 1, "weight": 100, "status": "active"
    }],
    "fallback_model": "", "default_strategy": "fixed_order"
}))

# 4. gw:keypool  field = "{account_id}:{model_id}"
r.hset("gw:keypool", f"{ACCOUNT_ID}:{LOGICAL_MODEL}", json.dumps({
    "account_id": ACCOUNT_ID, "model_id": LOGICAL_MODEL,
    "strategy": "fixed_priority",
    "keys": [{
        "key_id": f"{PROVIDER_ID}-key-001",
        "plaintext": UPSTREAM_API_KEY,   # 明文（v0.1）；生产启用 KMS 后改为 enc:base64
        "priority": 1, "weight": 100,
        "rpm_limit": 500, "tpm_limit": 200000, "status": "enabled"
    }]
}))

# 5. gw:keymeta  field = HMAC-SHA256(CLIENT_API_KEY)
key_hash = hmac_sha256(CLIENT_API_KEY, HMAC_SECRET)
r.hset("gw:keymeta", key_hash, json.dumps({
    "key_id": CLIENT_KEY_ID, "tenant_id": TENANT_ID,
    "team_id": "", "entitlement_id": "",
    "status": "active", "expires_at": 0,
    "ip_whitelist": [], "allowed_models": [],   # 空 = 允许所有模型
    "rpm_limit": 100, "tpm_limit": 100000,
    "concurrency": 10, "quota_total": 0,        # quota_total=0 = 无上限
    "tenant_rpm_limit": 0, "tenant_tpm_limit": 0,
    "sse_concurrency": 5, "key_hash": key_hash
}))

# 6. gw:platform:config
r.set("gw:platform:config", json.dumps({
    "platform_rpm": 10000, "platform_cc": 500,
    "default_strategy": "fixed_order", "default_markup": 0.0,
    "default_timeout_ms": 60000, "stream_timeout_ms": 300000,
    "first_token_timeout_ms": 30000, "max_body_size": 10485760
}))

# 7. gw:security:policy
r.set("gw:security:policy", json.dumps({
    "revoked_keys": [], "blocked_ips": [], "updated_at": 0
}))

print("✅ Redis 初始化完成")
print(f"   客户端 API Key : {CLIENT_API_KEY}")
print(f"   Key Hash       : {key_hash}")
print(f"   调用方式       : Authorization: Bearer {CLIENT_API_KEY}")
```

```bash
python3 seed_redis.py
```

**验证**：
```bash
redis-cli -h $ELASTICACHE_ENDPOINT hlen gw:model_catalog   # 应 >= 1
redis-cli -h $ELASTICACHE_ENDPOINT hlen gw:keymeta         # 应 >= 1
```

---

## 6. ECS 任务定义（EC2 launch type）

将以下 JSON 保存为 `docs/task-definition.json`，替换占位符后注册。

```json
{
  "family": "tokenplatform-gateway",
  "requiresCompatibilities": ["EC2"],
  "networkMode": "host",
  "executionRoleArn": "arn:aws:iam::ACCOUNT:role/ecsTaskExecutionRole",
  "taskRoleArn":      "arn:aws:iam::ACCOUNT:role/ecsGatewayTaskRole",
  "containerDefinitions": [
    {
      "name": "gateway",
      "image": "ACCOUNT.dkr.ecr.REGION.amazonaws.com/tokenplatform/gateway:latest",
      "essential": true,
      "portMappings": [
        { "containerPort": 8080, "hostPort": 8080, "protocol": "tcp" },
        { "containerPort": 8081, "hostPort": 8081, "protocol": "tcp" }
      ],
      "environment": [
        { "name": "REDIS_ADDR",     "value": "YOUR_ELASTICACHE_ENDPOINT:6379" },
        { "name": "REDIS_PASSWORD", "value": "" },
        { "name": "GATEWAY_ENV",    "value": "production" },
        { "name": "LOG_FORMAT",     "value": "json" },
        { "name": "LOG_LEVEL",      "value": "info" }
      ],
      "secrets": [
        {
          "name": "GATEWAY_HMAC_SECRET",
          "valueFrom": "arn:aws:secretsmanager:REGION:ACCOUNT:secret:gateway/hmac-secret-XXXXXX"
        }
      ],
      "healthCheck": {
        "command":     ["CMD-SHELL", "wget -qO- http://localhost:8080/live || exit 1"],
        "interval":    15,
        "timeout":     5,
        "retries":     3,
        "startPeriod": 20
      },
      "logConfiguration": {
        "logDriver": "awslogs",
        "options": {
          "awslogs-group":         "/ecs/tokenplatform-gateway",
          "awslogs-region":        "REGION",
          "awslogs-stream-prefix": "gateway"
        }
      },
      "stopTimeout": 120,
      "ulimits": [
        { "name": "nofile", "softLimit": 65536, "hardLimit": 65536 }
      ]
    }
  ]
}
```

```bash
aws ecs register-task-definition \
  --cli-input-json file://docs/task-definition.json \
  --region $AWS_REGION
```

**验证**：`aws ecs describe-task-definition --task-definition $TASK_FAMILY`

---

## 7. 创建 ECS 服务（首次）

```bash
# 查询 ALB Target Group ARN
TG_ARN=$(aws elbv2 describe-target-groups \
  --names gateway-tg \
  --query 'TargetGroups[0].TargetGroupArn' --output text)

aws ecs create-service \
  --cluster $ECS_CLUSTER \
  --service-name $ECS_SERVICE \
  --task-definition $TASK_FAMILY \
  --desired-count 1 \
  --launch-type EC2 \
  --load-balancers "targetGroupArn=$TG_ARN,containerName=gateway,containerPort=8080" \
  --health-check-grace-period-seconds 30 \
  --deployment-configuration "maximumPercent=200,minimumHealthyPercent=50" \
  --region $AWS_REGION
```

> ALB Target Group 健康检查路径配置为 `/live`，端口 8080，协议 HTTP。

---

## 8. 安全组规则检查清单

| 规则 | 源 | 目标 | 端口 |
|------|----|----|------|
| Cloudflare → ALB | [Cloudflare IP 段](https://www.cloudflare.com/ips/) | ALB SG | 443 |
| ALB → ECS EC2 | ALB SG | ECS 实例 SG | 8080 |
| ECS EC2 → ElastiCache | ECS 实例 SG | ElastiCache SG | 6379 |
| ECS EC2 → ECR/Secrets Manager | ECS 实例 SG | 0.0.0.0/0 或 VPC Endpoint | 443 |
| ECS EC2 → CloudWatch Logs | ECS 实例 SG | 0.0.0.0/0 或 VPC Endpoint | 443 |

**ElastiCache 安全组 inbound 只允许 ECS 实例 SG，不对外开放。**

---

## 9. 滚动更新（后续发布）

```bash
# 整段必须在同一个 fail-closed shell 中执行；任一校验、构建、推送或部署失败都会立即终止。
(
set -euo pipefail

test -z "$(git status --porcelain)"  # 正式制品禁止包含未提交输入
BUILD_SHA=$(git rev-parse --verify HEAD)
IMAGE_TAG=$(git rev-parse --short HEAD)

# 构建推送新镜像
docker build --build-arg BUILD_SHA="$BUILD_SHA" -t $ECR_REPO:$IMAGE_TAG .
test "$(docker run --rm --entrypoint /gateway $ECR_REPO:$IMAGE_TAG --build-sha)" = "$BUILD_SHA"
docker tag $ECR_REPO:$IMAGE_TAG \
  $AWS_ACCOUNT.dkr.ecr.$AWS_REGION.amazonaws.com/$ECR_REPO:$IMAGE_TAG
docker push $AWS_ACCOUNT.dkr.ecr.$AWS_REGION.amazonaws.com/$ECR_REPO:$IMAGE_TAG

# 更新任务定义中的镜像 tag，重新注册
sed "s/:latest/:$IMAGE_TAG/" docs/task-definition.json \
  | aws ecs register-task-definition --cli-input-json file:///dev/stdin

# 触发滚动更新
aws ecs update-service \
  --cluster $ECS_CLUSTER \
  --service $ECS_SERVICE \
  --task-definition $TASK_FAMILY \
  --force-new-deployment \
  --region $AWS_REGION

)
```

**验证**：`aws ecs describe-services --cluster $ECS_CLUSTER --services $ECS_SERVICE` 看到 `runningCount=1, pendingCount=0`。

---

## 10. 环境变量完整参考

| 变量 | 必须 | 默认值 | 说明 |
|------|------|--------|------|
| `REDIS_ADDR` | **是** | — | ElastiCache 地址，通过 `gateway.yaml` 的 `${REDIS_ADDR}` 展开 |
| `REDIS_PASSWORD` | 否 | `""` | ElastiCache 无认证时留空 |
| `GATEWAY_HMAC_SECRET` | **是** | 不安全默认值 | API Key 签名密钥，从 Secrets Manager 注入 |
| `GATEWAY_ENV` | 否 | `production` | 注入每条日志的 `env` 字段 |
| `GATEWAY_CONFIG` | 否 | `config/gateway.yaml` | 配置文件路径（镜像内已有，通常不需改） |
| `NODE_ID` | 否 | 容器 hostname | 注入每条日志的 `node_id` 字段 |
| `LOG_FORMAT` | 否 | `json` | `json`=CloudWatch 结构化，`text`=本地调试 |
| `LOG_LEVEL` | 否 | `info` | `debug` / `info` / `warn` / `error` |
| `KMS_KEY_ID` | 否（生产建议） | — | 空则明文存 Key；生产建议启用 |
| `KMS_REGION` | 否 | `us-east-1` | |
| `KAFKA_BROKERS` | 否 | — | 空则 fallback 到 CloudWatch 日志输出 |
| `KAFKA_USAGE_TOPIC` | 否 | `gateway.usage_events` | |
| `KAFKA_ERROR_TOPIC` | 否 | `gateway.error_events` | |

---

## 11. 上线验证检查清单

```bash
# 1. 容器健康状态
aws ecs describe-tasks \
  --cluster $ECS_CLUSTER \
  --tasks $(aws ecs list-tasks --cluster $ECS_CLUSTER \
      --service-name $ECS_SERVICE --query 'taskArns[0]' --output text) \
  --query 'tasks[0].containers[0].{status:lastStatus,health:healthStatus}'

# 2. 日志正常输出（等待 ~30s 后执行）
aws logs tail $LOG_GROUP --follow --format short

# 3. 健康端点（通过 ALB 域名）
curl -i https://your-domain.com/live
curl -i https://your-domain.com/health

# 4. 鉴权校验（期望 401）
curl -i https://your-domain.com/v1/chat/completions \
  -H "Authorization: Bearer invalid-key" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o","messages":[{"role":"user","content":"test"}]}'

# 5. 真实请求（替换 tk- key 为 seed_redis.py 中设置的 CLIENT_API_KEY）
curl -s https://your-domain.com/v1/chat/completions \
  -H "Authorization: Bearer tk-your-first-test-key-abc123" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "gpt-4o",
    "messages": [{"role": "user", "content": "hello"}]
  }'

# 6. 确认 UsageEvent 日志产生（请求成功后约 1s）
aws logs filter-log-events \
  --log-group-name $LOG_GROUP \
  --filter-pattern '{ $.msg = "usage_event" }' \
  --start-time $(date -d '5 minutes ago' +%s000)
```

---

## 12. CloudWatch Logs Insights 常用查询

```sql
-- 错误分布（按节点）
fields @timestamp, node_id, msg
| filter level = "ERROR"
| stats count(*) as errors by node_id
| sort errors desc

-- 高延迟请求（首 Token > 3s）
fields @timestamp, node_id, ttfb_ms, provider_id, finish_reason
| filter ispresent(ttfb_ms) and ttfb_ms > 3000
| sort ttfb_ms desc
| limit 50

-- 追踪单次请求链路
fields @timestamp, msg, ttfb_ms, finish_reason, disconnect_stage, token_source
| filter request_id = "your-request-id-here"
| sort @timestamp asc

-- finish_reason 分布（质量分析）
fields finish_reason
| filter ispresent(finish_reason)
| stats count(*) as cnt by finish_reason
| sort cnt desc

-- Fallback 率（供应商稳定性）
fields is_fallback
| filter ispresent(is_fallback)
| stats count(*) as total, sum(is_fallback) as fallbacks by bin(5m)
| sort @timestamp asc

-- Token 估算 vs 精确值分布
fields token_source
| filter ispresent(token_source)
| stats count(*) as cnt by token_source
```

---

## 13. 故障排查速查

| 现象 | 原因 | 排查命令 |
|------|------|---------|
| 任务无法启动 | 镜像拉取失败 / 端口冲突 | `aws ecs describe-tasks ... --query 'tasks[0].stoppedReason'` |
| 启动即 fatal：`model_catalog required` | Redis 未初始化 | 重跑 `seed_redis.py`，检查 `REDIS_ADDR` 是否正确 |
| 启动日志 `using default HMAC secret` | Secrets Manager 注入失败 | 检查 Execution Role 是否有 `secretsmanager:GetSecretValue` |
| 日志不出现在 CloudWatch | 日志权限缺失 | 检查 Execution Role 是否有 `logs:PutLogEvents` |
| Redis 连接超时 | 安全组未放行 | ECS 实例 SG → ElastiCache SG 6379 inbound |
| 401 鉴权失败（key 确实正确） | `HMAC_SECRET` 与 seed 时不一致 | 确认 Secrets Manager 值与 `seed_redis.py` 中 `HMAC_SECRET` 完全一致 |
| ALB 健康检查失败 | 容器未就绪 / 端口映射错误 | Target Group 健康检查路径设为 `/live`，端口 `8080` |
| KMS 解密失败 | Task Role 权限 / Key Policy | 检查 Task Role 有 `kms:Decrypt`，Key Policy 允许该 Role |
