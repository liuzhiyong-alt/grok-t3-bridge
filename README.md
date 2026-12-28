# Grok T3 Bridge

在个人 Grok Bot 私聊中同时派发多件事。Bridge 在 Mac 菜单栏或 Windows 系统托盘运行，按会话和轮次追踪 T3 Code，完成后由专用 Webhook 例程发回状态或短摘要。追问沿用原 T3 会话。

**个人版支持 Apple Silicon Mac 和 Windows x64**，已在 Apple Silicon 上完成两项 Scratch 乱序回调和原会话追问。只面向单个可信个人账号。Grok 连接器可能在账号内共享，无法证明具体调用者身份。请保留每次调用确认。受监督执行仍能访问用户环境，Scratch 不提供系统级隔离。

## 安装和连接

1. 从 [GitHub Release](https://github.com/liuzhiyong-alt/grok-t3-bridge/releases/latest) 下载。Mac 打开 DMG，拖到个人应用程序目录或「应用程序」，再双击。个人版使用临时签名，未通过 Apple 公证。不要关闭系统安全保护。Windows x64 把 EXE 放在可写的固定目录，双击启动，需要 WebView2。Windows 版尚未完成 Grok 与 T3 真机联调。
2. 启动 T3 Code，在「连接与设置」选择「连接 T3」。在 T3 登录页选择 **Supervised** 并使用本机的配对码。返回应用选择模型。
3. 在 Grok Bot 桌面应用添加自定义连接器，名称建议用 GrokT3Bridge，选择「命令 → 这台电脑」。从设置复制完整可执行路径，Mac 参数留空，Windows 参数填 `--mcp`。按需将 [Skill](bot/skill.md) 加给个人 Bot。让 Bot 调用 `bridge_ping`，对照私聊和本机显示的随机码，核对「连接校验码」后点「确认一致」。新一次 ping 会刷新校验码，已验证的连接无需重复操作。
4. 让个人 Bot 按[例程指令](bot/routine.md)创建仅 Webhook 触发的专用例程。打开例程详情，用复制按钮将地址、密钥分别粘贴到 Bridge 原生安全框，输入私聊里收到的校验码。没有例程可明确选用仅查询模式。
5. 点击「启用派单」。默认只发任务状态，个人非敏感内容可开启简短结论。例程每次执行会消耗 Grok 用量。Webhook 已受理仅表示请求获得响应，实际送达需在 Grok 查证。

举例说「交给 T3 做两件独立的 Scratch 任务，分别用一句话描写松林和海湾。只写作，不用工具。先给我回执」。随后可以换话题，完成后再说「海湾那件改写成诗，在原会话继续」。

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

- Mac 的凭据和加密密钥保存在当前用户钥匙串。Windows 使用当前用户 DPAPI、LocalAppData 下的 Grok T3 Bridge 目录及仅限当前用户的命名管道。Mac 的 SQLite 和 Unix socket 位于当前用户的 Library/Application Support/Grok T3 Bridge。不要把运行目录复制进仓库。
- 后台不对公网暴露端口。授权回调仅临时监听回环地址。新派单依赖 Grok 桌面端，Mac 休眠或退出期间不能保证实时通知。
- 先暂停派单和通知，核对在途任务。移除 Grok 连接器、Skill，暂停例程，并在 T3 撤销 Bridge 授权。关闭登录启动后退出应用。仅移到废纸篓不会撤销云端授权。
- 任务核对、分页读取、本机发现、OAuth 客户端及自动更新的部分逻辑源自 Kitchen Pass 的 b91efd0 版本，保留其 [MIT 许可](docs/KITCHEN-PASS-LICENSE)。

参阅 [v3 技术设计](docs/TECH-DESIGN-v3.md)、[分段验证](docs/TECH-DESIGN-v2.md) 和 [初始方案](docs/TECH-DESIGN.md)。设计中的放行条件不代表均已交付。

## 个人版和团队签名版

- 个人临时签名版在用户同意开启后，写入当前用户的 `~/Library/LaunchAgents/app.grokt3.bridge.personal.plist`。切换开关会重启菜单栏服务。异常退出由 launchd 恢复，正常退出后保持停止，重新打开应用或下次登录可恢复。
- 具有 Apple 团队身份的正式签名版使用 SMAppService。切换签名类型或移动安装目录前，先在旧应用关闭登录启动。两种方式均不修改 T3 和 Grok 本身的启动项。
- 原会话跳转、通知、搜索、清理与重新核对均在应用内操作。默认清理 7 天以前已结束任务的正文，30 天清除其映射和去重记录。有积压或待核对的任务保留。
- 个人项目试用需要在设置中登记一个已在 T3 打开的个人 Git 项目。只在用户明确要求开发时使用 `target: {"project_alias":"personal","intent":"develop"}`。核对项目和主干后请求独立工作树，项目任务只传状态。未提供可强制只读的执行权限时，拒绝 inspect。

详细边界和证据见[本地验收记录](docs/LOCAL-ACCEPTANCE.md)。
