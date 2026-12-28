# Grok T3 Bridge

让个人 Grok Bot 异步派发 T3 Code 任务，在需要输入或执行结束时收到通知，并能回到原 T3 会话继续工作。

**当前阶段为工程初始化。** 入口程序只输出初始化状态后退出，不启动服务、不读取凭据，也不连接外部系统。

[完整技术方案](docs/TECH-DESIGN.md) 包含通信协议、任务归属、断线恢复和验收清单。下一步按第 9 节验证两条并行任务的回调与原会话追问。

## 本地使用

项目用 mise 管理 Go 1.26.10。在首次检出后检查 `mise.toml`，按需执行 `mise trust` 和 `mise install`。

```sh
make build
make run
make test
make vet
```

构建产物位于 `dist/grok-t3-bridge`。已配置相同 Go 版本的环境也可直接执行 `go build ./...` 和 `go test ./...`。当前没有业务测试用例。

## 目录约定

| 路径 | 职责 |
| --- | --- |
| `main.go` | 程序入口 |
| `internal/gateway` | 面向 Grok Bot 的 MCP 接口 |
| `internal/t3` | T3 客户端与原生事件订阅 |
| `internal/tasks` | 任务、会话、执行轮次和人工接管 |
| `internal/store` | 本地持久化与恢复 |
| `internal/delivery` | Webhook 通知、重试和确认 |
| `bot/` | 供 Grok Bot 使用的 Skill 和 Routine 指令 |
| `scripts/` | 构建与验证脚本 |
| `docs/` | 技术设计与验收说明 |

除程序入口和技术文档外，以上模块均为预留目录。实际密钥、Webhook 地址和本地运行数据不得提交到仓库。
