package tasks

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/delivery"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/store"
)

// noticeID 按版本和输入周期确定本地去重键。
func noticeID(j Job) string {
	if j.Waiting != 0 {
		if j.WaitingSerial != 0 {
			return fmt.Sprintf("%s-%d-%d", j.Key, j.Waiting, j.WaitingSerial)
		}
		// 优先沿用旧版去重键，便于升级或回退时恢复待发通知。
		return fmt.Sprintf("%s-%d", j.Key, j.Waiting)
	}
	return j.Key
}

// startWaiting 为本次等待分配去重键，只在同一秒内已用过旧键时增加序号。
func startWaiting(t *store.Tx, j *Job, now int64) {
	j.Waiting, j.WaitingSerial = now, 0
	var old delivery.Entry
	for t.Get("outbox", noticeID(*j), &old) {
		j.WaitingSerial++
	}
}

// withdraw 解决后撤销尚未发出的提醒，已在途的请求只阻止重试，最终仍记录实际回执。
func withdraw(t *store.Tx, j Job) {
	if j.Waiting == 0 {
		return
	}
	id := noticeID(j)
	var n delivery.Entry
	if t.Get("outbox", id, &n) && (isPending(n) || n.State == "sending") {
		n.State = "withdrawn"
		t.Put("outbox", id, n)
	}
}

// enqueue 固化单轮通知，不在投递时拼接后来的消息。
func enqueue(t *store.Tx, j Job, previousID string) {
	if j.Route == "" {
		return
	}
	var old delivery.Entry
	id := noticeID(j)
	if t.Get("outbox", id, &old) {
		return
	}
	n := delivery.Notice{Schema: "bridge.notice.v1", ID: id, Ref: j.Ref, Revision: j.Revision, Kind: j.State}
	if j.Allowed && config(t).Summary {
		n.Link = j.Binding.Link
		n.Thread, n.Environment = j.Binding.ThreadID, j.Binding.EnvironmentID
		n.Run, n.ResultRun, n.Questions = j.Binding.RunID, j.ResultRun, j.Questions
		n.Workspace = j.Workspace.Name
		n.Title = j.Title
		n.Summary, n.Error = j.Summary, j.Error
	}
	entry := delivery.Entry{Notice: n, Route: j.Route, State: "pending"}
	if len(n.Questions) > 0 {
		reuseQuestionBodies(t, &entry, previousID)
	}
	t.Put("outbox", id, entry)
}

// SetRoute 切换本机凭据不会自动确认新的目标。
func (e *Engine) SetRoute(r delivery.Route) { e.mu.Lock(); e.route = r; e.mu.Unlock() }

// Replay 手动补发只能复用原路由与原版本，明确提示可能重复。
func (e *Engine) Replay(id string) error {
	return e.DB.Update(func(t *store.Tx) error {
		var n delivery.Entry
		if !t.Get("outbox", id, &n) || n.Route != config(t).Route || n.State == "withdrawn" || n.State == "sending" {
			return errors.New("通知不可重放")
		}
		n.State = "pending"
		n.Due = 0
		n.Attempts = 0
		t.Put("outbox", id, n)
		return nil
	})
}

// take 查找最早可发的通知。原卡读取期间保留待发送状态，允许输入事件撤回。
func (e *Engine) take(ctx context.Context, route string, now int64, read questionReader) (delivery.Entry, bool) {
	var item delivery.Entry
	err := e.DB.Update(func(t *store.Tx) error {
		c := config(t)
		if route == "" || c.Route != route || c.Quiet || c.QueryOnly {
			return nil
		}
		busy := map[string]bool{}
		for _, n := range store.All[delivery.Entry](t, "outbox") {
			if !isPending(n) || busy[n.Notice.Ref] || !checkNotice(t, &n, c) {
				continue
			}
			busy[n.Notice.Ref] = true
			if n.Due > now {
				continue
			}
			// 重试发送原快照，未读完的标识仅供后续换卡复用。
			if len(n.UnreadQuestions) == 0 || read == nil || n.Attempts > 0 {
				markSending(t, &n)
			}
			item = n
			break
		}
		return nil
	})
	if err != nil || item.Notice.ID == "" {
		return delivery.Entry{}, false
	}
	if item.State == "sending" {
		return item, true
	}
	return e.prepareQuestionNotice(ctx, item, read)
}

// isPending 判断通知是否仍能由发送循环认领。
func isPending(n delivery.Entry) bool {
	return n.State == "pending" || n.State == "retry"
}

// checkNotice 根据原轮次状态与最新权限核对待发通知，过期时持久化撤回。
func checkNotice(t *store.Tx, n *delivery.Entry, c Config) bool {
	// 同一会话可以多轮并行，必须核对产生通知的操作。
	key, _, _ := strings.Cut(n.Notice.ID, "-")
	var j Job
	ok := t.Get("operations", key, &j) && j.Ref == n.Notice.Ref && j.Revision == n.Notice.Revision
	if !ok || n.Route != c.Route || j.State == "review" || n.Notice.Kind == "waiting" && (j.State != "waiting" || noticeID(j) != n.Notice.ID) {
		n.State = "withdrawn"
		t.Put("outbox", n.Notice.ID, *n)
		return false
	}
	if !c.Summary || !j.Allowed {
		n.Notice.StatusOnly()
		n.UnreadQuestions = nil
	}
	return true
}

// markSending 在发请求前保存发送占用，重启时可识别结果不明的请求。
func markSending(t *store.Tx, n *delivery.Entry) {
	n.State = "sending"
	n.Attempts++
	t.Put("outbox", n.Notice.ID, *n)
}

// deliver 将 HTTP 受理与最终用户可见分开。超时不自动重发。
func (e *Engine) deliver(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			e.mu.RLock()
			r := e.route
			e.mu.RUnlock()
			var read questionReader
			if c, ready := e.clientState(); ready {
				read = c.ReadQuestion
			}
			n, ok := e.take(ctx, r.ID, now.Unix(), read)
			if !ok {
				continue
			}
			if err := e.sendNotice(ctx, r, n, now.Unix()); err != nil {
				e.mu.Lock()
				e.issue = "投递结果保存失败"
				e.mu.Unlock()
			}
		}
	}
}

// sendNotice 保留单次投递的重试间隔，将 HTTP 处理与下一条通知的认领分开。
func (e *Engine) sendNotice(ctx context.Context, r delivery.Route, n delivery.Entry, now int64) error {
	// 只有确实需要再次发送时才读取撤回状态，常规发送不额外查库。
	n.State, n.Due = r.SendChecked(ctx, n.Notice, func() bool {
		var live delivery.Entry
		err := e.DB.Update(func(t *store.Tx) error {
			t.Get("outbox", n.Notice.ID, &live)
			return nil
		})
		return err == nil && live.State == "sending"
	})
	if n.State == "retry" {
		delays := []int64{5, 30, 120, 600}
		if n.Attempts > len(delays) {
			n.State = "blocked"
		} else {
			n.Due = max(n.Due, now+delays[n.Attempts-1])
		}
	}
	return e.DB.Update(func(t *store.Tx) error {
		if n.State == "retry" || n.State == "blocked" {
			var live delivery.Entry
			if t.Get("outbox", n.Notice.ID, &live) && live.State == "withdrawn" {
				n.State = "withdrawn"
			}
		}
		t.Put("outbox", n.Notice.ID, n)
		return nil
	})
}
