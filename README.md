# Grok T3 Bridge

在 Grok Bot 私聊中使用本机 T3 Code 的原生 MCP 工具。Bridge 同时提供按需求准备工作区、异步派单和结果通知。原生启动会话、发送消息和带附件发送消息返回执行轮次时自动跟踪，运行中补充同一轮消息只回报一次。

## 安装和连接

1. 从 [GitHub Release](https://github.com/liuzhiyong-alt/grok-t3-bridge/releases/latest) 下载对应版本。Mac 支持 Apple Silicon，Windows x64 需要 WebView2。使用源码开发版可在 Mac 执行 `make build`，再打开 dist 中的应用。
2. 启动 T3 Code，在 Bridge 的「连接与设置」连接 T3。按需要选择 T3 授权。T3 的项目创建、更新和删除要求 Full Access。新会话默认 Full Access，明确指定其他模式时沿用指定值。模型优先使用调用方选择，其次使用 T3 默认值。若 T3 明确缺少默认模型，异步派单可复用旧版保存的模型。
3. 在 Grok 桌面端添加「命令 → 这台电脑」连接器，复制设置中的可执行路径。Mac 参数留空，Windows 参数填 `--mcp`。在设置中分别复制[描述](bot/description.md)和 Skill 正文到私人技能「T3 任务协作」。正文已经合并[协作规则](bot/skill.md)、[工作区](bot/references/workspace.md)和[选模说明](bot/references/models.md)。升级后刷新连接器工具列表和对应模板。
4. 可按需合并主 Bot 的[角色描述](bot/chief.md)和[长期偏好](bot/memory.md)。在「管理 → 知识 → 参考资料」单独上传 [tutu-stack.md](bot/references/tutu-stack.md)，供特殊任务查阅。工程插件由 T3 运行时加载。参考资料独立更新，不会随 Bridge 自动同步。
5. 需要主动回报时让个人主 Bot 创建 Webhook 例程，使用[例程指令](bot/routine.md)，把地址和密钥填入 Bridge 并核验试发消息。已有例程只更新指令，保留原触发方式和目标。例程会消耗 Grok 用量。没有配置通知也可派单、查询和继续会话。

## 日常使用

- “让 T3 分别调查两件事，做好告诉我。” 可直接用 T3 工具，也可通过 `task_submit` 异步提交。用 `task_list`、`task_get` 定位回执，先读原会话的最新决定。用 `t3_thread_send` 的 `mode=queue` 只传增量，撤回授权立即用 `steer` 并核对队列、子任务和外部操作。`task_followup` 保留严格的旧轮次检查。
- “在订单导出需求中修改后台和前端两个仓。” 给 `task_submit` 传 `workspace`，例如 `{"name":"tut-123-order-export","repositories":["backend","frontend"],"branch":"feat/tut-123-order-export"}`。默认从 `~/develop/code-space` 取原仓，在 `~/develop/workspaces/tut-123-order-export` 下创建各仓工作树，将父目录注册为 T3 项目并从项目根启动会话。根目录可在应用中修改。
- “初始化工作区。” 先用 `workspace_list` 查 Bridge 记录，再用 `workspace_prepare` 准备各仓工作树并登记需求父目录。用 `task_get` 查准备结果，用 `t3_project_read` 核对 T3 登记。核对后停在派工前。“只准备本地”由执行端运行 `tutu-workspace` 的本地准备操作。已有项目也可通过 T3 原生工具查找、归档或删除。移除 T3 项目后，磁盘工作树另行清理。
- 通知与原生结果独立。完整结果可通过 T3 原生会话读取工具获取。Webhook 受理后可在 Grok 确认送达。授权到期时重新连接，Bridge 继续核对原任务。

## 关注、答卡和回报

- 只读调查优先用已有项目或 Scratch。开发用 `workspace_prepare` 准备变更仓，再从需求父目录以 `workspaceStrategy.type=root` 启动。新分支默认使用最新远程主干，续接前核对本地和远端同名需求的实际归属。
- 通过 Bridge 创建并执行的新会话默认持续关注。已有会话用 `task_track(thread_id, environment_id)` 从最新轮开始关注，指定 `run_id` 可只补查一轮。用 `task_unwatch(task_ref)` 或任务中心的「取消关注」停止登记后续轮次，已开始的执行照常结束。老版本历史不会自动开启关注。
- 事件到达、重连、启动和指定会话查询时唤醒核对。正常从上次实际交付轮次逐轮补查，若该轮已超出 T3 的最近 50 轮窗口，只能确认最新轮。切换执行设备或迁移会话后按新环境重新定位。
- 已知原请求编号的问题卡立即入队，只有模糊等待状态时保留 10 秒复核。完整模式的 `questions` 以 `question_ids` 中的请求编号为键携带原卡。正文齐全就直接展示，缺失或过期时用 `t3_pending_request` 的 list、read 回查。提交前再核对当前卡片，用 respond 回答原请求。权限审批在 T3 内处理。问题已在 T3 解决时不必再次提交。
- `task_list(compact=true)` 只列索引。按 `task_get(task_ref, revision)` 回查精确轮次。完整回复模式下，兼容字段 `summary` 保存最终助手原文。通知带源轮次、实际结果轮次、问题编号及原会话链接。完整通知若明确返回 HTTP 413，将只送索引并标记 `fetch_result=true`。结果不明时不自动重发。
- **完整回复模式会将回复和问题原文、路径与链接发到个人 Grok 云端。** 可在「连接与设置」改为仅发送状态。清理本机记录不会清除 T3 和 Grok 已有内容。

### 从任务中心继续

- 先查本机索引。按目标和负责人归并，优先核对待决定和受阻事项。`updated_at` 是本机记录更新时间，不能证明执行者在线。`source` 的 `bridge`、`observed`、`manual` 和 `unknown` 分别表示 Bridge 调用、关注发现的后续轮、手动跟踪和来源未知，不能证明作者身份。
- 原生回执照常返回。空闲会话尚无执行。排队或提交后没有可确认的轮次时，先查原会话和 `following`。确认漏登后用 `task_track` 补查，不能重发任务来等通知。
- `attention` 平常省略。`history_gap` 时回查缺失的历史。`no_result_text` 时检查实际结果轮的结构化产物。`needs_check` 表示跟踪需人工核对，打开原会话后可用「重新核对」。核对提醒与恢复后的终态分别投递。通知受阻或投递未知时查看「通知记录」，补发前先核实是否已送达。
- `completed` 只表示执行轮结束。例程可直接核验。若仅缺工具且确认未发送，可由收到完整例程结果的原私聊 Chief 独立核验。两处共用一次预算和同一请求标识。明确禁用或发送状态不明时停止。先核实原授权、最新决定、已有证据与后续动作，最多向原负责人只读补问一次。仅状态模式不查正文。旧版缺少字段时不推测，升级程序也不会更新私人指令。

### 回退

先核实没有在途写入和待发通知，尤其是核对提醒。暂停派单和通知后退出，再切回原程序，保留本机数据库和原连接配置。旧程序忽略新字段，改写记录可能丢失新增信息。角色、技能、例程分别恢复各自修改前的文字，保留接收目标、触发器和权限。无需删除项目或聊天记录。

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

工作区和分组规则随应用内嵌的 Skill 分发。升级后，在 Bridge 的「连接与设置」重新复制 Skill 描述与正文到 Grok 的同一个私人 Skill，再核对 Grok Chief 的可读规则使用相同的工作区短约定。

## 数据与停用

- 从 v0.3.2 起，Mac 钥匙串只保留数据库主密钥，T3 授权和 Webhook 通过现有 AES-GCM 加密记录保存。首次升级会读取旧条目，写入并回读验证后清理，期间可能多次请求授权。清理中断可重启继续，降回旧版需要重新配置连接。Windows 使用当前用户 DPAPI、LocalAppData 下的 Grok T3 Bridge 目录及仅限当前用户的命名管道。Mac 的 SQLite 和 Unix socket 位于当前用户的 Library/Application Support/Grok T3 Bridge。不要把运行目录复制进仓库。
- 后台不对公网暴露端口。授权回调仅临时监听回环地址。新派单依赖 Grok 桌面端，Mac 休眠或退出期间不能保证实时通知。
- 先暂停派单和通知，核对在途任务。移除 Grok 连接器、Skill，暂停例程，并在 T3 撤销 Bridge 授权。关闭登录启动后退出应用。仅移到废纸篓不会撤销云端授权。
- 任务核对、分页读取、本机发现、OAuth 客户端及自动更新的部分逻辑源自 Kitchen Pass 的 b91efd0 版本，保留其 [MIT 许可](docs/KITCHEN-PASS-LICENSE)。

参阅 [v4 技术方案](docs/TECH-DESIGN-v4.md)、[v3 技术设计](docs/TECH-DESIGN-v3.md)、[分段验证](docs/TECH-DESIGN-v2.md) 和 [初始方案](docs/TECH-DESIGN.md)。设计中的放行条件不代表均已交付。

## 个人版和团队签名版

- 个人临时签名版在用户同意开启后，写入当前用户的 `~/Library/LaunchAgents/app.grokt3.bridge.personal.plist`。切换开关会重启菜单栏服务。异常退出由 launchd 恢复，正常退出后保持停止，重新打开应用或下次登录可恢复。
- 具有 Apple 团队身份的正式签名版使用 SMAppService。切换签名类型或移动安装目录前，先在旧应用关闭登录启动。两种方式均不修改 T3 和 Grok 本身的启动项。
- 原会话跳转、通知、搜索、清理与重新核对均在应用内操作。默认清理 7 天以前已结束任务的正文。未关注的临时任务 30 天后移除映射，保留仍在关注的会话定位信息。有积压或待核对的任务保留。

历史版本的 Scratch 实机结果见[本地验收记录](docs/LOCAL-ACCEPTANCE.md)。

新版个人协作和分项实测见[协作联测记录](docs/COLLAB-ACCEPTANCE.md)。
