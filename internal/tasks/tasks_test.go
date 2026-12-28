package tasks

import (
	"bytes"
	"context"
	"errors"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/delivery"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/store"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/t3"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// testEngine 使用独立的真实 SQLite 文件，测试边界与生产凭据隔离。
func testEngine(t *testing.T) (*Engine, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.sqlite")
	db, err := store.Open(path, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	e, err := New(db)
	if err != nil {
		t.Fatal(err)
	}

	e.client = t3.New(t3.Auth{})
	e.connected = true
	e.streams = map[string]bool{"1": true, "2": true, "3": true}
	if err = e.Configure(func(c *Config) error { c.Route = "test"; c.Summary = true; return nil }); err != nil {
		t.Fatal(err)
	}
	return e, path
}

// submit 返回真实持久层分配的引用。
func submit(t *testing.T, e *Engine, key string) View {
	t.Helper()
	v, err := e.Call("task_submit", Input{Request: key, Title: "同名任务", Message: "PRIVATE-MESSAGE-12345678"})
	if err != nil {
		t.Fatal(err)
	}
	return v.(View)
}

// TestConcurrentRetry 同一请求并行进入只能产生一轮，重启后仍不可复用不同参数。
func TestConcurrentRetry(t *testing.T) {
	e, path := testEngine(t)
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			_, err := e.Call("task_submit", Input{Request: "same", Title: "同名任务", Message: "PRIVATE-MESSAGE-12345678"})
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	s, err := e.Status()
	if err != nil || len(s.Jobs) != 1 {
		t.Fatal(err, len(s.Jobs))
	}
	if _, err = e.Call("task_submit", Input{Request: "same", Title: "X", Message: "Y"}); err == nil {
		t.Fatal("允许请求号冲突")
	}
	if _, ok := e.claim(nil, true); !ok {
		t.Fatal("未派发")
	}
	e.DB.Close()
	raw, err := os.ReadFile(path)
	if err != nil || bytes.Contains(raw, []byte("PRIVATE-MESSAGE")) {
		t.Fatal("明文落盘或读取失败")
	}
	if _, err = store.Open(path, bytes.Repeat([]byte{1}, 32)); err == nil {
		t.Fatal("错误密钥可用")
	}
	db, err := store.Open(path, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	next, err := New(db)
	if err != nil {
		t.Fatal(err)
	}
	j, ok := next.claim(nil, true)
	if !ok || j.State != "uncertain" {
		t.Fatal("盲目重派")
	}
}

// fixture 仅模拟 T3 边界，便于稳定制造乱序与回执丢失。
type fixture struct {
	t      *testing.T
	target string
}

// Dispatch 断言追问只使用原绑定。
func (f fixture) Dispatch(_ context.Context, r t3.Request) (t3.Binding, error) {
	if r.Previous.ThreadID != f.target {
		f.t.Errorf("错误的会话 %s", r.Previous.ThreadID)
	}
	if f.target == "" {
		f.target = r.Key
	}
	return t3.Binding{ThreadID: f.target, RunID: r.Key}, nil
}

// Recover 模拟查询失败。
func (f fixture) Recover(context.Context, string) (t3.Binding, error) {
	return t3.Binding{}, errors.New("unknown")
}

// LookupBinding 保留测试轮次，模拟 T3 返回的模型信息。
func (f fixture) LookupBinding(_ context.Context, b t3.Binding) (t3.Binding, error) {
	b.ModelSelection = t3.Model{InstanceID: "test", Model: "default"}
	return b, nil
}

// Resolve 为独立任务返回可检查的结果。
func (f fixture) Resolve(_ context.Context, b t3.Binding) (t3.Result, error) {
	return t3.Result{State: "completed", ResultRun: b.RunID, Text: "私有正文\n公开摘要：" + b.ThreadID[:8]}, nil
}

// TestParallel 运行两个同名任务、逆序结束、原会话追问并核对另一轮不受影响。
func TestParallel(t *testing.T) {
	e, _ := testEngine(t)
	a, b := submit(t, e, "a"), submit(t, e, "b")
	ctx := context.Background()
	f := fixture{t, ""}
	first, _ := e.claim(nil, true)
	e.work(ctx, f, first)
	second, _ := e.claim(map[string]bool{first.Key: true}, true)
	e.work(ctx, f, second)
	s, _ := e.Status()
	if len(s.Jobs) != 2 {
		t.Fatal("任务数量错误")
	}
	for _, i := range []int{1, 0} {
		e.work(ctx, f, s.Jobs[i])
	}
	s, _ = e.Status()
	if len(s.Notices) != 2 || s.Notices[0].Notice.Ref != b.Ref || s.Notices[1].Notice.Ref != a.Ref {
		t.Fatal("乱序串线")
	}
	if s.Notices[0].Notice.Summary != second.Key[:8] || s.Notices[1].Notice.Summary != first.Key[:8] {
		t.Fatal("摘要串线")
	}
	in := Input{Request: "q", Ref: b.Ref, Expected: 1, Message: "继续"}
	if _, err := e.Call("task_followup", in); err != nil {
		t.Fatal(err)
	}
	in.Request = "q2"
	if _, err := e.Call("task_followup", in); err == nil {
		t.Fatal("错误的版本")
	}
	next, _ := e.claim(nil, true)
	e.work(ctx, fixture{t, second.Key}, next)
	s, _ = e.Status()
	if len(s.Jobs) != 3 || s.Jobs[2].Revision != 2 || s.Jobs[2].Ref != b.Ref {
		t.Fatal("追问绑定错误")
	}
	e.Configure(func(c *Config) error { c.Summary = false; return nil })
	n, ok := e.take("test", time.Now().Unix())
	if !ok || n.Notice.Summary != "" || n.Notice.Title != "" {
		t.Fatal("未收紧权限")
	}
	restarted, err := New(e.DB)
	if err != nil {
		t.Fatal(err)
	}
	s, _ = restarted.Status()
	if s.Notices[0].State != "unknown" {
		t.Fatal("未知投递被重发")
	}
}

// TestInputs 审批提醒延迟、去重、解决后撤销。识别无效的旧版别名。
func TestInputs(t *testing.T) {
	e, _ := testEngine(t)
	input := Input{Request: "bad", Message: "x", Title: "x"}
	input.Target.Alias = "other"
	if _, err := e.Call("task_submit", input); err == nil {
		t.Fatal("未知别名被错误地当成 Scratch")
	}
	submit(t, e, "a")
	j, _ := e.claim(nil, true)
	err := e.DB.Update(func(tx *store.Tx) error {
		for _, ts := range []int64{1, 3, 12, 15} {
			apply(tx, &j, t3.Result{State: "waiting"}, ts)
		}
		apply(tx, &j, t3.Result{State: "running"}, 16)
		return nil
	})
	s, _ := e.Status()
	if err != nil || len(s.Notices) != 1 || s.Notices[0].State != "withdrawn" {
		t.Fatal("审批提醒未撤销")
	}
	if strings.Contains(delivery.Summary("公开摘要：token=demo"), "demo") {
		t.Fatal("敏感内容泄露")
	}
}

// TestCleanup 确认积压阻止清理，撤回后按保留时间清理密文与映射。
func TestCleanup(t *testing.T) {
	e, _ := testEngine(t)
	submit(t, e, "new")
	ctx := context.Background()
	j, _ := e.claim(nil, true)
	f := fixture{t, ""}
	e.work(ctx, f, j)
	s, _ := e.Status()
	e.work(ctx, f, s.Jobs[0])
	if err := e.Clean(time.Now(), true); err != nil {
		t.Fatal(err)
	}
	s, _ = e.Status()
	if len(s.Jobs) != 1 || len(s.Notices) != 1 {
		t.Fatal("误删积压")
	}
	if err := e.Withdraw(s.Notices[0].Notice.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.Clean(time.Now().Add(8*24*time.Hour), false); err != nil {
		t.Fatal(err)
	}
	s, _ = e.Status()
	if len(s.Jobs) != 1 || s.Jobs[0].Title != "" || s.Notices[0].Notice.Summary != "" {
		t.Fatal("正文清理失败")
	}
	if err := e.Clean(time.Now().Add(31*24*time.Hour), false); err != nil {
		t.Fatal(err)
	}
	s, _ = e.Status()
	if len(s.Jobs)+len(s.Notices) != 0 {
		t.Fatal("过期映射未清除")
	}
}

// TestEvents 接收重复或外部事件时不泄漏其他会话，游标与核对指令同时提交。
func TestEvents(t *testing.T) {
	e, _ := testEngine(t)
	submit(t, e, "events")
	j, _ := e.claim(nil, true)
	e.work(context.Background(), fixture{t, ""}, j)
	event := t3.Event{Name: "thread.run_settled", EventID: "one", Cursor: "a"}
	event.Data.ThreadID = "other"
	if err := e.record("stream", "event", event); err != nil {
		t.Fatal(err)
	}
	event.Data.ThreadID = j.Key
	event.Data.RunID = j.Key
	event.EventID = "two"
	event.Cursor = "b"
	for range 2 {
		if err := e.record("stream", "event", event); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.DB.Update(func(tx *store.Tx) error {
		var c string
		if !tx.Get("cursors", "stream", &c) || c != "b" || len(tx.IDs("inbox")) != 1 || tx.IDs("inbox")[0] != "two" {
			t.Error("游标或去重错误")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
