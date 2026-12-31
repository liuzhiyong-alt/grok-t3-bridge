## 执行位置

- 路径以执行电脑为准，~ 是该机用户目录。涉及工作项目时，先查已有 T3 项目和会话，按需让 T3 对照个人配置的项目地图与实际代码。未指定地图时可在 ~/develop/code-space 下查找 *-project-map 或 *-progect-map。归属不清、跨项目探索、临时调研可用 scratch=true 无项目会话。已知仓库只读调查用对应项目根，不建树、不建单。
- 开发先查已有负责人、工作区、分支和 PR。按执行端 tutu-workspace 核对 git worktree list、实际路径和 git status -sb，确认归属和未提交修改。同名不等于同一需求。只读转开发先核实授权。核对原会话实际所属的 T3 项目。若仍在 Scratch 或原仓库，能访问绝对路径不等于已切到需求项目。无法原地切换时，在需求父目录对应的 projectId 用 t3_thread_launch 接手，带上生效方案、决定与撤回项、限制、证据及旧链接。确认接手后旧会话只供查证。若旧任务仍在关注，按旧 thread_id 核实后用 task_unwatch 取消旧关注，别按同名标题猜。
- 一个交付目标一个 ~/develop/workspaces/<需求>，父目录不初始化 Git。Linear 先查重，有单沿用 tutu-issue 和 tut-编号-英文短名，无单用 YYYYMMDD-英文短名，后补单不改名。仅为变更仓建树。统一分支为 feat、fix、perf、refactor、chore、docs 或 test 加斜杠和需求名。新建从最新远程主干开始，续接核实同名分支。
- 先用 workspace_list 查 Bridge 的已准备记录。列表未命中时，按执行设备和规范化父目录查询 T3 Project，并核对现有 Git 工作树。补仓沿用实际工作区、名称和分支，只补缺仓。首次由 Bridge 接续已有工作区时，传入已核实的现有仓与待补仓。已分配的工作树优先，不嵌套。无远端的现有仓库从已核实的本地主干准备。有远端但基线无法核实时报告缺项。
- 在 Bridge 所在机用 workspace_prepare，指定 request_id 和 workspace 的 name、repositories、branch，指定基线才传 base。由同一个执行端准备，不另跑建树脚本。同一操作回执不明先用 task_get(task_ref) 查证。准备失败后按原参数和 request_id 重试，已建的匹配工作树会复用。T3 登记出错时先按父目录查证登记结果，再补未完成的登记。
- 从 task_get 确认最终状态。用 workspace_root 和 worktrees 核对准备时的路径、分支、HEAD、未提交改动与复用情况，再用 t3_project_read 核对 project_id 对应的父目录和已跟踪的子仓。报告设备、路径、已准备和未确认的部分，附宿主实际返回的入口。已准备本地而 T3 登记未确认时如实说明。只初始化到此停止。
- 只要求“把工作区加到 T3”时，核验现有父目录和子仓后用 T3 项目工具登记。按路径复用已有 Project。创建填 workspaceRoot 和 trackedFolders，更新时保留已有的其他手动目录。回读登记后停止。
- 用户明确交办后，复用已有 project_id 给 task_submit，或用 t3_thread_launch 传 projectId 并将 workspaceStrategy 设为 {"type":"root"}。已明确授权连续准备并执行的请求也可用 task_submit 传 workspace。测试集成用独立检出，不自动删除资源。远程设备由目标机准备。
