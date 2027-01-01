package tasks

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/delivery"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/t3"
)

// reviewBackend 让原轮次的核对确定失败或恢复，不访问真实 T3。
type reviewBackend struct {
	fixture
	result t3.Result
	err    error
}

// Resolve 返回本次对原轮次的核对结果。
func (b reviewBackend) Resolve(context.Context, t3.Binding) (t3.Result, error) {
	return b.result, b.err
}

// reviewView 通过任务查询读取原轮次及其当前投递状态。
func reviewView(t *testing.T, e *Engine, j Job) View {
	t.Helper()
	v, err := e.Call("task_get", Input{Ref: j.Ref, Revision: j.Revision})
	if err != nil {
		t.Fatal(err)
	}
	return v.(View)
}

// checkReviewRun 重新领取核对工作，并确认仍执行同一原轮次。
func checkReviewRun(t *testing.T, e *Engine, original Job, result t3.Result, checkErr error) {
	t.Helper()
	j, ok := e.claim(nil, true)
	if !ok || j.Key != original.Key || j.Binding.RunID != original.Binding.RunID {
		t.Fatalf("没有核对原轮次：%+v", j.Binding)
	}
	e.work(context.Background(), reviewBackend{fixture: fixture{t: t}, result: result, err: checkErr}, j)
}

// installReviewTransport 隔离 HTTP 投递，并记录测试 Webhook 收到的每一个通知。
func installReviewTransport(t *testing.T, received *[]delivery.Notice, respond func(delivery.Notice) int) delivery.Route {
	t.Helper()
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	http.DefaultTransport = reviewTransport{received: received, respond: respond}
	return delivery.Route{URL: "https://api2.cursor.sh/automations/webhook/test", Secret: "example", ID: "test"}
}

// reviewTransport 在 HTTP 发出后注入指定的回执和竞态。
type reviewTransport struct {
	received *[]delivery.Notice
	respond  func(delivery.Notice) int
}

// RoundTrip 读取实际发送的通知，并返回本地模拟的 HTTP 回执。
func (r reviewTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	defer req.Body.Close()
	var n delivery.Notice
	if err := json.NewDecoder(req.Body).Decode(&n); err != nil {
		return nil, err
	}
	*r.received = append(*r.received, n)
	return &http.Response{StatusCode: r.respond(n), Header: make(http.Header), Body: http.NoBody}, nil
}

// TestReviewNoticeOnceAndTerminalDelivery 验证旧卡撤回、核对只发一次及原轮次终态继续投递。
func TestReviewNoticeOnceAndTerminalDelivery(t *testing.T) {
	e, _ := testEngine(t)
	j := questionJob(t, e)
	ctx := context.Background()
	now := time.Now().Unix()
	saveResult(t, e, j.Key, t3.Result{State: "waiting", Questions: []string{"old-question"}, ResultRun: "old-result"}, now-10)
	checkReviewRun(t, e, j, t3.Result{}, t3.ErrTaken)
	if v := reviewView(t, e, j); v.State != "review" || v.Notification != "pending" || !slices.Contains(v.Attention, "needs_check") {
		t.Fatalf("任务查询缺少待核对状态：%+v", v)
	}

	var received []delivery.Notice
	route := installReviewTransport(t, &received, func(delivery.Notice) int { return http.StatusNoContent })
	n, ok := e.take(ctx, route.ID, now, func(context.Context, t3.Binding, string) (json.RawMessage, error) {
		t.Fatal("核对提醒读取了旧问题正文")
		return nil, nil
	})
	if !ok {
		t.Fatal("没有可发的核对提醒")
	}
	if err := e.sendNotice(ctx, route, n, now); err != nil {
		t.Fatal(err)
	}
	if len(received) != 1 {
		t.Fatalf("Webhook 收到 %d 条通知", len(received))
	}
	review := received[0]
	if review.Kind != "review" || review.ID != j.Key+"-review" || review.Run != j.Binding.RunID || !slices.Contains(review.Attention, "needs_check") ||
		len(review.Questions) != 0 || len(review.QuestionBodies) != 0 || review.ResultRun != "" || review.Error != "" || review.Summary != "" {
		t.Fatalf("核对提醒含旧内容或缺少定位信息：%+v", review)
	}
	if v := reviewView(t, e, j); v.Notification != "accepted" {
		t.Fatalf("没有读到核对提醒的 HTTP 回执：%+v", v)
	}
	restarted, err := New(e.DB)
	if err != nil {
		t.Fatal(err)
	}
	e = restarted

	if err := e.Recheck(j.Key); err != nil {
		t.Fatal(err)
	}
	checkReviewRun(t, e, j, t3.Result{}, t3.ErrTaken)
	if _, ok := e.take(ctx, route.ID, now+120, nil); ok {
		t.Fatal("同轮再次进入 review 时重复提醒")
	}
	if err := e.Recheck(j.Key); err != nil {
		t.Fatal(err)
	}
	checkReviewRun(t, e, j, t3.Result{State: "completed", ResultRun: "actual-result", Text: "恢复后的结果"}, nil)
	n, ok = e.take(ctx, route.ID, now+120, nil)
	if !ok || n.Notice.Kind != "completed" || n.Notice.ID != j.Key {
		t.Fatalf("核对提醒吞掉了终态：%+v", n.Notice)
	}
	if err := e.sendNotice(ctx, route, n, now+120); err != nil {
		t.Fatal(err)
	}
	v := reviewView(t, e, j)
	if len(received) != 2 || received[1].ResultRun != "actual-result" || received[1].Summary != "恢复后的结果" ||
		v.State != "completed" || v.Notification != "accepted" || slices.Contains(v.Attention, "needs_check") {
		t.Fatalf("终态投递或查询结果错误：%+v，%+v", received, v)
	}
}

