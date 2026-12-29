package tasks

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/delivery"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/store"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/t3"
)

type questionReader func(context.Context, t3.Binding, string) (json.RawMessage, error)

// reuseQuestionBodies 连续换题时沿用仍待答的请求正文，只读取新出现或尚未读过的请求。
func reuseQuestionBodies(t *store.Tx, next *delivery.Entry, previousID string) {
	var previous delivery.Entry
	if previousID != "" {
		t.Get("outbox", previousID, &previous)
	}
	for _, id := range next.Notice.Questions {
		if slices.Contains(previous.Notice.Questions, id) && !slices.Contains(previous.UnreadQuestions, id) {
			saveQuestionBody(&next.Notice, id, previous.Notice.QuestionBodies[id])
		} else {
			next.UnreadQuestions = append(next.UnreadQuestions, id)
		}
	}
}

// prepareQuestionNotice 在事务外读取原卡，再检查撤回和权限后认领发送。
func (e *Engine) prepareQuestionNotice(ctx context.Context, item delivery.Entry, read questionReader) (delivery.Entry, bool) {
	// 限制补读耗时，T3 无法及时提供正文时仍发送原卡索引。
	probe, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	b := t3.Binding{ThreadID: item.Notice.Thread, EnvironmentID: item.Notice.Environment, Link: item.Notice.Link}
	attempted := make(map[string]json.RawMessage, len(item.UnreadQuestions))
	for i, id := range item.UnreadQuestions {
		if probe.Err() != nil {
			break
		}
		// 先给后续请求留出份额，前面的请求提前结束时剩余预算自动归还。
		deadline, _ := probe.Deadline()
		budget := time.Until(deadline) / time.Duration(len(item.UnreadQuestions)-i)
		one, finish := context.WithTimeout(probe, budget)
		raw, err := read(one, b, id)
		// 超时没有读完。原通知仍按索引发送，仅在换题产生新通知时再给一次机会。
		expired := one.Err() != nil
		finish()
		if err != nil && expired {
			continue
		}
		if err != nil {
			raw = nil
		}
		attempted[id] = raw
	}

	var live delivery.Entry
	claimed := false
	err := e.DB.Update(func(t *store.Tx) error {
		c := config(t)
		if c.Route != item.Route {
			return nil
		}
		live = currentQuestionNotice(t, item)
		if live.State == "withdrawn" && c.Summary {
			// 部分已答，替代通知可能还没生成。在原记录中保留补读结果供共享请求复用。
			var j Job
			key, _, _ := strings.Cut(live.Notice.ID, "-")
			if t.Get("operations", key, &j) && j.Allowed && j.State == "waiting" && noticeID(j) == live.Notice.ID {
				recordQuestionBodies(&live, attempted)
				t.Put("outbox", live.Notice.ID, live)
			}
			return nil
		}
		if !isPending(live) || !checkNotice(t, &live, c) {
			return nil
		}
		recordQuestionBodies(&live, attempted)
		if live.Notice.ID != item.Notice.ID {
			// 读取时出现了新卡，只复用共享请求，留待下一次正常认领。
			t.Put("outbox", live.Notice.ID, live)
			return nil
		}
		if c.Quiet || c.QueryOnly || ctx.Err() != nil {
			t.Put("outbox", live.Notice.ID, live)
			return nil
		}
		markSending(t, &live)
		claimed = true
		return nil
	})
	return live, err == nil && claimed
}

// currentQuestionNotice 找出同一轮次仍待发的原卡或替代卡，避免将正文附到其他绑定。
func currentQuestionNotice(t *store.Tx, original delivery.Entry) delivery.Entry {
	var live delivery.Entry
	if t.Get("outbox", original.Notice.ID, &live) && isPending(live) {
		return live
	}
	key, _, _ := strings.Cut(original.Notice.ID, "-")
	var j Job
	if !t.Get("operations", key, &j) || j.State != "waiting" || noticeID(j) == original.Notice.ID {
		return live
	}
	var next delivery.Entry
	if t.Get("outbox", noticeID(j), &next) && next.Notice.Thread == original.Notice.Thread &&
		next.Notice.Environment == original.Notice.Environment && next.Notice.Run == original.Notice.Run {
		return next
	}
	return live
}

// recordQuestionBodies 仅消费当前卡片未读且实际尝试过的请求，避免替换卡重复访问 T3。
func recordQuestionBodies(n *delivery.Entry, attempted map[string]json.RawMessage) {
	n.UnreadQuestions = slices.DeleteFunc(n.UnreadQuestions, func(id string) bool {
		raw, ok := attempted[id]
		saveQuestionBody(&n.Notice, id, raw)
		return ok
	})
}

// saveQuestionBody 仅登记成功读取的原始 JSON，读取失败的请求继续保留原标识。
func saveQuestionBody(n *delivery.Notice, id string, raw json.RawMessage) {
	if len(raw) == 0 {
		return
	}
	if n.QuestionBodies == nil {
		n.QuestionBodies = make(map[string]json.RawMessage)
	}
	n.QuestionBodies[id] = raw
}
