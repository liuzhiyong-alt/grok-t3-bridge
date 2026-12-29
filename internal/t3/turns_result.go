package t3

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

// Resolve 独立复核源轮次，等待所有委派完成后定位实际交付轮次。
func (c *Client) Resolve(ctx context.Context, b Binding) (Result, error) {
	if b.RunID == "" {
		return Result{}, ErrTaken
	}
	d, err := c.inspect(ctx, b, 1)
	if err != nil {
		return Result{}, err
	}
	t := d.Thread
	if t.EnvironmentID != "" {
		b.EnvironmentID = t.EnvironmentID
	}
	var w struct {
		ThreadID, RunID, Status       string
		TimedOut, HasPendingChildRuns bool
		PendingQuestionRequestIDs     []string
		ResultRun                     *struct{ RunID, ThreadID, Status string }
	}
	var result Result
	args := threadArgs(b)
	args["runId"], args["untilDelegatedWorkSettled"], args["timeoutMs"] = b.RunID, true, 1000
	err = c.tool(ctx, "t3_thread_wait", args, &w)
	if err != nil {
		return result, err
	}
	if w.ThreadID != b.ThreadID || w.RunID == "" {
		return result, ErrTaken
	}
	// wait 按原 runId 查询，T3 会沿重启链返回实际承接该消息的轮次。
	b.RunID = w.RunID
	// wait 在部分执行端只返回等待状态，避免把当前问题误配给已完成的旧轮次。
	questions := uniqueQuestionIDs(w.PendingQuestionRequestIDs)
	// 线程快照先于 wait 读取。后者已结束时，旧快照上的问题不能重新唤醒用户。
	active := w.Status == "waiting" || w.Status == "running" || w.TimedOut || w.HasPendingChildRuns
	// wait 明确给出的空数组意味着原题已消失。只有未提供该字段时才回看快照。
	if active && w.PendingQuestionRequestIDs == nil && (t.ActiveRunID == b.RunID || t.ActiveRunID == "" && t.LatestRunID == b.RunID) {
		questions = uniqueQuestionIDs(t.PendingQuestionRequestIDs)
	}
	if w.Status == "waiting" || active && len(questions) > 0 ||
		(w.TimedOut || w.HasPendingChildRuns) && t.PendingRequestCount > 0 && t.ActiveRunID == b.RunID {
		return c.waiting(ctx, b, t, questions), nil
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
	// wait 已按源轮次匹配结果，手动发起的更新轮次不改变这次结果。
	result.State, result.ResultRun = w.Status, b.RunID
	switch w.Status {
	case "completed":
		result.Text, err = c.reply(ctx, b)
	case "failed", "cancelled", "interrupted":
	case "waiting":
		return c.waiting(ctx, b, t, questions), nil
	case "preparing", "starting", "queued", "running":
		result.State = "running"
	default:
		err = errors.New("缺少可核对的结果状态")
	}
	return result, err
}

// waiting 在只提供 pendingRequestCount 的 T3 版本上补取可回答的问题标识。
// 权限审批不在 list 内。旧版不支持查询时仍通过原会话提醒，不影响回报。
func (c *Client) waiting(ctx context.Context, b Binding, t thread, ids []string) Result {
	// list 只按会话查询。已知当前执行属于另一轮时保留状态提醒，避免串卡。
	currentRun := t.ActiveRunID
	if currentRun == "" {
		currentRun = t.LatestRunID
	}
	if len(ids) == 0 && (currentRun == "" || currentRun == b.RunID) {
		args := threadArgs(b)
		args["action"] = "list"
		var pending struct{ RequestIDs []string }
		if c.tool(ctx, "t3_pending_request", args, &pending) == nil {
			ids = uniqueQuestionIDs(pending.RequestIDs)
		}
	}
	return Result{State: "waiting", ResultRun: b.RunID, Questions: ids, EnvironmentID: b.EnvironmentID}
}

// uniqueQuestionIDs 保留有效请求的原始顺序，忽略空标识和重复项。
func uniqueQuestionIDs(ids []string) []string {
	var unique []string
	for _, id := range ids {
		if id != "" && !slices.Contains(unique, id) {
			unique = append(unique, id)
		}
	}
	return unique
}

// ReadQuestion 读取指定环境、会话和请求的原始问题对象，保留 T3 返回的全部字段。
func (c *Client) ReadQuestion(ctx context.Context, b Binding, requestID string) (json.RawMessage, error) {
	b, err := BindingScope(b)
	if err != nil || b.ThreadID == "" || requestID == "" {
		return nil, ErrTaken
	}
	args := threadArgs(b)
	args["action"], args["requestId"] = "read", requestID
	var raw json.RawMessage
	if err := c.tool(ctx, "t3_pending_request", args, &raw); err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || len(fields) == 0 {
		return nil, errors.New("T3 未返回问题卡对象")
	}
	if returned := fields["requestId"]; returned != nil {
		var id string
		if json.Unmarshal(returned, &id) != nil || id != requestID {
			return nil, ErrTaken
		}
	}
	return raw, nil
}

// replyItem 对应 T3 消息时间线的一段文本，分页截断时禁止发送不完整内容。
type replyItem struct {
	Type, RunID, SourceThreadID, Text, ItemID, Visibility string
	TextTruncated                                         bool
	NextTextOffset                                        *int
}

// belongs 当前会话的消息可以省略来源。继承上下文和其他会话的消息不能代替本轮回复。
func (item replyItem) belongs(result Binding) bool {
	return item.RunID == result.RunID && item.Visibility != "inherited" && (item.SourceThreadID == "" || item.SourceThreadID == result.ThreadID)
}

// reply 从最近一页向前检索，只采纳目标轮次的最终助手消息。
func (c *Client) reply(ctx context.Context, result Binding) (string, error) {
	args := threadArgs(result)
	args["view"], args["limit"], args["maxCharsPerItem"] = "messages", 100, 20000
	for pageNo := 0; pageNo < 20; pageNo++ {
		var page struct {
			Items           []replyItem
			EarlierPosition *int
			HasMore         bool
		}
		if err := c.tool(ctx, "t3_thread_read", args, &page); err != nil {
			return "", err
		}
		for i := len(page.Items) - 1; i >= 0; i-- {
			item := page.Items[i]
			if item.Type != "assistant_message" || !item.belongs(result) {
				continue
			}
			if strings.TrimSpace(item.Text) == "" && !item.TextTruncated {
				return "", nil
			}
			return c.fullText(ctx, result, item)
		}
		if page.EarlierPosition == nil {
			if page.HasMore {
				return "", errors.New("T3 未返回可继续的回复游标")
			}
			// 原生任务可只返回状态或结构化结果，没有助手消息仍可完成跟踪。
			return "", nil
		}
		if old, ok := args["beforePosition"].(int); *page.EarlierPosition <= 0 || ok && old <= *page.EarlierPosition {
			return "", errors.New("T3 回复游标无效")
		}
		args["beforePosition"] = *page.EarlierPosition
	}
	return "", errors.New("超过 T3 回复分页范围")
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
		args := threadArgs(result)
		args["itemId"], args["textOffset"], args["maxCharsPerItem"] = item.ItemID, offset, 20000
		if err := c.tool(ctx, "t3_thread_read", args, &more); err != nil {
			return "", err
		}
		if len(more.Items) != 1 || more.Items[0].ItemID != item.ItemID || !more.Items[0].belongs(result) {
			return "", errors.New("T3 回复分页不匹配")
		}
		item = more.Items[0]
		body.WriteString(item.Text)
	}
	return body.String(), nil
}
