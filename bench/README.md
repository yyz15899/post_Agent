# 投票接口与 Worker 压测

先按[项目启动说明](../README.md#3-启动依赖)启动本地服务。使用独立的测试账号和帖子。默认向本机 `8081` 发请求，测试会写入投票和同步任务。

## 投票接口

在仓库根目录运行。四个账号在同一篇测试帖上轮流发请求，用于复现 180 RPS 的多账号场景。

```powershell
$env:POST_ID = Read-Host '测试帖子 ID'
$tokens = @(1..4 | ForEach-Object { Read-Host "第 $_ 个测试账号的 Token（不带 Bearer）" })
$env:VOTE_TOKENS = ConvertTo-Json -InputObject @($tokens) -Compress
$env:START_RPS = '180'
$env:TARGET_RPS = '180'
$env:RAMP_SECONDS = '1'
$env:HOLD_SECONDS = '29'
k6 run --summary-export=vote-summary.json bench/vote.js
Remove-Item Env:VOTE_TOKENS
```

单账号用 `VOTE_TOKEN` 传入一个令牌，确保当前终端的 `VOTE_TOKENS` 已移除。可用 `BASE_URL`、`MAX_VUS` 和 `VOTE_DIRECTION` 调整目标、VU 上限和投票方向。默认最多 100 个 VU，投票 P95 超过 500 ms 或失败率达到 1% 时，脚本会在门槛生效后提前停测。

记录实际 RPS、HTTP 200 数、丢弃迭代数、P95 和 P99。测试脚本用单一场景发送投票请求，`k6` 的丢弃迭代不会发送到网关。

## Worker 排空

用同一个测试帖，先确认 `/metrics` 中的 `post_vote_sync_pending` 为 0。使用单账号场景，以约 600 次请求跑一轮。

```powershell
$env:VOTE_TOKEN = Read-Host '测试账号 Token（不带 Bearer）'
$env:START_RPS = '20'
$env:TARGET_RPS = '20'
$env:RAMP_SECONDS = '1'
$env:HOLD_SECONDS = '29'
k6 run --summary-export=worker-drain-summary.json bench/worker-drain.js
Remove-Item Env:VOTE_TOKEN
```

脚本停压后每 250 ms 查询一次积压，直到观察到归零。`drain_observed_ms_after_load` 包含首个查询和采样开销。排空轮次的全局 HTTP 指标同时包含 `/metrics` 请求，报告接口延迟时使用纯投票轮次的数据。

## 实测记录

| 场景 | 结果 |
| --- | --- |
| P0 前后，四账号，140 RPS × 20 秒 | 两版各 2,799 次全部返回 200，零丢弃，P95 分别为 16.05 ms 和 15.64 ms。 |
| P0 前后，四账号，180 RPS × 30 秒 | 两版各 5,399 次全部返回 200，零丢弃，P95 分别为 21.46 ms 和 20.76 ms。 |
| 当前版，180 RPS，对比单账号和四账号 | 单账号 P95 688.94 ms，约 12 秒停测。四账号跑满 30 秒，P95 37.56 ms。MySQL 每次行锁等待均值约为 445 ms 和 6 ms。 |
| 当前版，单账号，200 RPS | 三次均触发延迟门槛，已完成请求全部返回 200。 |

前后版本对照在同一台 Windows 机器上使用隔离的 Compose 数据库，每个版本及负载组合各跑一轮。结果用于记录本地实测和诊断同一投票记录的行锁竞争。

- [四账号版本对照](results/2026-11-29-four-users/run-info.json)
- [单账号和四账号的行锁对照](results/2026-11-29-row-locks/run-info.json)
- [单账号容量复测和积压](results/2026-11-29-capacity/run-info.json)
- [单账号手动测试](results/2026-11-29-single-user)
- [历史结果](results/history)和[独立环境的 P0 联调](results/2026-11-28-p0)

![历史 Grafana 投票任务积压](results/history/grafana-worker-pending.png)

## 检索评测（Agent search_posts 调参）

Agent 的 `search_posts` 工具有两个硬编码参数：TopK（每次检索返回条数，`gateway/rag/retriever.go`）和相似度阈值（低于阈值的结果被过滤，`gateway/service/agent.go` 的 `minPostSimilarity`）。本节用固定试卷量化这两个参数的漏报与误报，让调参有数据依据。

**考生是检索器（Milvus + 向量模型），不涉及大模型。**

### 评测集

`bench/eval_questions.jsonl`，18 题，一行一题：

- **13 道正例**：`expected` 为答案帖 id，问法刻意改写、不带原词（测语义检索而非关键词匹配）。覆盖站内独立内容帖：星苔驿站 5 篇事实帖、goroutine 并发、MySQL 事务、RAG 原理、工具调用、冷萃咖啡、compose 部署、读书会口令等。
- **5 道负例**：`expected` 为 0，站内没有答案，检索应当返回空。其中两道是边界陷阱：「Kubernetes 怎么部署」（站内只有 compose，语义相近）和「Kafka 选型」（站内只有 Redis）——专门测语义最近但内容不同时会不会误召回。

### 指标

| 指标 | 判据 | 衡量 |
| --- | --- | --- |
| hit@1 | 返回第 1 名 == expected | 排序质量 |
| hit@k | expected 在返回的 k 条中任意位置 | 召回质量（决定 agent 能否作答） |
| 负例误召回 | expected=0 的题返回非空 | 阈值过滤是否放进了不相关内容 |

hit@k 低 = 漏报，agent 必然答不上或编造；误召回高 = 无关材料混进模型上下文，增加被带偏风险。

### 使用方法

```powershell
# 全量重建向量索引（仅语料变化时需要，删除 post_docs 后从 MySQL 全量重新入库）
go run ./cmd/evalretrieval -sync

# 跑评测（默认 topk=2, threshold=0.4）
go run ./cmd/evalretrieval

# 对比组示例
go run ./cmd/evalretrieval -topk 5 -threshold 0.45
```

评测脚本自带 sync 时会先删除 `post_docs` 再重建——collection 内容完全由 MySQL 推导，删除安全。

### 实测结果（topk=2）

| threshold | hit@1 | hit@k | 负例误召回 | 结论 |
| --- | --- | --- | --- | --- |
| 0.40（基线） | 11/13 | **13/13** | 2/5 | 召回满分 |
| 0.45 | 11/13 | 11~13/13（两次运行不一致） | 1/5 | 卡在抖动区间，最差运行丢 2 题 |
| 0.50 | 10/13 | 11/13 | 0/5 | 丢 2 题，换零误召回，不值 |

**决策：维持 TopK=2、阈值 0.40。** hit@k 已满分，topk=5 无提升空间；收紧阈值到 0.45/0.50 会丢掉相似度在 0.40~0.50 区间的真答案，而多出的 1~2 个误召回由生成端兜底（系统提示词明确「候选帖子都与问题无关时省略引用标记」）。**基线即最优，agent.go 参数未改动。**

### 两个发现

1. **近似检索的非确定性**：同参数两次运行 hit@k 不同（0.45 组 11 vs 13），单次评测带噪声。这是 ANN 索引的固有特性，规模化后可考虑多次运行取均值。
2. 命中判定依赖 Milvus 元数据里的 `post_id`，从 JSON 反序列化出来是 float64，需转字符串后再和 expected 比较，直接 `==` 比较恒为 false。
