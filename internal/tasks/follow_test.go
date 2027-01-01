package tasks

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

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

// TestFollowHistoryGapAfterReconnect 从原生会话查询恢复后续轮次并核对持久化视图和终态回报。
func TestFollowHistoryGapAfterReconnect(t *testing.T) {
	e, _ := testEngine(t)
	client := nativeTaskClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Params struct {
				Name      string
				Arguments struct {
					ThreadID, EnvironmentID string
					RunLimit                int
				}
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Params.Name != "t3_thread_read" ||
			req.Params.Arguments.ThreadID != "thread-gap" || req.Params.Arguments.EnvironmentID != "mac" {
			t.Errorf("续接只能回读原会话：%+v，错误 %v", req, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		runID := "first"
		if req.Params.Arguments.RunLimit == 50 {
			runID = "recent"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": map[string]any{
			"structuredContent": map[string]any{
				"thread": map[string]string{
					"threadId": "thread-gap", "environmentId": "mac", "projectId": "p", "latestRunId": runID,
					"providerInstanceId": "test", "model": "default",
				},
				"recentRuns": []map[string]string{{"runId": runID, "providerInstanceId": "test", "model": "default"}},
			},
		}})
	})
	e.client = client
	in := Input{ThreadID: "thread-gap", EnvironmentID: "mac"}
	out, err := e.Call("task_track", in)
	if err != nil {
		t.Fatal(err)
	}
	first := out.(View)
	if first.Source != "manual" || !first.Following || first.Run != "first" || len(first.Attention) != 0 {
		t.Fatalf("首轮手动跟踪 = %+v", first)
	}
	job, ok := e.claim(nil, true)
	if !ok {
		t.Fatal("未登记首轮")
	}
	e.work(t.Context(), fixture{t, ""}, job)

	// 重启后两次相同事件只能恢复一个版本。实际关注循环调用只读的原生 MCP。
	restarted, err := New(e.DB)
	if err != nil {
		t.Fatal(err)
	}
	restarted.client = client
	event := t3.Event{Name: "thread.run_settled", EventID: "settled"}
	event.Data.ThreadID = in.ThreadID
	for range 2 {
		if err := restarted.record("test", "event", event); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	restarted.wg.Go(func() { restarted.followThreads(ctx) })
	t.Cleanup(func() { cancel(); restarted.wg.Wait() })
	select {
	case <-ctx.Done():
		t.Fatal("重连后没有登记后续轮")
	case <-restarted.wake:
	}
	cancel()
	restarted.wg.Wait()

	in.RunID = "recent"
	out, err = restarted.Call("task_track", in)
	if err != nil {
		t.Fatal(err)
	}
	second := out.(View)
	if second.Run != "recent" || second.Ref != first.Ref || second.Revision != 2 || second.Source != "observed" ||
		!slices.Equal(second.Attention, []string{"history_gap"}) {
		t.Fatalf("跨窗口续接 = %+v", second)
	}
	job, ok = restarted.claim(nil, true)
	if !ok || job.Binding.RunID != "recent" || job.State != "running" {
		t.Fatalf("后续轮未进入结果核对：%+v", job)
	}
	restarted.work(t.Context(), fixture{t, ""}, job)
	state, err := restarted.Status()
	if err != nil || len(state.Jobs) != 2 || len(state.Notices) != 2 {
		t.Fatalf("跨窗口轮次或回报重复：%d 轮，%d 条回报，错误 %v", len(state.Jobs), len(state.Notices), err)
	}
	notice := state.Notices[1].Notice
	if notice.Source != "observed" || notice.ResultRun != "recent" || !slices.Equal(notice.Attention, []string{"history_gap"}) {
		t.Fatalf("后续轮回报 = %+v", notice)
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
	ctx := context.Background()
	for _, id := range []string{"one", "two"} {
		// 两张卡在同一秒进入待发队列。
		saveResult(t, e, j.Key, t3.Result{State: "waiting", Questions: []string{id}}, 100)
	}
	// 上一张卡的解决事件迟到时，不能撤回当前卡。
	questionResolved(t, e, j, "one")
	item, ok := e.take(ctx, "test", 100, nil)
	n := item.Notice
	if !ok || n.Ref != v.Ref || n.Thread != "qthread-1" || n.Run != "r1" || n.Environment != "mac" || len(n.Questions) != 1 || n.Questions[0] != "two" {
		t.Fatal("取到过期问题或绑定错误", item)
	}
	if _, ok = e.take(ctx, "test", 101, nil); ok {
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

// TestFollowAcrossManualRun 验证手动补查过的中间轮次不会卡住原任务或重复投递。
func TestFollowAcrossManualRun(t *testing.T) {
	e, _ := testEngine(t)
	first := questionJob(t, e)
	saveResult(t, e, first.Key, t3.Result{State: "completed", ResultRun: first.Binding.RunID, Text: "开始"}, 1)
	b := first.Binding
	b.RunID = "middle"
	manual, err := e.registerRun(b, "", registration{manual: true, single: true})
	if err != nil || manual.Ref == first.Ref {
		t.Fatal(manual, err)
	}
	// 关注循环走到已经单独登记的一轮时，复用它，并推进原会话的补查起点。
	observed, err := e.registerRun(b, "", registration{afterKey: first.Key, historyGap: true})
	if err != nil || observed.Ref != manual.Ref || observed.Source != "manual" || !slices.Contains(observed.Attention, "history_gap") {
		t.Fatal(observed, err)
	}
	restarted, err := New(e.DB)
	if err != nil {
		t.Fatal(err)
	}
	anchor, ok := restarted.nextFollow(time.Now().Unix())
	if !ok || anchor.ResultRun != "middle" || reviewView(t, e, first).ResultRun != first.Binding.RunID {
		t.Fatal(anchor)
	}
	// 先出现的承接轮不能被当作新的任务，再确认真实后续轮仍能恢复。
	b.RunID = "actual"
	if next, err := restarted.registerRun(b, "", registration{afterKey: anchor.Key}); err != nil || next.Ref != "" {
		t.Fatal(next, err)
	}
	pending, ok := restarted.claim(nil, true)
	if !ok || pending.Ref != manual.Ref {
		t.Fatal(pending)
	}
	saveResult(t, restarted, pending.Key, t3.Result{State: "completed", ResultRun: b.RunID, Text: "补查结果"}, 2)
	anchor, ok = restarted.nextFollow(time.Now().Unix())
	if !ok || anchor.ResultRun != "actual" {
		t.Fatal(anchor)
	}
	b.RunID = "last"
	last, err := restarted.registerRun(b, "", registration{afterKey: anchor.Key})
	if err != nil || last.Ref != first.Ref || last.Revision != 2 || last.Source != "observed" {
		t.Fatal(last, err)
	}
}

// TestManualResultAcrossMissingWindow 跨窗口时先等手动补查确认最新轮归属，避免同一结果通知两次。
func TestManualResultAcrossMissingWindow(t *testing.T) {
	e, _ := testEngine(t)
	j := questionJob(t, e)
	saveResult(t, e, j.Key, t3.Result{State: "completed", ResultRun: j.Binding.RunID, Text: "开始"}, 1)
	b := j.Binding
	b.RunID = "manual-source"
	manual, err := e.registerRun(b, "", registration{manual: true, single: true})
	if err != nil {
		t.Fatal(err)
	}
	b.RunID = "latest"
	if seen, err := e.registerRun(b, "", registration{afterKey: j.Key, historyGap: true}); err != nil || seen.Ref != "" {
		t.Fatal(seen, err)
	}
	pending, ok := e.claim(nil, true)
	if !ok || pending.Ref != manual.Ref {
		t.Fatal(pending)
	}
	saveResult(t, e, pending.Key, t3.Result{State: "completed", ResultRun: b.RunID, Text: "追加"}, 2)
	v := reviewView(t, e, pending)
	if !slices.Contains(v.Attention, "history_gap") || v.Source != "manual" {
		t.Fatal(v)
	}
	s, err := e.Status()
	if err != nil || len(s.Jobs) != 2 || len(s.Notices) != 2 {
		t.Fatal(err, s.Hints)
	}
	anchor, ok := e.nextFollow(time.Now().Unix())
	if !ok || anchor.ResultRun != b.RunID {
		t.Fatal(anchor)
	}
}

// TestManualReviewAcrossGap 单轮补查需要核对期间，跨窗口遇到承接轮仍应等原结果。
func TestManualReviewAcrossGap(t *testing.T) {
	e, _ := testEngine(t)
	j := questionJob(t, e)
	saveResult(t, e, j.Key, t3.Result{State: "completed", ResultRun: j.Binding.RunID, Text: "开始"}, 1)
	b := j.Binding
	b.RunID = "manual-source"
	m, err := e.registerRun(b, "", registration{manual: true, single: true})
	if err != nil {
		t.Fatal(err)
	}
	pending, ok := e.claim(nil, true)
	if !ok || pending.Ref != m.Ref {
		t.Fatal(pending)
	}
	e.work(t.Context(), reviewBackend{fixture: fixture{t: t}, err: t3.ErrTaken}, pending)
	if reviewView(t, e, pending).State != "review" {
		t.Fatal("未进入核对")
	}
	b.RunID = "actual"
	if seen, err := e.registerRun(b, "", registration{afterKey: j.Key, historyGap: true}); err != nil || seen.Ref != "" {
		t.Fatal(seen, err)
	}
	if err := e.Recheck(pending.Key); err != nil {
		t.Fatal(err)
	}
	checkReviewRun(t, e, pending, t3.Result{State: "completed", ResultRun: b.RunID, Text: "补查完成"}, nil)
	s, err := e.Status()
	if err != nil || len(s.Jobs) != 2 || !slices.Contains(reviewView(t, e, pending).Attention, "history_gap") {
		t.Fatal(err, s.Hints)
	}
}
