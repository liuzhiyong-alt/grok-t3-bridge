package tasks

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/delivery"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/store"
)

// noticeID 为同一轮的核对、等待输入和终态通知分配各自的去重键。
func noticeID(j Job) string {
	if j.State == "review" {
		return j.Key + "-review"
	}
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

// withdraw 在输入请求解决后撤回原卡。
func withdraw(t *store.Tx, j Job) {
	if j.Waiting != 0 {
		withdrawNotice(t, noticeID(j))
	}
}

// withdrawNotice 撤回未发提醒，已在途的请求只阻止重试，最终仍记录实际回执。
func withdrawNotice(t *store.Tx, id string) {
	var n delivery.Entry
	if t.Get("outbox", id, &n) && (isPending(n) || n.State == "sending" || n.Notice.Kind == "review" && n.State == "blocked") {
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
	if c := config(t); j.Allowed && c.Summary {
		n.UpdatedAt, n.Source, n.Attention = j.updatedAt(), j.source(), j.attention(c)
		n.Link = j.Binding.Link
		n.Thread, n.Environment = j.Binding.ThreadID, j.Binding.EnvironmentID
		n.Run = j.Binding.RunID
		n.Workspace = j.Workspace.Name
		n.Title = j.Title
		// 核对提醒只提供定位信息，避免把先前的结果、问题或读取错误作为本次回报。
		if j.State != "review" {
			n.ResultRun, n.Questions = j.ResultRun, j.Questions
			n.Summary, n.Error = j.Summary, j.Error
		}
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
		c := config(t)
		if !t.Get("outbox", id, &n) || n.Route != c.Route || n.State == "withdrawn" || n.State == "sending" ||
			n.Notice.Kind == "review" && !checkNotice(t, &n, c) {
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
	switch {
	case j.State == "review" || n.Notice.Kind == "review":
		ok = ok && j.State == "review" && n.Notice.Kind == "review" && noticeID(j) == n.Notice.ID
	case n.Notice.Kind == "waiting":
		ok = ok && j.State == "waiting" && noticeID(j) == n.Notice.ID
	}
	if !ok || n.Route != c.Route {
		n.State = "withdrawn"
		t.Put("outbox", n.Notice.ID, *n)
		return false
	}
	if !c.Summary || !j.Allowed {
		n.Notice.StatusOnly()
		n.UnreadQuestions = nil
	} else if n.Notice.HasContent() && j.HistoryGap {
		// 领取之后才发现的历史缺口也必须随同一结果交付。
		n.Notice.Attention = j.attention(c)
		n.Notice.UpdatedAt = j.updatedAt()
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
	ready, err := e.prepareSend(&n, false)
	if err != nil || !ready {
		return err
	}
	// 413 只允许在同一路由和最新权限下补发。拒绝时保留事务已保存的暂停或撤回状态。
	n.State, n.Due = r.SendChecked(ctx, n.Notice, func() bool {
		ready, err = e.prepareSend(&n, true)
		return err == nil && ready
	})
	if err != nil || !ready {
		return err
	}
	if n.State == "retry" {
		delays := []int64{5, 30, 120, 600}
		if n.Attempts > len(delays) {
			n.State = "blocked"
		} else {
			n.Due = max(n.Due, now+delays[n.Attempts-1])
		}
	}
	return e.DB.Update(func(t *store.Tx) error {
		failed := n.State == "retry" || n.State == "blocked"
		if n.Notice.Kind == "review" || failed {
			var live delivery.Entry
			// 回查恢复并清理历史后，迟到的回执不能重新创建已清理的提醒。
			if !t.Get("outbox", n.Notice.ID, &live) {
				return nil
			}
			if failed && live.State == "withdrawn" {
				// 明确拒收仍须保留当前核对的手动补发入口；已恢复的轮次维持撤回。
				if recoverReview(t, live, &n) {
					return nil
				}
				n.State = "withdrawn"
			}
		}
		t.Put("outbox", n.Notice.ID, n)
		return nil
	})
}

// prepareSend 在发出 HTTP 前再核对一次，处理领取后发生的手动回查或策略收紧。
func (e *Engine) prepareSend(n *delivery.Entry, fallback bool) (bool, error) {
	var ready bool
	err := e.DB.Update(func(t *store.Tx) error {
		var live delivery.Entry
		c := config(t)
		if !t.Get("outbox", n.Notice.ID, &live) {
			return nil
		}
		// 回查撤回时请求尚未发出或已被 413 明确拒收，重新进入核对才重建提醒。
		if live.State == "withdrawn" {
			recoverReview(t, live, nil)
			return nil
		}
		if live.State != "sending" || !checkNotice(t, &live, c) {
			return nil
		}
		if c.Quiet || c.QueryOnly || fallback && (!live.Notice.HasContent() || !slices.Equal(n.Notice.Attention, live.Notice.Attention)) {
			// 只有首次 HTTP 还未发出时退还尝试次数。413 后降为仅状态需重新认领。
			live.State = "pending"
			if !fallback {
				live.Attempts--
			}
			t.Put("outbox", live.Notice.ID, live)
			return nil
		}
		*n = live
		ready = true
		return nil
	})
	return ready, err
}

// recoverReview 只处理能证明未被接受的提醒。回查未结束时释放占位，仍需核对时保留真实拒收状态。
func recoverReview(t *store.Tx, live delivery.Entry, rejected *delivery.Entry) bool {
	if live.Notice.Kind != "review" {
		return false
	}
	key, _, _ := strings.Cut(live.Notice.ID, "-")
	var job Job
	if !t.Get("operations", key, &job) {
		return false
	}
	switch job.State {
	case "running", "uncertain":
		t.Delete("outbox", live.Notice.ID)
	case "review":
		if rejected != nil {
			t.Put("outbox", live.Notice.ID, *rejected)
		} else {
			t.Delete("outbox", live.Notice.ID)
			enqueue(t, job, "")
		}
	default:
		return false
	}
	return true
}
