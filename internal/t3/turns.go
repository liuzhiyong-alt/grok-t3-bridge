package t3

import (
	"context"
	"errors"
	"strings"
)

// Binding 只标识一个已经确认的主会话与轮次。
type Binding struct {
	Branch                                                     string
	ThreadID, RunID, ProjectID, Link, MessageID, EnvironmentID string
	ModelSelection                                             Model
}
type Request struct {
	Root                                       string
	Key, Title, Message, Project, Base, Branch string
	Remote                                     bool
	Model                                      Model
	Previous                                   Binding
}
type Result struct{ State, Text, ResultRun string }

var ErrTaken = errors.New("会话活动或权限变化，请在 T3 核对")

// Dispatch 仅对首次提交创建会话。追问固定原会话且不重置上下文。
func (c *Client) Dispatch(ctx context.Context, r Request) (Binding, error) {
	var b Binding
	if r.Project != "" {
		target, err := c.ResolveProject(ctx, r.Root)
		if err != nil || target.ID != r.Project || target.Base != r.Base || target.Remote != r.Remote {
			return b, ErrTaken
		}
	}
	args := object{"clientRequestId": r.Key, "message": r.Message + "\n\n请在最终回复末尾单独写一行「公开摘要：…」。限 300 字，禁止包含路径、代码或敏感信息。如无法安全摘要请省略。"}
	name := "t3_thread_launch"
	if r.Previous.ThreadID == "" {
		args["title"], args["runtimeMode"], args["modelSelection"] = r.Title, "approval-required", r.Model
		if r.Project == "" {
			args["scratch"] = true
		} else {
			args["projectId"] = r.Project
			args["workspaceStrategy"] = object{"type": "worktree", "branch": r.Branch, "baseRef": r.Base, "startFromOrigin": r.Remote}
		}
	} else {
		// 只读核对后再追加，防止人工新轮次或项目迁移串线。
		if err := c.Check(ctx, r.Previous, r.Model); err != nil {
			return b, err
		}
		name = "t3_thread_send"
		args["threadId"], args["mode"] = r.Previous.ThreadID, "queue"
	}
	if err := c.tool(ctx, name, args, &b); err != nil {
		return b, err
	}
	if b.ThreadID == "" || b.RunID == "" {
		return b, errors.New("等待确认执行轮次")
	}
	if r.Previous.ThreadID != "" {
		if b.ThreadID != r.Previous.ThreadID {
			return Binding{}, ErrTaken
		}
		b.ProjectID = r.Previous.ProjectID
		b.EnvironmentID = r.Previous.EnvironmentID
		b.ModelSelection = r.Model
		b.Link = r.Previous.Link
		b.Branch = r.Previous.Branch
	} else if r.Project != "" && r.Project != b.ProjectID || b.ModelSelection.Model != "" && b.ModelSelection != r.Model {
		return Binding{}, ErrTaken
	}
	if r.Project != "" && r.Previous.ThreadID == "" {
		b.Branch = r.Branch
	}
	return b, nil
}

type thread struct {
	ThreadID, LatestRunID, ActiveRunID, ProjectID, ProviderInstanceID, Model, RuntimeMode, ParentThreadID, WorktreePath, Branch string
	Archived, ReadOnly                                                                                                          bool
	PendingRequestCount                                                                                                         int
	MovedTo                                                                                                                     any
}

// inspect 从当前目标获取元数据，不把上下文正文传给调用方。
func (c *Client) inspect(ctx context.Context, b Binding) (thread, error) {
	var d struct{ Thread thread }
	err := c.tool(ctx, "t3_thread_read", object{"threadId": b.ThreadID, "limit": 1, "maxCharsPerItem": 1}, &d)
	t := d.Thread
	if err != nil {
		return t, err
	}
	if b.Branch != "" && (t.Branch != b.Branch || t.WorktreePath == "") {
		return t, ErrTaken
	}
	if t.ThreadID != b.ThreadID || t.ProjectID != b.ProjectID || t.Archived || t.ReadOnly || t.MovedTo != nil || t.ParentThreadID != "" || t.RuntimeMode != "approval-required" {
		return t, ErrTaken
	}
	return t, nil
}

// Check 追加前核实最新轮次、模型及审批状态。
func (c *Client) Check(ctx context.Context, b Binding, m Model) error {
	t, err := c.inspect(ctx, b)
	if err != nil {
		return err
	}
	if t.PendingRequestCount > 0 || t.ActiveRunID != "" || t.LatestRunID != b.RunID || t.ProviderInstanceID != m.InstanceID || t.Model != m.Model {
		return ErrTaken
	}
	return nil
}

