package tasks

import (
	"context"
	"errors"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/t3"
	"time"

	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/delivery"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/store"
)

// Recheck 只核对已保存的绑定或查询首次提交，绝不通过重新执行补齐丢失回执。
func (e *Engine) Recheck(key string) error {
	err := e.DB.Update(func(t *store.Tx) error {
		var j Job
		if !t.Get("operations", key, &j) {
			return errors.New("未找到记录")
		}
		switch j.State {
		case "review", "uncertain":
			if j.Binding.RunID != "" {
				j.State = "running"
			} else if j.Revision == 1 {
				j.State = "uncertain"
			} else {
				return errors.New("追加回执丢失，请在原会话核实，不会自动重发")
			}
		case "running", "waiting":
		default:
			return errors.New("本轮无需重新核对")
		}
		j.Next = 0
		j.Checks = 0
		j.Error = ""
		t.Put("operations", key, j)
		return nil
	})
	e.signal()
	return err
}

// Withdraw 撤回本机未投递通知，已提交到远端的通知不受影响。
func (e *Engine) Withdraw(id string) error {
	return e.DB.Update(func(t *store.Tx) error {
		var n delivery.Entry
		if !t.Get("outbox", id, &n) || n.State == "sending" || n.State == "accepted" {
			return errors.New("该通知已发出或正在发送")
		}
		n.State = "withdrawn"
		t.Put("outbox", id, n)
		return nil
	})
}

// Clean 对仍有执行、核对或通知积压的任务保留完整历史。手动清理只作用于终态。
func (e *Engine) Clean(now time.Time, immediate bool) error {
	return e.DB.Update(func(t *store.Tx) error {
		jobs := store.All[Job](t, "operations")
		entries := store.All[delivery.Entry](t, "outbox")
		protected := map[string]bool{}
		for _, n := range entries {
			if n.State != "accepted" && n.State != "withdrawn" {
				protected[n.Notice.Ref] = true
			}
		}
		for _, j := range jobs {
			switch j.State {
			case "completed", "failed", "cancelled", "interrupted":
			default:
				protected[j.Ref] = true
			}
		}
		removed := map[string]bool{}
		stripped := map[string]bool{}
		for _, j := range jobs {
			if protected[j.Ref] {
				continue
			}
			current, ok := latest(t, j.Ref)
			if !ok && !removed[j.Ref] {
				continue
			}
			age := now.Sub(time.Unix(current.Updated, 0))
			if immediate || removed[j.Ref] || age >= 30*24*time.Hour {
				removed[j.Ref] = true
				t.Delete("operations", j.Key)
				t.Delete("tasks", j.Ref)
			} else if age >= 7*24*time.Hour {
				stripped[j.Ref] = true
				j.Message = ""
				j.Title = ""
				j.Summary = ""
				j.Allowed = false
				t.Put("operations", j.Key, j)
			}
		}
		for _, n := range entries {
			if removed[n.Notice.Ref] {
				t.Delete("outbox", n.Notice.ID)
			} else if stripped[n.Notice.Ref] {
				n.Notice.Title = ""
				n.Notice.Summary = ""
				t.Put("outbox", n.Notice.ID, n)
			}
		}
		for _, id := range t.IDs("requests") {
			var key string
			var j Job
			if t.Get("requests", id, &key) && !t.Get("operations", key, &j) {
				t.Delete("requests", id)
			}
		}
		for _, id := range t.IDs("inbox") {
			var at int64
			if t.Get("inbox", id, &at) && now.Unix()-at > 30*86400 {
				t.Delete("inbox", id)
			}
		}
		return nil
	})
}

// Project 只允许本地管理界面登记单个项目，外部调用只认固定别名。
func (e *Engine) Project(ctx context.Context, root string) error {
	var target t3.Target
	if root != "" {
		c, _, ready := e.clientState()
		if !ready {
			return errors.New("请先连接 T3")
		}
		var err error
		target, err = c.ResolveProject(ctx, root)
		if err != nil {
			return err
		}
	}
	return e.Configure(func(c *Config) error {
		c.Project, c.Base, c.Remote, c.Root = target.ID, target.Base, target.Remote, target.Root
		c.Alias = "personal"
		return nil
	})
}
