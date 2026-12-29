package tasks

import (
	"context"
	"errors"
	"time"

	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/store"
)

// 关注只记录原任务引用与下次核对时间。环境、会话和轮次沿用最新任务的绑定。
type follow struct {
	Ref string
	Due int64
}

// follows 查询任务是否继续接收用户在 T3 直接发起的新轮次。
func follows(t *store.Tx, ref string) bool {
	var f follow
	return t.Get("following", ref, &f)
}

// Unwatch 取消未来轮次的登记，不中止已开始的执行或撤销其结果。
func (e *Engine) Unwatch(ref string) (View, error) {
	var v View
	err := e.DB.Update(func(t *store.Tx) error {
		j, ok := latest(t, ref)
		if !ok {
			return errors.New("TASK_NOT_FOUND")
		}
		t.Delete("following", ref)
		v = visible(t, j, config(t))
		return nil
	})
	return v, err
}

// refreshFollow 事件和用户查询只负责唤醒，网络请求在事务之外执行。
func refreshFollow(t *store.Tx, ref string) {
	if follows(t, ref) {
		t.Put("following", ref, follow{Ref: ref})
	}
}

// nextFollow 仅在上一轮已有确切结果时查后续轮次，避免把委派收尾当成新任务。
func (e *Engine) nextFollow(now int64) (Job, bool) {
	var j Job
	err := e.DB.Update(func(t *store.Tx) error {
		for _, f := range store.All[follow](t, "following") {
			if f.Due > now {
				continue
			}
			last, ok := latest(t, f.Ref)
			if !ok || last.Binding.ThreadID == "" {
				continue
			}
			switch last.State {
			case "completed", "failed", "interrupted", "cancelled":
				// 正常靠事件驱动。静默丢失事件时低频补查，重启或重连会提前唤醒。
				f.Due = now + 900
				t.Put("following", f.Ref, f)
				j = last
				return nil
			}
		}
		return nil
	})
	return j, err == nil && j.Key != ""
}

// followThreads 逐一核对已关注会话，不占用派单与问题查询的并发槽。
func (e *Engine) followThreads(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		for ctx.Err() == nil {
			c, ready := e.clientState()
			if !ready {
				break
			}
			j, ok := e.nextFollow(time.Now().Unix())
			if !ok {
				break
			}
			probe, stop := context.WithTimeout(ctx, 15*time.Second)
			b, err := c.NextBinding(probe, j.Binding, j.ResultRun)
			stop()
			if err == nil && b.RunID != "" {
				_, err = e.registerRun(b, j.Title, registration{scratch: j.Scratch, afterKey: j.Key})
			}
			if err != nil {
				// 网络错误只重试读取，不重发消息。取消关注或新事件已到达时保留其选择。
				_ = e.DB.Update(func(t *store.Tx) error {
					var f follow
					if t.Get("following", j.Ref, &f) && f.Due > 0 {
						f.Due = time.Now().Unix() + 60
						t.Put("following", j.Ref, f)
					}
					return nil
				})
			}
		}
	}
}