// TestReviewDeliveryRace 验证发送前回查撤回提醒，在途请求保留回执，后续终态仍可投递。
func TestReviewDeliveryRace(t *testing.T) {
	for _, tc := range []struct {
		name  string
		code  int
		state string
	}{
		{"领取后回查", 0, "withdrawn"},
		{"已在途并拒收正文", http.StatusRequestEntityTooLarge, "withdrawn"},
		{"已在途并限流", http.StatusTooManyRequests, "withdrawn"},
		{"已在途并阻塞", http.StatusForbidden, "withdrawn"},
		{"已在途并受理", http.StatusNoContent, "accepted"},
		{"在途投递结果未知", http.StatusServiceUnavailable, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, _ := testEngine(t)
			j := questionJob(t, e)
			checkReviewRun(t, e, j, t3.Result{}, t3.ErrTaken)
			ctx := context.Background()
			now := time.Now().Unix()
			recoverRun := func() {
				if err := e.Recheck(j.Key); err != nil {
					t.Fatal(err)
				}
				checkReviewRun(t, e, j, t3.Result{State: "completed", ResultRun: "actual", Text: "完成"}, nil)
			}
			var received []delivery.Notice
			route := installReviewTransport(t, &received, func(n delivery.Notice) int {
				if n.Kind == "completed" {
					return http.StatusNoContent
				}
				if tc.code == 0 || len(received) != 1 {
					t.Fatal("回查后仍发送过期核对提醒")
				}
				recoverRun()
				return tc.code
			})
			review, ok := e.take(ctx, route.ID, now, nil)
			if !ok {
				t.Fatal("无法领取核对提醒")
			}
			if tc.code == 0 {
				recoverRun()
			}
			if err := e.sendNotice(ctx, route, review, now); err != nil {
				t.Fatal(err)
			}
			s, err := e.Status()
			if err != nil || !slices.ContainsFunc(s.Notices, func(n delivery.Entry) bool {
				return n.Notice.ID == review.Notice.ID && n.State == tc.state
			}) {
				t.Fatalf("核对提醒回执错误：%+v，%v", s.Notices, err)
			}
			if err := e.Replay(review.Notice.ID); err == nil {
				t.Fatal("恢复后还能重放旧核对提醒")
			}
			completed, ok := e.take(ctx, route.ID, now+120, nil)
			if !ok || completed.Notice.Kind != "completed" {
				t.Fatalf("在途提醒阻塞终态：%+v", completed.Notice)
			}
			if err := e.sendNotice(ctx, route, completed, now+120); err != nil {
				t.Fatal(err)
			}
			if _, ok := e.take(ctx, route.ID, now+120, nil); ok || len(received) == 0 || received[len(received)-1].Kind != "completed" {
				t.Fatalf("终态后仍有遗留通知：%+v", received)
			}
		})
	}
}

