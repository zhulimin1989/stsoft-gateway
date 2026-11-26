 ---
  前置检查(3 个,缺一不可)

  前置 1:确认 IAM auth 在集群上已经生效

  CLUSTER_ARN="arn:aws:kafka:us-east-1:654654182678:cluster/tokengateway-event-cluster/358498c3-0d9e-4910-8bc4-b9e19649520d-10"

  aws kafka describe-cluster --cluster-arn "$CLUSTER_ARN" \
    --query 'ClusterInfo.ClientAuthentication.Sasl' --output json

  期望输出:

  {
      "Scram": {"Enabled": true},
      "Iam":   {"Enabled": true}    ← 这一行必须是 true
  }

  Iam.Enabled 还是 false 的话:之前的 update-security 没跑或还没完成。回 CloudShell 跑那条 update-security 命令,等 describe-cluster-operation 显示
  UPDATE_COMPLETE 再继续。

  前置 2:EC2 instance role 有 kafka-cluster 权限

  # 看当前 EC2 用的是哪个 role
  aws sts get-caller-identity

  输出里 Arn 形如 arn:aws:sts::654654182678:assumed-role/<role-name>/i-xxx。

  把这段 policy 附给 <role-name>(在 IAM Console → Roles → 找到这个 role → Add inline policy):

  {
    "Version": "2012-10-17",
    "Statement": [{
      "Effect": "Allow",
      "Action": [
        "kafka-cluster:Connect",
        "kafka-cluster:AlterCluster",
        "kafka-cluster:DescribeCluster",
        "kafka-cluster:DescribeTopic",
        "kafka-cluster:DescribeGroup"
      ],
      "Resource": [
        "arn:aws:kafka:us-east-1:654654182678:cluster/tokengateway-event-cluster/*"
      ]
    }]
  }

  附完不用重启 EC2,IAM 变更秒级生效。

  前置 3:跨 VPC 连通性测试

  # 替换成你 3 个真实的 advertised broker 地址(注意是 14001-14003,不是 bootstrap 那 3 个)
  for hp in "b-1.<...>:14001" "b-2.<...>:14002" "b-3.<...>:14003"; do
    HOST="${hp%:*}"
    PORT="${hp##*:}"
    echo -n "$hp ... "
    timeout 3 bash -c "</dev/tcp/$HOST/$PORT" 2>/dev/null && echo OK || echo FAIL
  done

  ┌──────────────┬──────────────────────────────────────────┬──────────────────────────────────────────────────────────────────────────────────────────┐
  │     输出     │                   含义                   │                                          下一步                                          │
  ├──────────────┼──────────────────────────────────────────┼──────────────────────────────────────────────────────────────────────────────────────────┤
  │ 3 个都 OK    │ 直接往下                                 │ ✅                                                                                       │
  ├──────────────┼──────────────────────────────────────────┼──────────────────────────────────────────────────────────────────────────────────────────┤
  │ 任何一个     │ 跨 VPC 网络问题,kafka-acls 很可能        │ 还是先跑试试(有的 admin 操作只走 bootstrap),不行就开网络工单或换路径 B(MSK VPC 起临时    │
  │ FAIL         │ timeout                                  │ EC2)                                                                                     │
  └──────────────┴──────────────────────────────────────────┴──────────────────────────────────────────────────────────────────────────────────────────┘

  ---
  主流程:Docker 镜像 + kafka-acls

  步骤 1:建一个带 msk-iam-auth JAR 的 Docker 镜像(一次性)

  mkdir -p ~/kafka-iam && cd ~/kafka-iam

  cat > Dockerfile <<'EOF'
  FROM bitnami/kafka:latest
  USER root
  RUN curl -fL -o /opt/bitnami/kafka/libs/aws-msk-iam-auth-2.2.0-all.jar \
    https://github.com/aws/aws-msk-iam-auth/releases/download/v2.2.0/aws-msk-iam-auth-2.2.0-all.jar
  USER 1001
  EOF

  docker build -t kafka-iam:local .

  docker build 输出最后一行应该是 Successfully tagged kafka-iam:local。失败的话看是不是 GitHub 拉 JAR 时网络抽风,重试一下 build 即可。

  步骤 2:准备 IAM 鉴权 properties

  cat > ~/iam.properties <<'EOF'
  security.protocol=SASL_SSL
  sasl.mechanism=AWS_MSK_IAM
  sasl.jaas.config=software.amazon.msk.auth.iam.IAMLoginModule required;
  sasl.client.callback.handler.class=software.amazon.msk.auth.iam.IAMClientCallbackHandler
  EOF
  chmod 600 ~/iam.properties

  步骤 3:设 bootstrap 变量

  # 替换成你 3 个真实的 bootstrap 地址(就是前置 3 里 nc 通的那 3 个),逗号分隔
  BOOTSTRAP="boot-ko7XXXXX.kafka.us-east-1.amazonaws.com:14100,boot-l3yXXXXX.kafka.us-east-1.amazonaws.com:14099,boot-7qkXXXXX.kafka.us-east-1.amazonaws.com
  :14098"

  步骤 4:验证 IAM 通路(关键里程碑)

  docker run --rm --network host \
    -v ~/iam.properties:/iam.properties:ro \
    -e AWS_REGION=us-east-1 \
    kafka-iam:local \
    kafka-acls.sh --bootstrap-server "$BOOTSTRAP" \
      --command-config /iam.properties \
      --list

  4 种结果:

  ┌────────────────────────────────────────────────────────────────┬───────────────────────────────────┬───────────────────────────────────────────────┐
  │                              输出                              │               含义                │                     处理                      │
  ├────────────────────────────────────────────────────────────────┼───────────────────────────────────┼───────────────────────────────────────────────┤
  │ 几秒内返回,显示空 ACL 列表 或 类似 Current ACLs for ...        │ ✅ IAM 通路 OK,可以下一步         │ 继续                                          │
  ├────────────────────────────────────────────────────────────────┼───────────────────────────────────┼───────────────────────────────────────────────┤
  │ ClusterAuthorizationException                                  │ EC2 instance role 没附前置 2 的   │ 回前置 2                                      │
  │                                                                │ policy                            │                                               │
  ├────────────────────────────────────────────────────────────────┼───────────────────────────────────┼───────────────────────────────────────────────┤
  │ 长时间 hang 最后 timeout                                       │ 前置 1(IAM 没开)或 前置 3(broker  │ 回前置 1/3                                    │
  │                                                                │ 不通)                             │                                               │
  ├────────────────────────────────────────────────────────────────┼───────────────────────────────────┼───────────────────────────────────────────────┤
  │ ClassNotFoundException:                                        │ 镜像 build 时 JAR 没下载成功      │ 删镜像重 build:docker rmi kafka-iam:local     │
  │ software.amazon.msk.auth.iam.IAMLoginModule                    │                                   │ 再跑步骤 1                                    │
  └────────────────────────────────────────────────────────────────┴───────────────────────────────────┴───────────────────────────────────────────────┘

  步骤 5:批量加 ACL(5 topic + 1 group)

  PRINCIPAL="User:tokenplatform_kafka_user"
  GROUP="ruidong-billing-usage"
  TOPICS=(request_event usage_event error_event gateway_event ops_event)

  # 抽出公共部分
  kacls() {
    docker run --rm --network host \
      -v ~/iam.properties:/iam.properties:ro \
      -e AWS_REGION=us-east-1 \
      kafka-iam:local \
      kafka-acls.sh --bootstrap-server "$BOOTSTRAP" \
        --command-config /iam.properties "$@"
  }

  # 5 条 topic ACL
  for t in "${TOPICS[@]}"; do
    echo "==> granting $t"
    kacls --add \
      --allow-principal "$PRINCIPAL" \
      --operation Read --operation Describe \
      --topic "$t"
  done

  # 1 条 group ACL
  echo "==> granting group $GROUP"
  kacls --add \
    --allow-principal "$PRINCIPAL" \
    --operation Read \
    --group "$GROUP"

  每跑一次 --add 应该输出类似:
  Adding ACLs for resource `ResourcePattern(resourceType=TOPIC, name=request_event, ...)`:
    (principal=User:tokenplatform_kafka_user, host=*, operation=READ, permissionType=ALLOW)
    (principal=User:tokenplatform_kafka_user, host=*, operation=DESCRIBE, permissionType=ALLOW)

  Current ACLs for resource ... :
    (... 同上两行)

  步骤 6:验证 ACL 都落上了

  kacls --list --principal "$PRINCIPAL"

  期望:共 6 条 ACL(5 个 topic 各一条 + 1 group 一条)。条数对不上说明步骤 5 里某条命令 fail 了,翻 scrollback 看哪个 topic 漏了重跑那一个。

  ---
  收尾:验证 billing-api 能真的读 topic

  这一步要从 billing-api 容器内部跑(不是 vpc2 EC2),因为测的是 SCRAM 凭证 + 跨 VPC 真实消费路径:

  # 进 billing-api 容器
  docker exec -it codesphere-billing-api /bin/sh

  # 在容器内:用 SCRAM 凭证试拉 metadata(kcat 容器里应该有,没有就先装)
  kcat -b "<BOOTSTRAP>" \
    -X security.protocol=SASL_SSL \
    -X sasl.mechanism=SCRAM-SHA-512 \
    -X sasl.username=tokenplatform_kafka_user \
    -X sasl.password='<密码>' \
    -L -t request_event

  期望:列出 partition + leader,不报 Topic authorization failed。

  报 Topic authorization failed → 回 vpc2 EC2 跑步骤 6 看 ACL 数量。
  列出但是 leader 后面跟着 broker 地址 14001-14003,然后消费时长时间 hang → 跨 VPC 网络问题(前置 3 没修彻底),开网络工单。
  列出且消费正常 → ✅ 大功告成,可以 BILLING_USAGE_KAFKA_ENABLED=true + 重启 billing。

  ---
  一图流的决策点

  现在 → 前置1 (IAM 开了么)
         ├─ NO  → CloudShell 跑 update-security,等 UPDATE_COMPLETE
         └─ YES → 前置2 (EC2 role 权限)
                  ├─ NO  → IAM Console 加 inline policy
                  └─ YES → 前置3 (nc 测 14001-14003)
                           ├─ FAIL → 先尝试,不行就开网络工单
                           └─ OK   → 步骤 1 (build 镜像)
                                     → 步骤 2-3 (准备 props + bootstrap)
                                     → 步骤 4 (验证 IAM ACL --list)
                                     → 步骤 5 (加 6 条 ACL)
                                     → 步骤 6 (verify)
                                     → 收尾 (billing-api 容器内 SCRAM 验证)

  ---
  从前置 1 开始跑,每一步出问题贴回来,我帮你判断。或者你顺到哪一步出岔了再贴当时的输出。