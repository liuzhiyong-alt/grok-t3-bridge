package tasks

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/delivery"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/store"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/t3"
)

// TestResultEvidence 验证缺文保留实际结果轮，后续新轮不会改写旧索引。
func TestResultEvidence(t *testing.T) {
	e, _ := testEngine(t)
	j := questionJob(t, e)
	saveResult(t, e, j.Key, t3.Result{State: "completed", ResultRun: "actual"}, time.Now().Unix())
	first := reviewView(t, e, j)
	if _, err := time.Parse(time.RFC3339, first.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	if first.State != "completed" || first.ResultRun != "actual" || !slices.Equal(first.Attention, []string{"no_result_text"}) {
		t.Fatal(first)
	}
	b := j.Binding
	b.RunID = "later"
	next, err := e.registerRun(b, "", registration{})
	if err != nil || next.Ref != first.Ref || next.Revision != 2 || next.Source != "bridge" {
		t.Fatal(next, err)
	}
	newer, ok := e.claim(nil, true)
	if !ok {
		t.Fatal("未找到新轮次")
	}
	saveResult(t, e, newer.Key, t3.Result{State: "completed", Text: "有证据", ResultRun: b.RunID}, time.Now().Unix())
	list, err := e.Call("task_list", Input{Compact: true})
	if err != nil {
		t.Fatal(err)
	}
	index := list.([]View)
	if len(index) != 1 || len(index[0].Attention) != 0 || index[0].Summary != "" || index[0].UpdatedAt == "" {
		t.Fatal(index)
	}
	n, ok := e.take(t.Context(), "test", time.Now().Unix(), nil)
	if !ok || n.Notice.Source != "manual" || n.Notice.UpdatedAt != first.UpdatedAt || !slices.Equal(n.Notice.Attention, first.Attention) {
		t.Fatal(n)
	}
	if got := reviewView(t, e, j); got.ResultRun != "actual" || got.Summary != "" {
		t.Fatal(got)
	}
}

// TestStatusPrivacy 覆盖登记后收紧权限、随后重新开启以及状态载荷被拒收。
func TestStatusPrivacy(t *testing.T) {
	e, _ := testEngine(t)
	j := questionJob(t, e)
	if err := e.Configure(func(c *Config) error { c.Summary = false; return nil }); err != nil {
		t.Fatal(err)
	}
	saveResult(t, e, j.Key, t3.Result{State: "completed", Text: "不应出现在通知里", ResultRun: "actual"}, time.Now().Unix())
	if err := e.Configure(func(c *Config) error { c.Summary = true; return nil }); err != nil {
		t.Fatal(err)
	}
	v := reviewView(t, e, j)
	if v.Summary != "" || len(v.Attention) != 0 {
		t.Fatal(v)
	}
	var received []delivery.Notice
	route := installReviewTransport(t, &received, func(delivery.Notice) int { return http.StatusRequestEntityTooLarge })
	now := time.Now().Unix()
	n, ok := e.take(t.Context(), route.ID, now, nil)
	if !ok {
		t.Fatal("缺少状态通知")
	}
	if err := e.sendNotice(t.Context(), route, n, now); err != nil {
		t.Fatal(err)
	}
	if len(received) != 1 {
		t.Fatalf("仅状态不应回退拉取正文，共发送 %d 次", len(received))
	}
	got := received[0]
	if got.Source != "" || got.UpdatedAt != "" || len(got.Attention) != 0 || got.Fetch || got.Summary != "" || got.Thread != "" {
		t.Fatal(got)
	}
	state, err := e.Status()
	if err != nil || state.Hints[j.Key].Notification != "blocked" || reviewView(t, e, j).Notification != "blocked" {
		t.Fatal(state.Hints, err)
	}
}

// TestLegacyAndCleanedResults 检查缺少新字段的旧记录以及正文到期后的查询。
func TestLegacyAndCleanedResults(t *testing.T) {
	e, _ := testEngine(t)
	j := questionJob(t, e)
	if err := e.DB.Update(func(tx *store.Tx) error {
		j.Source, j.State, j.ResultRun, j.Summary = "", "completed", "actual", "旧版结果"
		tx.Put("operations", j.Key, j)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if v := reviewView(t, e, j); v.Source != "unknown" || v.Summary != "旧版结果" {
		t.Fatal(v)
	}
	if err := e.Clean(time.Now().Add(8*24*time.Hour), false); err != nil {
		t.Fatal(err)
	}
	if v := reviewView(t, e, j); len(v.Attention) != 0 || v.Summary != "" || !v.Following {
		t.Fatal(v)
	}
}

// TestPolicyChangedDuringDelivery 验证在途请求遇到 413 时不能绕过最新投递策略。
func TestPolicyChangedDuringDelivery(t *testing.T) {
	for _, change := range []string{"status", "quiet", "route", "query"} {
		t.Run(change, func(t *testing.T) {
			e, _ := testEngine(t)
			j := questionJob(t, e)
			now := time.Now().Unix()
			saveResult(t, e, j.Key, t3.Result{State: "completed", ResultRun: "actual", Text: "原文"}, now)
			var got []delivery.Notice
			route := installReviewTransport(t, &got, func(delivery.Notice) int {
				if err := e.Configure(func(c *Config) error {
					switch change {
					case "status":
						c.Summary = false
					case "quiet":
						c.Quiet = true
					case "route":
						c.Route = "other"
					case "query":
						c.QueryOnly = true
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				return http.StatusRequestEntityTooLarge
			})
			n, ok := e.take(t.Context(), route.ID, now, nil)
			if !ok {
				t.Fatal("缺少通知")
			}
			if err := e.sendNotice(t.Context(), route, n, now); err != nil || len(got) != 1 || got[0].Fetch {
				t.Fatal(err, got)
			}
			if change == "route" {
				return
			}
			if err := e.Configure(func(c *Config) error { c.QueryOnly, c.Quiet = false, false; return nil }); err != nil {
				t.Fatal(err)
			}
			resumed, ok := e.take(t.Context(), route.ID, now+1800, nil)
			if !ok || resumed.Notice.ID != n.Notice.ID || resumed.Notice.HasContent() != (change != "status") {
				t.Fatal(resumed)
			}
		})
	}
}

// TestRecheckBeforeFirstNotice 验证提醒尚未被领取时再核对失败，仍有一次通知机会。
func TestRecheckBeforeFirstNotice(t *testing.T) {
	e, _ := testEngine(t)
	j := questionJob(t, e)
	checkReviewRun(t, e, j, t3.Result{}, t3.ErrTaken)
	if err := e.Recheck(j.Key); err != nil {
		t.Fatal(err)
	}
	checkReviewRun(t, e, j, t3.Result{}, t3.ErrTaken)
	if n, ok := e.take(t.Context(), "test", time.Now().Unix(), nil); !ok || n.Notice.Kind != "review" {
		t.Fatal(n)
	}
}

// TestRecheckAfterClaim 确认已领取但还未请求 HTTP 的核对提醒能在回查失败后恢复。
func TestRecheckAfterClaim(t *testing.T) {
	e, _ := testEngine(t)
	j := questionJob(t, e)
	checkReviewRun(t, e, j, t3.Result{}, t3.ErrTaken)
	now := time.Now().Unix()
	var received []delivery.Notice
	route := installReviewTransport(t, &received, func(delivery.Notice) int { return http.StatusNoContent })
	n, ok := e.take(t.Context(), route.ID, now, nil)
	if !ok {
		t.Fatal("缺少核对提醒")
	}
	if err := e.Recheck(j.Key); err != nil {
		t.Fatal(err)
	}
	if err := e.sendNotice(t.Context(), route, n, now); err != nil || len(received) != 0 {
		t.Fatal(err, received)
	}
	checkReviewRun(t, e, j, t3.Result{}, t3.ErrTaken)
	if again, ok := e.take(t.Context(), route.ID, now+60, nil); !ok || again.Notice.ID != n.Notice.ID {
		t.Fatal(again)
	}
}

// TestBlockedReviewRecheck 明确拒收后再回查失败，用户仍可手动补发原提醒。
func TestBlockedReviewRecheck(t *testing.T) {
	e, _ := testEngine(t)
	j := questionJob(t, e)
	checkReviewRun(t, e, j, t3.Result{}, t3.ErrTaken)
	now := time.Now().Unix()
	var got []delivery.Notice
	route := installReviewTransport(t, &got, func(delivery.Notice) int { return http.StatusRequestEntityTooLarge })
	n, ok := e.take(t.Context(), route.ID, now, nil)
	if !ok {
		t.Fatal("缺少提醒")
	}
	if err := e.sendNotice(t.Context(), route, n, now); err != nil || reviewView(t, e, j).Notification != "blocked" {
		t.Fatal(err, got)
	}
	if err := e.Recheck(j.Key); err != nil {
		t.Fatal(err)
	}
	checkReviewRun(t, e, j, t3.Result{}, t3.ErrTaken)
	if err := e.Replay(n.Notice.ID); err != nil {
		t.Fatal(err)
	}
	if again, ok := e.take(t.Context(), route.ID, now, nil); !ok || again.Notice.ID != n.Notice.ID {
		t.Fatal(again)
	}
}
