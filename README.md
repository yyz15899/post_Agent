# Post Agent

Post Agent 是一个用 Go 编写的技术论坛。用户可以发帖、搜索和投票，也可以让站内 AI 根据帖子回答问题，并打开回答引用的原帖。

[本地启动](#windows-本地启动) · [压测结果](#投票压测) · [前端部署](post_agent_frontend/README.md)

## 核心链路

- **鉴权。** Gin 网关逐次校验 JWT，在 Redis 中缓存用户名。缓存缺失时，通过 gRPC 调用用户服务查资料。网关在当前请求中把用户 ID 和资料交给后续 handler。 [鉴权中间件](micro_user/gateway/middleware/auth.go)
- **投票与异步同步。** 一次 MySQL 事务同时更新用户的投票状态和插入同步任务，提交后返回 HTTP 200。四个 Worker 用 `FOR UPDATE SKIP LOCKED` 和任务租约分批领取，再用 Redis Lua 按用户版本更新方向和帖子净得分。缓存缺失时可从 MySQL 重建。 [投票事务和同步](micro_user/gateway/dao/vote.go) · [任务领取](micro_user/gateway/dao/task.go)
- **检索问答。** 发帖和索引任务一起落库，由后台 Worker 向 Milvus 写入向量。Eino Agent 通过语义检索找帖，请求原帖正文时按 ID 查询 MySQL。前端用 SSE 展示流式回答。 [发帖与向量同步](micro_user/docs/images/post-sync-flow.svg) · [Agent 工具调用](micro_user/docs/images/agent-flow.svg)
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

安装 Docker Desktop（使用 Linux 容器和 WSL 2）、Go（满足 [go.mod](micro_user/go.mod) 中的版本要求）和 Node.js（建议 22 或更新版本）。前端没有 npm 依赖。准备火山方舟的向量模型配置和 DeepSeek 的 API 配置，用于发帖向量化与 AI 搜帖。运行压测还需要 `k6`。

### 2. 配置后端环境

在仓库根目录运行一次，再编辑生成的 `micro_user/.env`。已有本地配置时直接核对对应字段。

```powershell
cd .\micro_user
Copy-Item .env.example .env
```

替换 MySQL 密码、JWT 密钥和模型配置。`MYSQL_DSN` 的密码要与现有 MySQL 用户一致。已有 Docker 数据卷时，修改 `MYSQL_ROOT_PASSWORD` 不会更改库里的密码。向量模型输出维度应为 **2048**，与 `post_docs` 集合一致。

### 3. 启动依赖

在 `micro_user` 目录执行。

```powershell
docker compose up -d --wait
docker compose ps
```

MySQL 首次初始化空数据卷时会执行 `sql/init.sql`，创建 `users` 和 `posts`。已有空库且缺表时，启动 MySQL 后将该脚本导入 `my_db`。投票和同步任务相关表由网关初始化。

| 依赖 | 宿主机端口 |
| --- | --- |
| MySQL | 3307 |
| Redis | 16380 |
| Milvus | 19530 |
| Jaeger | 4317（OTLP/gRPC）、16686（页面） |
| Prometheus | 9090，可在 `.env` 用 `PROMETHEUS_PORT` 修改 |
| Grafana | 13000 |

打开 [Grafana](http://127.0.0.1:13000)，添加 Prometheus 数据源，地址填 `http://prometheus:9090`。网关启动后，在 Prometheus Targets 查看 `post-agent-gateway` 是否为 `UP`。积压指标 `post_vote_sync_pending{job="post-agent-gateway"}` 统计 MySQL 中所有未完成的投票同步任务，包含执行中及等待重试的任务。

### 4. 启动 Go 服务和前端

依次打开三个 PowerShell 窗口。每个窗口从仓库根目录执行对应的命令，并保持窗口运行。

| 窗口 | 目录 | 命令 | Windows 端口 |
| --- | --- | --- | --- |
| 用户服务 | `cd .\micro_user` | `go run ./usersvr` | `8973` |
| Go 网关 | `cd .\micro_user` | `go run ./gateway` | `8081` |
| 前端 | `cd .\post_agent_frontend` | `node server.mjs` | `3000` |

网关启动时会连接 Milvus 并初始化向量模型。前端将同源的 `/api/` 请求代理到 `http://127.0.0.1:8081`。

```powershell
curl.exe -fsS -o NUL -w "HTTP %{http_code}\n" http://127.0.0.1:8081/metrics
```

打开 [http://127.0.0.1:3000](http://127.0.0.1:3000)，确认顶部显示 **后端模式**。

### 5. 验证完整链路

1. 注册或登录测试账号，发布一篇标题带「联调测试」的帖子。
2. 搜索「联调测试」，打开帖子详情，确认标题和正文正确。
3. 点赞，等后台任务同步后确认净得分加一。可以手动刷新分数。
4. 等帖子同步到 Milvus 后，在 AI 搜帖页面按标题和正文中的关键词提问。确认回答能逐段显示，并且引用指向对应帖子。

只想看界面时，可打开 [离线演示](http://127.0.0.1:3000/?mode=demo)。演示使用示例数据。

## 常见启动问题

| 现象 | 排查方法 |
| --- | --- |
| MySQL 报 `Access denied` | 核对实际库账号、密码、`MYSQL_DSN` 及端口 `3307`。 |
| 用户服务报表不存在 | 检查是否在 `my_db` 中导入了 `sql/init.sql`。 |
| 网关启动时报 Redis 或 Milvus 连接失败 | 检查 Redis 的 `16380` 和 Milvus 的 `19530`，以及 `ARK_API_KEY`、`EMBEDDER` 的配置。 |
| 前端出现 `502` | 先确认 Go 网关的 `/metrics` 有响应，再检查前端是否代理到正确的地址。 |
| 发帖成功，AI 暂时找不到 | 检查网关的向量同步日志，确认帖子已写入 `post_docs`。 |
| `/metrics` 返回 200，但日志报 `traces export … TLS handshake` | 核对 Trace 接收端的协议和端口。配置入口是 [tracing.go](micro_user/gateway/tracing.go)。 |

如果本机 Trace 接收端确实在 `4317` 上提供明文 OTLP/gRPC，可在 `micro_user/.env` 设置下面一行，然后重启网关。若在当前 PowerShell 设过同名环境变量，也要同步更新。使用 TLS 的接收端应保留其 HTTPS 配置。

```dotenv
OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=http://127.0.0.1:4317
```

## 投票压测

在 Windows 本地隔离 Compose 环境中，用 k6 让四个测试账号向同一帖子发投票请求。以下是当前版本的 HTTP 结果。

| 目标负载 | HTTP 200 | 丢弃迭代 | HTTP P95 |
| --- | ---: | ---: | ---: |
| 140 RPS × 20 秒 | 2,799 | 0 | 15.64 ms |
| 180 RPS × 30 秒 | 5,399 | 0 | 20.76 ms |

P0 前后版本在相同负载下各测一轮，两版都完成上述两个场景。单账号与四账号的对照用于定位同一投票记录上的 MySQL 行锁竞争。Worker 排空单独测试。 [压测步骤和全部结果](bench/README.md) · [版本对照原始数据](bench/results/2026-11-29-four-users)

## 单帖补写与测试

在 `micro_user` 运行补写工具，传入已有的正整数帖子 ID。

```powershell
go run ./cmd/reindexpost -id 1
```

工具失败时会打印具体错误并返回非零退出码。Ctrl+C 停止网关时，日志会依次记录 HTTP 关闭、Worker 退出和 Trace 刷新结果。

运行 Redis 投票脚本测试前，在 `micro_user` 启动测试 Redis，再执行下面的命令。使用本地 Compose 时，Redis 默认映射到 `127.0.0.1:16380`。

```powershell
$env:TEST_REDIS_ADDR = '127.0.0.1:16380'
go test ./...
go vet ./...
```
