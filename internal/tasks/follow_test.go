package tasks

import (
	"context"
	"testing"
	"time"

	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/store"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/t3"
)

// TestFollowLifecycle 检查手工轮次、重复事件、重启、到期和取消关注与网络回执交错。
func TestFollowLifecycle(t *testing.T) {
	e, _ := testEngine(t)
	b := t3.Binding{ThreadID: "manual-01", EnvironmentID: "mac", RunID: "first"}
	v, err := e.registerRun(b, "订单导出", registration{scratch: true, launch: true})
	if err != nil || !v.Following {
		t.Fatal(v, err)
	}
	now := time.Now().Unix()
	if _, ok := e.nextFollow(now); ok {
		t.Fatal("在途工作不应提前当成下一轮")
	}
	j, _ := e.claim(nil, true)
	e.work(context.Background(), fixture{t, ""}, j)
	if _, ok := e.nextFollow(now); !ok {
		t.Fatal("结束后未核对后续轮次")
	}
	event := t3.Event{Name: "thread.needs_input", EventID: "question"}
	event.Data.ThreadID = b.ThreadID
	for range 2 {
		if err = e.record("test", "event", event); err != nil {
			t.Fatal(err)
		}
	}
	anchor, ok := e.nextFollow(now)
	if !ok || anchor.Key != j.Key {
		t.Fatal("后续问题未触发核对")
	}
	b.RunID = "user"
	for range 2 {
		user, err := e.registerRun(b, "订单导出", registration{scratch: true, afterKey: anchor.Key})
		if err != nil || user.Revision != 2 || user.Ref != v.Ref || user.Project != "" {
			t.Fatal(user, err)
		}
	}
	second, _ := e.claim(nil, true)
	e.work(context.Background(), fixture{t, ""}, second)
	s, _ := e.Status()
	if len(s.Notices) != 2 {
		t.Fatal("人工轮次重复")
	}
	for _, entry := range s.Notices {
		if err = e.Withdraw(entry.Notice.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err = e.Clean(time.Now().Add(31*24*time.Hour), false); err != nil {
		t.Fatal(err)
	}
	restarted, err := New(e.DB)
	if err != nil {
		t.Fatal(err)
	}
	anchor, ok = restarted.nextFollow(now)
	if !ok || anchor.Binding.RunID != "user" || anchor.Summary != "" || anchor.Title != "订单导出" {
		t.Fatal("重启或清理丢失绑定或未清正文")
	}
	out, err := restarted.Call("task_unwatch", Input{Ref: v.Ref})
	if err != nil || out.(View).Following {
		t.Fatal(out, err)
	}
	b.RunID = "late"
	if got, err := restarted.registerRun(b, "", registration{scratch: true, afterKey: anchor.Key}); err != nil || got.Ref != "" {
		t.Fatal("晚到的补查恢复了已取消的关注")
	}
	if _, ok := restarted.nextFollow(now + 3600); ok {
		t.Fatal("取消后仍在关注")
	}
}

// TestQuestionReplacement 确认同一轮连续两张问题卡只发当前仍待答的一张。
func TestQuestionReplacement(t *testing.T) {
	e, _ := testEngine(t)
	v, err := e.track(t3.Binding{ThreadID: "qthread-1", EnvironmentID: "mac", RunID: "r1"}, "选择题")
	if err != nil {
		t.Fatal(err)
	}
	j, _ := e.claim(nil, true)
	if err = e.DB.Update(func(tx *store.Tx) error {
		for _, n := range []int64{1, 11, 12, 22, 25} {
			id := "one"
			if n >= 12 {
				id = "two"
			}
			apply(tx, &j, t3.Result{State: "waiting", Questions: []string{id}}, n)
		}
		tx.Put("operations", j.Key, j)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	item, ok := e.take("test", 26)
	n := item.Notice
	if !ok || n.Ref != v.Ref || n.Thread != "qthread-1" || n.Run != "r1" || n.Environment != "mac" || len(n.Questions) != 1 || n.Questions[0] != "two" {
		t.Fatal("取到过期问题或绑定错误", item)
	}
	if _, ok = e.take("test", 27); ok {
		t.Fatal("同一张卡重复投递")
	}
}

// TestFollowHistory 检查补查一条未登记的历史不改变持续关注的起点。
func TestFollowHistory(t *testing.T) {
	e, _ := testEngine(t)
	b := t3.Binding{ThreadID: "historical", RunID: "current", EnvironmentID: "mac"}
	first, err := e.track(b, "主会话")
	if err != nil {
		t.Fatal(err)
	}
	b.RunID = "old"
	old, err := e.registerRun(b, "旧结果", registration{single: true})
	if err != nil || old.Ref == first.Ref || old.Following {
		t.Fatal(old, err)
	}
	b.RunID = "next"
	next, err := e.registerRun(b, "", registration{})
	if err != nil || next.Ref != first.Ref || !next.Following || next.Revision != 2 {
		t.Fatal(next, err)
	}
}

// TestFollowAfterOffline 用已有轮次模拟订阅端长时间不可达，恢复后只读原结果。
func TestFollowAfterOffline(t *testing.T) {
	e, _ := testEngine(t)
	_, err := e.track(t3.Binding{ThreadID: "offline-case", RunID: "r"}, "离线")
	if err != nil {
		t.Fatal(err)
	}
	j, _ := e.claim(nil, true)
	j.Checks = 29
	e.work(context.Background(), disconnected{fixture{t, ""}}, j)
	s, _ := e.Status()
	if s.Jobs[0].State != "running" || s.Jobs[0].Checks != 30 {
		t.Fatal("断线后不再跟踪")
	}
	if err = e.record("stream", "active", t3.Event{}); err != nil {
		t.Fatal(err)
	}
	j, ok := e.claim(nil, true)
	if !ok || j.Binding.RunID != "r" {
		t.Fatal("重连未唤醒原轮次")
	}
	e.work(context.Background(), fixture{t, ""}, j)
	s, _ = e.Status()
	if len(s.Notices) != 1 || s.Jobs[0].State != "completed" {
		t.Fatal("未恢复")
	}
}

type disconnected struct{ fixture }

// Resolve 模拟已登记轮次的外部读取断开。
func (disconnected) Resolve(context.Context, t3.Binding) (t3.Result, error) {
	return t3.Result{}, t3.ErrUnavailable
}
