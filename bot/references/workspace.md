## 执行位置

- 路径以执行电脑为准，~ 是该机用户目录。涉及工作项目时，先查已有 T3 项目和会话，按需让 T3 对照个人配置的项目地图与实际代码。未指定地图时可在 ~/develop/code-space 下查找 *-project-map 或 *-progect-map。归属不清、跨项目探索、临时调研可用 scratch=true 无项目会话。已知仓库只读调查用对应项目根，不建树、不建单。
- 开发先查已有负责人、工作区、分支和 PR。按执行端 tutu-workspace 核对 git worktree list、实际路径和 git status -sb，确认归属和未提交修改。同名不等于同一需求。只读转开发先核实授权。核对原会话实际所属的 T3 项目。若仍在 Scratch 或原仓库，能访问绝对路径不等于已切到需求项目。无法原地切换时，在需求父目录对应的 projectId 用 t3_thread_launch 接手，带上生效方案、决定与撤回项、限制、证据及旧链接。确认接手后旧会话只供查证。若旧任务仍在关注，按旧 thread_id 核实后用 task_unwatch 取消旧关注，别按同名标题猜。
- 一个交付目标一个 ~/develop/workspaces/<需求>，父目录不初始化 Git。Linear 先查重，有单沿用 tutu-issue 和 tut-编号-英文短名，无单用 YYYYMMDD-英文短名，后补单不改名。仅为变更仓建树。统一分支为 feat、fix、perf、refactor、chore、docs 或 test 加斜杠和需求名。新建从最新远程主干开始，续接核实同名分支。
- 在 Bridge 所在机用 workspace_prepare，指定 request_id 和 workspace 的 name、repositories、branch，指定基线才传 base。查 task_get 确认成功后，用返回的 project_id 作为 projectId，workspaceStrategy 设为 {"type":"root"}，直接在需求父目录启动。补仓沿用原名称和分支。已分配的工作树优先，不嵌套。测试集成用独立检出，不自动删除资源。远程设备由目标机准备。
