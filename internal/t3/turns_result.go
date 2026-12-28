package t3

import (
	"context"
	"errors"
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
	b.EnvironmentID = t.EnvironmentID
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
	if w.Status == "waiting" || len(w.PendingQuestionRequestIDs) > 0 ||
		(w.TimedOut || w.HasPendingChildRuns) && t.PendingRequestCount > 0 && t.ActiveRunID == b.RunID {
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
	// wait 已按源轮次匹配结果，手动发起的更新轮次不改变这次结果。
	result.State, result.ResultRun = w.Status, b.RunID
	switch w.Status {
	case "completed":
		result.Text, err = c.reply(ctx, b)
	case "failed", "cancelled", "interrupted":
	case "waiting":
		return Result{State: "waiting"}, nil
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
			if item.RunID != result.RunID || item.Type != "assistant_message" || item.SourceThreadID != result.ThreadID {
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
		if len(more.Items) != 1 || more.Items[0].ItemID != item.ItemID || more.Items[0].RunID != result.RunID || more.Items[0].SourceThreadID != result.ThreadID {
			return "", errors.New("T3 回复分页不匹配")
		}
		item = more.Items[0]
		body.WriteString(item.Text)
	}
	return body.String(), nil
}
