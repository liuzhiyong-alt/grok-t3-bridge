package gateway

// tools 描述 Bridge 额外提供的任务与需求操作，T3 工具由上游发现。
func tools() []obj {
	s := obj{"type": "string", "minLength": 1}
	i := obj{"type": "integer", "minimum": 1}
	tool := func(name, desc string, properties obj, req ...string) obj {
		schema := obj{"type": "object", "properties": properties, "additionalProperties": false}
		if len(req) > 0 {
			schema["required"] = req
		}
		return obj{"name": name, "description": desc, "inputSchema": schema}
	}
	target := obj{"type": "object", "properties": obj{"project_alias": s, "intent": s}, "additionalProperties": false}
	workspace := obj{"type": "object", "properties": obj{
		"name": s, "branch": s, "base": s, "repositories": obj{"type": "array", "items": s},
	}, "required": []string{"name"}, "additionalProperties": false}
	model := obj{"type": "object", "properties": obj{"instanceId": s, "model": s}, "required": []string{"instanceId", "model"}, "additionalProperties": false}
	return []obj{
		tool("bridge_ping", "检查本机 Bridge，返回连接校验码。", obj{}),
		tool("task_submit", "异步派单并返回回执。默认 Scratch，已有项目用 project_id，新需求用 workspace。新会话默认 full-access。没有默认模型时传 model。重试复用 request_id。", obj{
			"request_id": s, "title": s, "message": s, "target": target, "project_id": s,
			"workspace": workspace, "model": model, "runtime_mode": s,
		}, "request_id", "title", "message"),
		tool("task_list", "按新到旧列出本机已知任务，非实时。compact=true 查索引，updated_at 是本机更新时间，source 是登记来源，attention 是核对提示。用 task_get 补读指定版本。", obj{"compact": obj{"type": "boolean"}, "project_id": s, "thread_id": s, "offset": obj{"type": "integer", "minimum": 0}, "limit": i}),
		tool("task_get", "查询工作区准备结果或指定轮次、原会话和回报状态。工作区回执含准备时的工作树状态，summary 是 T3 最终回复原文。", obj{"task_ref": s, "revision": i}, "task_ref"),
		tool("task_followup", "兼容旧版的严格轮次追问。日常继续用 t3_thread_send mode=auto。使用最新 revision 和新请求号，重试复用同一编号。", obj{"request_id": s, "task_ref": s, "message": s, "expected_revision": i}, "request_id", "task_ref", "message", "expected_revision"),
		tool("task_track", "持续关注已有 T3 会话，从最新轮次开始。指定 run_id 只补查该轮。", obj{"thread_id": s, "run_id": s, "environment_id": s, "title": s}, "thread_id"),
		tool("task_unwatch", "取消该任务后续轮次的自动关注，保留已登记轮次，不打断 T3。", obj{"task_ref": s}, "task_ref"),
		tool("workspace_prepare", "异步准备需求目录、各仓 worktree 和 T3 项目，核对后停止，不启动会话。新需求提供 repositories，已有需求可按名称复用或补仓。用 task_get 查询准备结果。", obj{"workspace": workspace, "request_id": s}, "workspace", "request_id"),
		tool("workspace_list", "列出 Bridge 已准备的需求、目录、分支和 T3 项目。", obj{}),
	}
}
