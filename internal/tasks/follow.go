package tasks

import (
	"context"
	"errors"
	"time"

	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/store"
)

// 关注记录原任务和补查起点，环境、会话沿用最新任务的绑定。
type follow struct {
	Ref string
	Due int64
	// 单轮补查独立持有结果。只有自动跟踪确实走到这一轮时才能跨过它。
	AfterKey, AfterRun, SingleKey string
	PendingGap                    string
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
	var f follow
	if t.Get("following", ref, &f) {
		f.Due = 0
		t.Put("following", ref, f)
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
				// 只改变本次查询起点，保留原任务实际结果轮。
				if f.AfterKey == j.Key && f.AfterRun != "" {
					j.ResultRun = f.AfterRun
				}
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
			next, err := c.NextBinding(probe, j.Binding, j.ResultRun)
			stop()
			if err == nil && next.RunID != "" {
				_, err = e.registerRun(next.Binding, j.Title, registration{
					scratch: j.Scratch, afterKey: j.Key, historyGap: next.HistoryGap,
				})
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

// advanceSingleRun 跨过已单独跟踪的后续轮，避免重复投递或永远停在原起点。
func advanceSingleRun(t *store.Tx, key string, single *Job, gap bool) {
	var anchor Job
	var f follow
	if !t.Get("operations", key, &anchor) || !t.Get("following", anchor.Ref, &f) {
		return
	}
	current, ok := latest(t, anchor.Ref)
	if !ok || current.Key != key {
		return
	}
	// 单轮补查可能先于重连，补记刚确认的窗口缺口，保留原始登记来源。
	if gap && !single.HistoryGap {
		single.HistoryGap = true
		single.Updated = time.Now().Unix()
		t.Put("operations", single.Key, *single)
	}
	run := single.ResultRun
	if run == "" {
		run = single.Binding.RunID
	}
	if f.AfterKey == key && f.AfterRun == run {
		return
	}
	f.AfterKey, f.AfterRun, f.SingleKey, f.Due, f.PendingGap = key, run, single.Key, 0, ""
	t.Put("following", anchor.Ref, f)
}

// canAdvanceFollow 只在先前单轮补查已确定结果归属后才允许登记下一轮。
func canAdvanceFollow(t *store.Tx, previous Job, key, run string, waitForGap bool) bool {
	var f follow
	if previous.Key != key || !t.Get("following", previous.Ref, &f) {
		return false
	}
	// 跨窗口只知道最新轮，不能在单轮补查返回前把它认成独立续轮。
	if waitForGap {
		f.AfterKey, f.PendingGap = key, run
		t.Put("following", f.Ref, f)
		return false
	}
	var single Job
	if f.AfterKey != key || f.SingleKey == "" || !t.Get("operations", f.SingleKey, &single) {
		return true
	}
	return !single.awaitingResult()
}

// awaitingResult 回查未确认归属的单轮仍可能交付承接轮，不能提前另建任务。
func (j Job) awaitingResult() bool {
	return j.State == "running" || j.State == "waiting" || j.State == "review"
}

// settleSingleRun 真实结果可能来自承接轮。先移动关联关注的游标，再唤醒后续查询。
func settleSingleRun(t *store.Tx, j *Job) {
	for _, f := range store.All[follow](t, "following") {
		if f.PendingGap != "" {
			anchor, ok := latest(t, f.Ref)
			if !ok || anchor.Key != f.AfterKey || anchor.Binding.ThreadID != j.Binding.ThreadID || anchor.Binding.EnvironmentID != j.Binding.EnvironmentID {
				continue
			}
			if f.PendingGap == j.ResultRun {
				j.HistoryGap = true
				f.AfterKey, f.AfterRun, f.SingleKey, f.PendingGap = anchor.Key, j.ResultRun, j.Key, ""
			}
			// 若是另一轮的结果，也应立即重新核实窗口。
			f.Due = 0
			t.Put("following", f.Ref, f)
		} else if f.SingleKey == j.Key {
			if j.ResultRun != "" {
				f.AfterRun = j.ResultRun
			}
			f.Due = 0
			t.Put("following", f.Ref, f)
		}
	}
}