// Recover 首次派单响应丢失后只查询原请求号。仅单轮会话允许恢复绑定。
func (c *Client) Recover(ctx context.Context, key string) (Binding, error) {
	var list struct{ Threads []thread }
	if err := c.tool(ctx, "t3_thread_list", object{"allProjects": true, "clientRequestId": key}, &list); err != nil {
		return Binding{}, err
	}
	if len(list.Threads) != 1 {
		return Binding{}, errors.New("无法确认唯一会话")
	}
	t := list.Threads[0]
	var d struct {
		Thread     thread
		RecentRuns []struct {
			RunID   string
			Ordinal int
		}
	}
	if err := c.tool(ctx, "t3_thread_read", object{"threadId": t.ThreadID, "limit": 1, "runLimit": 2, "maxCharsPerItem": 1}, &d); err != nil {
		return Binding{}, err
	}
	if len(d.RecentRuns) != 1 || d.Thread.ThreadID != t.ThreadID || d.Thread.RuntimeMode != "approval-required" || d.RecentRuns[0].RunID == "" {
		return Binding{}, ErrTaken
	}
	return Binding{ThreadID: t.ThreadID, ProjectID: d.Thread.ProjectID, RunID: d.RecentRuns[0].RunID, ModelSelection: Model{d.Thread.ProviderInstanceID, d.Thread.Model}}, nil
}

// Resolve 独立复核源轮次，等待所有委派完成后定位实际交付轮次。
func (c *Client) Resolve(ctx context.Context, b Binding) (Result, error) {
	var w struct {
		ThreadID, RunID, Status       string
		TimedOut, HasPendingChildRuns bool
		ResultRun                     *struct{ RunID, ThreadID, Status string }
	}
	var result Result
	err := c.tool(ctx, "t3_thread_wait", object{"threadId": b.ThreadID, "runId": b.RunID, "untilDelegatedWorkSettled": true, "timeoutMs": 1000}, &w)
	if err != nil {
		return result, err
	}
	if w.ThreadID != b.ThreadID || w.RunID != b.RunID {
		return result, ErrTaken
	}
	t, err := c.inspect(ctx, b)
	if err != nil {
		return result, err
	}
	if t.PendingRequestCount > 0 && t.ActiveRunID == b.RunID || w.Status == "waiting" {
		return Result{State: "waiting"}, nil
	}
	if w.HasPendingChildRuns || w.TimedOut {
		return Result{State: "running"}, nil
	}
	if r := w.ResultRun; r != nil {
		if r.RunID == "" || r.ThreadID != "" && r.ThreadID != b.ThreadID {
			return result, ErrTaken
		}
		b.RunID, w.Status = r.RunID, r.Status
	}
	if t.LatestRunID != "" && t.LatestRunID != b.RunID {
		return result, ErrTaken
	}
	result.State, result.ResultRun = w.Status, b.RunID
	switch w.Status {
	case "completed":
		result.Text, err = c.reply(ctx, b)
	case "failed", "cancelled", "interrupted":
	case "preparing", "starting", "queued", "running":
		result.State = "running"
	default:
		err = errors.New("缺少可核对的结果状态")
	}
	return result, err
}

// replyItem 对应 T3 消息时间线的一段文本，分页截断时禁止发送不完整内容。
type replyItem struct {
	Type, RunID, SourceThreadID, Text, ItemID string
	TextTruncated                             bool
	NextTextOffset                            *int
}

// reply 从最近一页向前检索，只采纳目标轮次的最终助手消息。
func (c *Client) reply(ctx context.Context, result Binding) (string, error) {
	args := map[string]any{"threadId": result.ThreadID, "view": "messages", "limit": 100, "maxCharsPerItem": 20000}
	for pageNo := 0; pageNo < 20; pageNo++ {
		var page struct {
			Items           []replyItem
			EarlierPosition *int
		}
		if err := c.tool(ctx, "t3_thread_read", args, &page); err != nil {
			return "", err
		}
		for i := len(page.Items) - 1; i >= 0; i-- {
			item := page.Items[i]
			if item.RunID != result.RunID || item.Type != "assistant_message" || item.SourceThreadID != result.ThreadID {
				continue
			}
			if strings.TrimSpace(item.Text) == "" {
				break
			}
			return c.fullText(ctx, result, item)
		}
		if page.EarlierPosition == nil || *page.EarlierPosition <= 0 {
			break
		}
		if old, ok := args["beforePosition"].(int); ok && old <= *page.EarlierPosition {
			break
		}
		args["beforePosition"] = *page.EarlierPosition
	}
	return "", errors.New("T3 未返回本轮助手回复")
}

// fullText 继续读取被 T3 截断的同一条消息，限制累积大小。
func (c *Client) fullText(ctx context.Context, result Binding, item replyItem) (string, error) {
	var body strings.Builder
	body.WriteString(item.Text)
	offset := 0
	for item.TextTruncated {
		if item.NextTextOffset == nil || *item.NextTextOffset <= offset || body.Len() >= maxResponseBytes {
			return "", errors.New("T3 回复过长或分页无效")
		}
		offset = *item.NextTextOffset
		var more struct{ Items []replyItem }
		args := map[string]any{"threadId": result.ThreadID, "itemId": item.ItemID, "textOffset": offset, "maxCharsPerItem": 20000}
		if err := c.tool(ctx, "t3_thread_read", args, &more); err != nil {
			return "", err
		}
		if len(more.Items) != 1 || more.Items[0].ItemID != item.ItemID || more.Items[0].RunID != result.RunID || more.Items[0].SourceThreadID != result.ThreadID {
			return "", errors.New("T3 回复分页不匹配")
		}
		item = more.Items[0]
		body.WriteString(item.Text)
	}
	return body.String(), nil
}
