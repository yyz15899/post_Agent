# Post Agent

Post Agent 是一个用 Go 编写的技术论坛。用户可以发帖、搜索和投票，也可以让站内 AI 根据帖子回答问题，并打开回答引用的原帖。

[本地启动](#windows-本地启动) · [压测结果](#投票压测) · [前端部署](post_agent_frontend/README.md)

## 核心链路

- **鉴权。** Gin 网关逐次校验 JWT，在 Redis 中缓存用户名。缓存缺失时，通过 gRPC 调用用户服务查资料。网关在当前请求中把用户 ID 和资料交给后续 handler。 [鉴权中间件](micro_user/gateway/middleware/auth.go)
- **投票与异步同步。** 一次 MySQL 事务同时更新用户的投票状态和插入同步任务，提交后返回 HTTP 200。四个 Worker 用 `FOR UPDATE SKIP LOCKED` 和任务租约分批领取，再用 Redis Lua 按用户版本更新方向和帖子净得分。缓存缺失时可从 MySQL 重建。 [投票事务和同步](micro_user/gateway/dao/vote.go) · [任务领取](micro_user/gateway/dao/task.go)
- **检索问答。** 发帖和索引任务一起落库，由后台 Worker 向 Milvus 写入向量。Eino Agent 通过 Milvus 语义检索找帖，过滤低相似度的候选，并可按 ID 从 MySQL 读取原帖正文。通过 SSE 推送最终回答和引用，支持打开原帖。单个网关进程内按用户限流，每人最多积攒 3 个令牌，每 10 秒补 1 个，每次提问消耗 1 个。 [发帖与向量同步](micro_user/docs/images/post-sync-flow.svg) · [Agent 工具调用](micro_user/docs/images/agent-flow.svg)
- **关停和观测。** 网关先排空 HTTP，再取消 Worker 并刷新 Trace。通过 Prometheus 查看投票任务积压，通过 Jaeger 查看请求和后台同步各阶段。 [网关入口](micro_user/gateway/main.go)

## 目录结构

```text
post_Agent/
├── micro_user/           Go 后端、数据库脚本和 Docker Compose 配置
├── post_agent_frontend/  前端页面、本地代理和 Nginx 示例
├── bench/               k6 脚本和压测原始结果
└── README.md
```

## Windows 本地启动

### 1. 准备环境

安装 Docker Desktop（使用 Linux 容器和 WSL 2）。准备火山方舟的向量模型配置和 DeepSeek 的 API 配置，用于发帖向量化与 AI 搜帖。在宿主机运行补写工具和 Go 测试时，安装满足 Go 模块要求的版本。压测需要 `k6`。 [go.mod](micro_user/go.mod)

### 2. 配置后端环境

在仓库根目录执行下面的命令，然后编辑 `micro_user/.env`。

```powershell
cd .\micro_user
if (-not (Test-Path -LiteralPath .env)) {
    Copy-Item .env.example .env
}
```

填写 `MYSQL_ROOT_PASSWORD`、`JWT_SECRET`、`ARK_API_KEY`、`EMBEDDER`、`DEEPSEEK_API_KEY` 和 `MODEL_LLM`。Compose 用 `MYSQL_ROOT_PASSWORD` 生成容器内的 MySQL 连接配置。已有 MySQL 数据卷时，填写数据库中实际使用的密码。向量模型输出应为 **2048 维**，与 `post_docs` 集合一致。

### 3. 启动整套项目

在 `micro_user` 目录执行。

```powershell
docker compose up -d --build --wait
docker compose ps
```

Compose 会启动用户服务、Go 网关、前端和依赖。MySQL 首次初始化空数据卷时会执行 `sql/init.sql`，创建 `users` 和 `posts`。已有数据库缺表时，将该脚本导入 `my_db`。投票和同步任务相关表由网关初始化。

| 服务 | 访问地址 |
| --- | --- |
| 前端 | `http://127.0.0.1:3002` |
| Go 网关 | `http://127.0.0.1:8081` |
| 用户服务 | Compose 网络内 `usersvr:8973` |
| MySQL | `127.0.0.1:3307` |
| Redis | `127.0.0.1:16380` |
| Milvus | `127.0.0.1:19530` |
| Jaeger | `http://127.0.0.1:16686`，OTLP/gRPC 端口为 `4317` |
| Prometheus | `http://127.0.0.1:9090`，宿主机端口可在 `.env` 用 `PROMETHEUS_PORT` 修改 |
| Grafana | `http://127.0.0.1:13000` |

### 4. 验证完整链路

先检查网关是否有响应。

```powershell
curl.exe -fsS -o NUL -w "HTTP %{http_code}\n" http://127.0.0.1:8081/metrics
```

1. 打开 [论坛首页](http://127.0.0.1:3002)，确认顶部显示 **后端模式**。
2. 注册或登录测试账号，发布一篇标题带「联调测试」的帖子。
3. 搜索「联调测试」，打开帖子详情，确认标题和正文正确。
4. 点赞，等后台任务同步后确认净得分加一。可以手动刷新分数。
5. 等帖子同步到 Milvus 后，在 AI 搜帖页面按标题和正文中的关键词提问。确认能收到最终回答，并打开回答所引用的原帖。

只想看界面时，可打开 [离线演示](http://127.0.0.1:3002/?mode=demo)。演示使用示例数据。

### 5. 查看监控

Prometheus 在 Compose 网络中通过 `gateway:8081` 采集网关指标。打开 Prometheus 的 Targets 页面，确认 `post-agent-gateway` 为 `UP`。在 Grafana 中添加 Prometheus 数据源，地址填 `http://prometheus:9090`。 [打开 Grafana](http://127.0.0.1:13000)

指标 `post_vote_sync_pending{job="post-agent-gateway"}` 统计 MySQL 中所有未完成的投票同步任务，包含执行中及等待重试的任务。

## 常见启动问题

| 现象 | 排查方法 |
| --- | --- |
| MySQL 报 `Access denied` | 核对 MySQL 密码与 `.env` 中的 `MYSQL_ROOT_PASSWORD` 是否一致。 |
| 用户服务报表不存在 | 检查是否在 `my_db` 中导入了 `sql/init.sql`。 |
| 网关报 Redis 或 Milvus 连接失败 | 用 `docker compose ps` 查看依赖的健康状态，用 `docker compose logs gateway redis milvus` 查看具体错误。 |
| 前端出现 `502` | 先检查网关的 `/metrics`，再查看 `docker compose logs frontend gateway`。 |
| 发帖成功，AI 暂时找不到 | 检查网关的向量同步日志，确认帖子已写入 `post_docs`。 |
| `/metrics` 返回 200，但日志报 `traces export … TLS handshake` | 核对 Trace 接收端的协议和端口。Compose 中的网关使用 `http://jaeger:4317`。配置入口见 [tracing.go](micro_user/gateway/tracing.go)。 |

## 投票压测

在 Windows 本地隔离 Compose 环境中，用 k6 让四个测试账号向同一帖子发投票请求。以下是 2026-11-29 测得的 P0 修改后 HTTP 结果。

| 目标负载 | HTTP 200 | 丢弃迭代 | HTTP P95 |
| --- | ---: | ---: | ---: |
| 140 RPS × 20 秒 | 2,799 | 0 | 15.64 ms |
| 180 RPS × 30 秒 | 5,399 | 0 | 20.76 ms |

P0 前后版本在相同负载下各测一轮，两版都完成上述两个场景。单账号与四账号的对照用于定位同一投票记录上的 MySQL 行锁竞争。Worker 排空单独测试。 [压测步骤和全部结果](bench/README.md) · [版本对照原始数据](bench/results/2026-11-29-four-users)

## 单帖补写与测试

在宿主机的 `micro_user` 目录运行补写工具，传入已有的正整数帖子 ID。`.env` 中的 `MYSQL_DSN` 需使用宿主机可以访问的数据库地址。使用本地 Compose 时，MySQL 默认映射到 `127.0.0.1:3307`。

```powershell
go run ./cmd/reindexpost -id 1
```

工具失败时会打印具体错误并返回非零退出码。运行 `docker compose stop gateway` 停止容器中的网关时，可通过 `docker compose logs gateway` 查看 HTTP 关闭、Worker 退出和 Trace 刷新结果。

启动测试 Redis 后，在宿主机的 `micro_user` 目录执行下面的命令。使用本地 Compose 时，Redis 默认映射到 `127.0.0.1:16380`。如需运行 MySQL 并发领取测试，在执行 `go test` 前将 `TEST_MYSQL_DSN` 设为测试库的 DSN。

```powershell
$env:TEST_REDIS_ADDR = '127.0.0.1:16380'
go test ./...
go vet ./...
```
