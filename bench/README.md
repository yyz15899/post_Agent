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
