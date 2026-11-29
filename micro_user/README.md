# micro_user
一个基于 gin框架与grpc通信的小型论坛,支持用户登录和发post
站内智能体基于用户问题智能查找相关post并总结内容

项目接入Eino智能体框架,ds智能体(可自己更换密钥或模型),Milvus(向量数据库)实现语义检索
新发布的post通过后台worker写入milvus

## 技术栈

| 技术 | 作用 |
| --- | --- |
| GO | 开发语言 |
| Gin | 开发框架,提供HTTP接口,调用grpc服务 |
| GRPC | 微服务框架,负责网关与用户服务通信 |
| Protobuf | 用于生成代码(可被路由的代码) |
| ORM + mysql | 向数据库中存储数据 |
| milvus | 存储向量数据 |
| golang-JWT | 鉴权中间件 |

## 核心功能

- 用户注册、登录与身份认证
- 创建帖子和查询帖子
- 根据用户问题检索站内帖子并生成回答
- 新帖异步同步至 Milvus，失败后通过 Worker 重试

## 帖子创建与异步同步流程

![帖子创建与异步同步流程图](docs/images/post-sync-flow.svg)

## Agent 工具调用流程

![Agent与向量数据库联接图](docs/images/agent-flow.svg)


## 本地运行

参考[仓库启动说明](../README.md#windows-本地启动)，在 `micro_user` 目录配置 `.env` 并启动 Compose。然后分别启动用户服务和网关。

```powershell
go run ./usersvr
```

```powershell
go run ./gateway
```

单帖补写用 `go run ./cmd/reindexpost -id 1`，其中 `1` 替换为实际帖子 ID。投票和 Worker 压测见 [bench/README.md](../bench/README.md)。
