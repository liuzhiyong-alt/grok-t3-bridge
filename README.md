# Grok T3 Bridge

在 Grok Bot 私聊中使用本机 T3 Code 的原生 MCP 工具。Bridge 同时提供按需求准备工作区、异步派单和结果通知。原生启动会话、发送消息和带附件发送消息返回执行轮次时自动跟踪，运行中补充同一轮消息只回报一次。

## 安装和连接

1. 从 [GitHub Release](https://github.com/liuzhiyong-alt/grok-t3-bridge/releases/latest) 下载对应版本。Mac 支持 Apple Silicon，Windows x64 需要 WebView2。使用源码开发版可在 Mac 执行 `make build`，再打开 dist 中的应用。
2. 启动 T3 Code，在 Bridge 的「连接与设置」连接 T3。按需要选择 T3 授权。T3 的项目创建、更新和删除要求 Full Access。新会话默认 Full Access，明确指定其他模式时沿用指定值。模型优先使用调用方选择，其次使用 T3 默认值。若 T3 明确缺少默认模型，异步派单可复用旧版保存的模型。
3. 在 Grok 桌面端添加「命令 → 这台电脑」连接器，复制设置中的可执行路径。Mac 参数留空，Windows 参数填 `--mcp`。把 [Skill](bot/skill.md) 加给自己的 Bot。升级后刷新连接器的工具列表和 Skill。
4. 需要主动回报时按[例程说明](bot/routine.md)创建 Webhook 例程，把地址和密钥填入 Bridge 并核验试发消息。例程会消耗 Grok 用量。没有配置通知也可派单、查询和继续会话。

## 日常使用

- “让 T3 分别调查两件事，做好告诉我。” 可直接用 T3 工具，也可通过 `task_submit` 异步提交。用 `task_list`、`task_get` 定位回执，`task_followup` 继续原会话。通过 `task_track` 补充跟踪在 T3 里启动的执行。
- “开订单导出需求，用后台和前端两个仓，先出方案。” 给 `task_submit` 传 `workspace`，例如 `{"name":"订单导出","repositories":["backend","frontend"],"branch":"feat/order-export"}`。默认从 `~/develop/code-space` 取原仓，在 `~/develop/workspaces/订单导出` 下创建各仓工作树，将父目录注册为 T3 项目并从项目根启动会话。根目录可在应用中修改。
- `workspace_prepare` 只准备需求。用 `workspace_list` 找到已登记的需求。已有项目也可直接通过 T3 原生工具查找、归档或删除。移除 T3 项目后，磁盘工作树另行清理。
- 通知与原生结果独立。完整结果可通过 T3 原生会话读取工具获取。Webhook 受理后可在 Grok 确认送达。授权到期时重新连接，Bridge 继续核对原任务。

## 自动更新

正式版在启动时和每 6 小时检查一次 GitHub 最新正式版。可在「连接与设置 → 软件更新」手动检查。私有仓库需要先安装 GitHub CLI 并用有读取权限的账号登录 github.com。Mac 支持 Homebrew 默认位置，Windows 支持 GitHub CLI 默认安装目录。Bridge 通过 CLI 获取本仓库的版本与资产，不持有 GitHub 令牌。

- 新版本自动下载，核对平台、版本、文件大小和 GitHub 提供的 SHA-256。Mac 使用 ZIP 整包升级，另做代码签名校验。Windows 更新单个 EXE。若无法写入当前目录，请退出并手动替换。
- 选择「安装并重启」后还需本机确认。有在途任务时会拒绝安装。发起重启失败时尝试回滚，无法保证新进程启动后运行无异常。可稍后提醒，当前版本提醒暂停 72 小时。
- 保持安装路径不变，保留原有配置、任务记录和连接器命令。更新后 macOS 可能再次询问钥匙串授权。旧版本没有自动更新入口，首次请退出后手动替换。

## 从源码构建

需要 Apple Silicon Mac、macOS 13+、Xcode 命令行工具和 mise 管理的 Go 1.26.10。项目使用 Wails v3 和 SQLite，前端随二进制内嵌。检查 mise.toml 后按需执行 mise trust 和 mise install。

```sh
make test
make race
make vet
make build
make dmg
```

本机构建默认标记为 dev，不检查更新。构建目录为 dist，安装包名称为 Grok T3 Bridge.dmg。可通过 SIGN_IDENTITY 指定现有的签名身份。签名后仍需另行公证才能对外分发。升级前请停止派单并退出旧应用，再在同一位置替换。临时签名变化时钥匙串可能要求重新授权。

发布时推送正式版本标签（如 `v0.2.0`），GitHub Actions 在 macOS 和 Windows 各自测试和打包，校验 MCP 握手后发布 DMG、ZIP、EXE 和 SHA256SUMS。可以在 Mac 设置 `BRIDGE_TEST_OLD_APP` 为旧版应用完整路径后执行 `go test -count=1 -v ./internal/update -run TestPublishedUpgrade`，仅替换临时副本。

## 数据与停用

- 从 v0.3.2 起，Mac 钥匙串只保留数据库主密钥，T3 授权和 Webhook 通过现有 AES-GCM 加密记录保存。首次升级会读取旧条目，写入并回读验证后清理，期间可能多次请求授权。清理中断可重启继续，降回旧版需要重新配置连接。Windows 使用当前用户 DPAPI、LocalAppData 下的 Grok T3 Bridge 目录及仅限当前用户的命名管道。Mac 的 SQLite 和 Unix socket 位于当前用户的 Library/Application Support/Grok T3 Bridge。不要把运行目录复制进仓库。
- 后台不对公网暴露端口。授权回调仅临时监听回环地址。新派单依赖 Grok 桌面端，Mac 休眠或退出期间不能保证实时通知。
- 先暂停派单和通知，核对在途任务。移除 Grok 连接器、Skill，暂停例程，并在 T3 撤销 Bridge 授权。关闭登录启动后退出应用。仅移到废纸篓不会撤销云端授权。
- 任务核对、分页读取、本机发现、OAuth 客户端及自动更新的部分逻辑源自 Kitchen Pass 的 b91efd0 版本，保留其 [MIT 许可](docs/KITCHEN-PASS-LICENSE)。

参阅 [v4 技术方案](docs/TECH-DESIGN-v4.md)、[v3 技术设计](docs/TECH-DESIGN-v3.md)、[分段验证](docs/TECH-DESIGN-v2.md) 和 [初始方案](docs/TECH-DESIGN.md)。设计中的放行条件不代表均已交付。

## 个人版和团队签名版

- 个人临时签名版在用户同意开启后，写入当前用户的 `~/Library/LaunchAgents/app.grokt3.bridge.personal.plist`。切换开关会重启菜单栏服务。异常退出由 launchd 恢复，正常退出后保持停止，重新打开应用或下次登录可恢复。
- 具有 Apple 团队身份的正式签名版使用 SMAppService。切换签名类型或移动安装目录前，先在旧应用关闭登录启动。两种方式均不修改 T3 和 Grok 本身的启动项。
- 原会话跳转、通知、搜索、清理与重新核对均在应用内操作。默认清理 7 天以前已结束任务的正文，30 天清除其映射和去重记录。有积压或待核对的任务保留。

历史版本的 Scratch 实机结果见[本地验收记录](docs/LOCAL-ACCEPTANCE.md)。
