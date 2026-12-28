package tasks

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/delivery"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/store"
	"time"
)

// noticeID 按版本和输入周期确定本地去重键。
func noticeID(j Job) string {
	if j.Waiting != 0 {
		return fmt.Sprintf("%s-%d", j.Key, j.Waiting)
	}
	return j.Key
}

// withdraw 解决后撤销尚未发出的输入提醒。
func withdraw(t *store.Tx, j Job) {
	if j.Waiting == 0 {
		return
	}
	id := noticeID(j)
	var n delivery.Entry
	if t.Get("outbox", id, &n) && (n.State == "pending" || n.State == "retry") {
		n.State = "withdrawn"
		t.Put("outbox", id, n)
	}
}

// enqueue 固化单轮通知，不在投递时拼接后来的消息。
func enqueue(t *store.Tx, j Job) {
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
		n.Title = delivery.Safe(j.Title, 70)
		n.Summary = j.Summary
	}
	t.Put("outbox", id, delivery.Entry{Notice: n, Route: j.Route, State: "pending"})
}

// SetRoute 切换本机凭据不会自动确认新的目标。
func (e *Engine) SetRoute(r delivery.Route) { e.mu.Lock(); e.route = r; e.mu.Unlock() }

// ProbeRoute 手动验证目标，只有用户看到相同代码后才能启用。
func (e *Engine) ProbeRoute(ctx context.Context) (string, error) {
	e.mu.RLock()
	r := e.route
	e.mu.RUnlock()
	code := rand.Text()[:8]
	state, _ := r.Send(ctx, delivery.Notice{Schema: "bridge.notice.v1", ID: rand.Text(), Ref: code, Kind: "verification", Revision: 1})
	if state != "accepted" {
		return "", fmt.Errorf("验证通知未确认受理 (%s)", state)
	}
	return code, nil
}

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

// take 先占用投递再发请求。更换目标、用户接管或收紧权限后禁止泄露旧正文。
func (e *Engine) take(route string, now int64) (delivery.Entry, bool) {
	var item delivery.Entry
	err := e.DB.Update(func(t *store.Tx) error {
		c := config(t)
		if route == "" || c.Route != route || c.Quiet || c.QueryOnly || !c.Enabled {
			return nil
		}
		busy := map[string]bool{}
		for _, n := range store.All[delivery.Entry](t, "outbox") {
			if n.State != "pending" && n.State != "retry" {
				continue
			}
			ref := n.Notice.Ref
			if busy[ref] {
				continue
			}
			busy[ref] = true
			if n.Due > now {
				continue
			}
			j, ok := latest(t, ref)
			if !ok || n.Route != route || j.State == "review" || j.Project != "" && j.Project != c.Project || n.Notice.Kind == "waiting" && (j.State != "waiting" || noticeID(j) != n.Notice.ID) {
				n.State = "withdrawn"
				t.Put("outbox", n.Notice.ID, n)
				continue
			}
			if !c.Summary || !j.Allowed {
				n.Notice.Title = ""
				n.Notice.Summary = ""
			}
			n.State = "sending"
			n.Attempts++
			t.Put("outbox", n.Notice.ID, n)
			item = n
			break
		}
		return nil
	})
	return item, err == nil && item.State == "sending"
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
			n, ok := e.take(r.ID, now.Unix())
			if !ok {
				continue
			}
			n.State, n.Due = r.Send(ctx, n.Notice)
			if n.State == "retry" {
				delays := []int64{5, 30, 120, 600}
				if n.Attempts > len(delays) {
					n.State = "blocked"
				} else {
					n.Due = max(n.Due, now.Unix()+delays[n.Attempts-1])
				}
			}
			if err := e.DB.Update(func(t *store.Tx) error { t.Put("outbox", n.Notice.ID, n); return nil }); err != nil {
				e.mu.Lock()
				e.issue = "投递结果保存失败"
				e.mu.Unlock()
			}
		}
	}
}