// TestReviewNoticePolicy 验证发送权限在领取后收紧时仍生效，且受阻提醒可以手动补发。
func TestReviewNoticePolicy(t *testing.T) {
	e, _ := testEngine(t)
	j := questionJob(t, e)
	checkReviewRun(t, e, j, t3.Result{}, t3.ErrTaken)
	ctx := context.Background()
	now := time.Now().Unix()
	var received []delivery.Notice
	route := installReviewTransport(t, &received, func(delivery.Notice) int {
		if len(received) == 1 {
			return http.StatusForbidden
		}
		return http.StatusNoContent
	})
	n, ok := e.take(ctx, route.ID, now, nil)
	if !ok {
		t.Fatal("没有待发提醒")
	}
	if err := e.Configure(func(c *Config) error { c.Quiet = true; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := e.sendNotice(ctx, route, n, now); err != nil || len(received) != 0 {
		t.Fatalf("静默期间仍发送提醒：%v，%+v", err, received)
	}
	if err := e.Configure(func(c *Config) error { c.Quiet, c.Summary = false, false; return nil }); err != nil {
		t.Fatal(err)
	}
	n, ok = e.take(ctx, route.ID, now, nil)
	if !ok {
		t.Fatal("解除静默后提醒丢失")
	}
	if err := e.sendNotice(ctx, route, n, now); err != nil {
		t.Fatal(err)
	}
	if len(received) != 1 || received[0].Kind != "review" || received[0].Run != "" || len(received[0].Attention) != 0 {
		t.Fatalf("仅状态模式发送了正文相关信息：%+v", received)
	}
	if v := reviewView(t, e, j); v.Notification != "blocked" || v.State != "review" {
		t.Fatalf("任务查询未显示投递受阻：%+v", v)
	}
	if err := e.Replay(n.Notice.ID); err != nil {
		t.Fatal(err)
	}
	n, ok = e.take(ctx, route.ID, now, nil)
	if !ok {
		t.Fatal("手动补发未入队")
	}
	if err := e.sendNotice(ctx, route, n, now); err != nil {
		t.Fatal(err)
	}
	if len(received) != 2 || received[1].ID != received[0].ID || reviewView(t, e, j).Notification != "accepted" {
		t.Fatalf("手动补发未保留原通知或回执：%+v", received)
	}
}

// reviewMissingReceipt 记录提交和查询次数，模拟首次提交回执无法确认后找回轮次。
type reviewMissingReceipt struct {
	reviewBackend
	submissions, queries int
}

// Dispatch 模拟首次提交后无法确认绑定。
func (b *reviewMissingReceipt) Dispatch(context.Context, t3.Request) (t3.Binding, error) {
	b.submissions++
	return t3.Binding{}, t3.ErrTaken
}

// Recover 查询原提交并返回后来查到的实际轮次。
func (b *reviewMissingReceipt) Recover(context.Context, string) (t3.Binding, error) {
	b.queries++
	return t3.Binding{ThreadID: "original-thread", RunID: "recovered-run"}, nil
}

// TestReviewRecheckMissingReceipt 验证无轮次的首次提交只查一次绑定，待发提醒由终态替代。
func TestReviewRecheckMissingReceipt(t *testing.T) {
	e, _ := testEngine(t)
	submit(t, e, "lost-receipt")
	ctx := context.Background()
	b := &reviewMissingReceipt{reviewBackend: reviewBackend{
		fixture: fixture{t: t},
		result:  t3.Result{State: "completed", ResultRun: "recovered-run", Text: "原提交结果"},
	}}
	j, ok := e.claim(nil, true)
	if !ok {
		t.Fatal("首次提交未入队")
	}
	e.work(ctx, b, j)
	if v := reviewView(t, e, j); v.State != "review" || v.Notification != "pending" || v.Run != "" {
		t.Fatalf("丢回执后没有提醒：%+v", v)
	}
	if err := e.Recheck(j.Key); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		job, ok := e.claim(nil, true)
		if !ok || job.Key != j.Key {
			t.Fatal("未领取原提交的回查")
		}
		e.work(ctx, b, job)
	}
	n, ok := e.take(ctx, "test", time.Now().Unix(), nil)
	if !ok || n.Notice.Kind != "completed" || n.Notice.ResultRun != "recovered-run" || b.submissions != 1 || b.queries != 1 {
		t.Fatalf("恢复原提交失败或重复执行：%+v，提交 %d，查询 %d", n.Notice, b.submissions, b.queries)
	}
}
