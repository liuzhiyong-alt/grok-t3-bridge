package t3

import (
	"context"
	"errors"
)

// DefaultRuntimeMode 统一原生启动和异步派单的默认执行模式。
const DefaultRuntimeMode = "full-access"

// Binding 标识一个已经确认的 T3 会话与轮次。
type Binding struct {
	Branch                                                     string
	ThreadID, RunID, ProjectID, Link, MessageID, EnvironmentID string
	ModelSelection                                             Model
}

// Request 表示一次新派单或对 Previous 的追问。
type Request struct {
	FallbackModel                              Model
	Root                                       string
	Key, Title, Message, Project, Base, Branch string
	RuntimeMode                                string
	Remote                                     bool
	Model                                      Model
	Previous                                   Binding
}

// Result 是目标轮次的执行状态及可用的最终回复。
type Result struct {
	State, Text, ResultRun string
	Questions              []string
	EnvironmentID          string
}

// ErrTaken 表示 T3 返回的目标与已确认的绑定不一致，或目标当前无法续做。
var ErrTaken = errors.New("会话活动或权限变化，请在 T3 核对")

// Dispatch 首次派单创建会话，追问通过原绑定发送并保留上下文。
func (c *Client) Dispatch(ctx context.Context, r Request) (Binding, error) {
	args := object{"clientRequestId": r.Key, "message": r.Message}
	if r.Previous.ThreadID != "" {
		return c.followup(ctx, r, args)
	}
	return c.launch(ctx, r, args)
}

// launch 校验本地项目并显式选择项目根目录或旧版 worktree。
func (c *Client) launch(ctx context.Context, r Request, args object) (Binding, error) {
	args["title"] = r.Title
	if r.Model != (Model{}) {
		args["modelSelection"] = r.Model
	}
	// 个人 Bridge 默认完全访问，明确指定的模式仍由调用方决定。
	args["runtimeMode"] = DefaultRuntimeMode
	if r.RuntimeMode != "" {
		args["runtimeMode"] = r.RuntimeMode
	}
	var branch string
	switch {
	case r.Project == "":
		args["scratch"] = true
	case r.Base == "":
		if r.Root != "" {
			target, err := c.FindProject(ctx, r.Root)
			if err != nil || target.ID != r.Project {
				return Binding{}, ErrTaken
			}
		}
		args["projectId"], args["workspaceStrategy"] = r.Project, object{"type": "root"}
	default:
		target, err := c.ResolveProject(ctx, r.Root)
		if err != nil || target.ID != r.Project || target.Base != r.Base || target.Remote != r.Remote {
			return Binding{}, ErrTaken
		}
		args["projectId"] = r.Project
		args["workspaceStrategy"] = object{"type": "worktree", "branch": r.Branch, "baseRef": r.Base, "startFromOrigin": r.Remote}
		branch = r.Branch
	}
	var b Binding
	err := c.tool(ctx, "t3_thread_launch", args, &b)
	// 只有上游明确表示没有默认模型、尚未创建会话，才用旧版用户保存的选择补发。
	if errors.Is(err, ErrNoDefaultModel) && r.Model == (Model{}) && r.FallbackModel.Model != "" && r.FallbackModel.InstanceID != "" {
		r.Model = r.FallbackModel
		args["modelSelection"] = r.Model
		err = c.tool(ctx, "t3_thread_launch", args, &b)
	}
	if err != nil {
		return b, err
	}
	if b.ThreadID == "" || b.RunID == "" {
		return b, errors.New("等待确认执行轮次")
	}
	if r.Project != "" && b.ProjectID != r.Project || r.Model != (Model{}) && b.ModelSelection != r.Model {
		return Binding{}, ErrTaken
	}
	if branch != "" {
		if b.Branch != "" && b.Branch != branch {
			return Binding{}, ErrTaken
		}
		b.Branch = branch
	}
	return BindingScope(b)
}

// followup 使用 T3 的 auto 模式，执行中由 T3 决定立即追加或排队，空闲时开启新轮次。
func (c *Client) followup(ctx context.Context, r Request, args object) (Binding, error) {
	prior, err := c.followupTarget(ctx, r.Previous, r.Model)
	if err != nil {
		return Binding{}, err
	}
	if prior.ProjectID == "" || r.Project != "" && prior.ProjectID != r.Project ||
		r.RuntimeMode != "" && prior.RuntimeMode != r.RuntimeMode {
		return Binding{}, ErrTaken
	}
	args["threadId"], args["mode"] = prior.ThreadID, "auto"
	if prior.EnvironmentID != "" {
		args["environmentId"] = prior.EnvironmentID
	}
	var sent struct {
		Binding
		Delivery string
	}
	if err := c.tool(ctx, "t3_thread_send", args, &sent); err != nil {
		return sent.Binding, err
	}
	if sent.ThreadID != prior.ThreadID {
		return Binding{}, ErrTaken
	}
	if sent.RunID == "" {
		return sent.Binding, errors.New("等待确认执行轮次")
	}
	if sent.Delivery == "steered" && sent.RunID != r.Previous.RunID ||
		(sent.Delivery == "started" || sent.Delivery == "queued" || sent.Delivery == "restarted") && sent.RunID == r.Previous.RunID {
		return Binding{}, ErrTaken
	}

	// 原生 send 可能只返回会话、消息和轮次 ID，按回执的轮次核对归属。
	b := sent.Binding
	if b.ProjectID != "" && b.ProjectID != prior.ProjectID ||
		b.EnvironmentID != "" && prior.EnvironmentID != "" && b.EnvironmentID != prior.EnvironmentID ||
		b.Branch != "" && prior.Branch != "" && b.Branch != prior.Branch ||
		b.ModelSelection != (Model{}) && b.ModelSelection != prior.modelSelection() {
		return Binding{}, ErrTaken
	}
	b.ProjectID, b.ModelSelection = prior.ProjectID, prior.modelSelection()
	if b.Branch == "" {
		b.Branch = r.Previous.Branch
	}
	if b.EnvironmentID == "" {
		b.EnvironmentID = prior.EnvironmentID
	}
	if b.Link == "" {
		b.Link = prior.Link
	}
	return c.LookupBinding(ctx, b)
}

// Check 校验原轮次仍是可追问的目标。
func (c *Client) Check(ctx context.Context, b Binding, m Model) error {
	_, err := c.followupTarget(ctx, b, m)
	return err
}

// followupTarget 拒绝已经被人工换轮、等待输入或切换模型的绑定。
func (c *Client) followupTarget(ctx context.Context, b Binding, m Model) (thread, error) {
	if b.RunID == "" {
		return thread{}, ErrTaken
	}
	d, err := c.inspect(ctx, b, 1)
	if err != nil {
		return thread{}, err
	}
	t := d.Thread
	if t.Archived || t.ArchivedAt != "" || t.ReadOnly ||
		t.PendingRequestCount > 0 || len(t.PendingQuestionRequestIDs) > 0 ||
		t.LatestRunID != b.RunID || t.ActiveRunID != "" && t.ActiveRunID != b.RunID ||
		b.ModelSelection != (Model{}) && t.modelSelection() != b.ModelSelection ||
		m != (Model{}) && t.modelSelection() != m {
		return thread{}, ErrTaken
	}
	return t, nil
}
