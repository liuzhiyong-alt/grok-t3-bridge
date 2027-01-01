package t3

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

// TestLookupBinding 用真实请求形态覆盖手动子会话、原生 send 和历史轮次。
func TestLookupBinding(t *testing.T) {
	ctx := context.Background()
	link := "[子会话](t3-thread://v2/remote/child)"
	c := turnsClient(t, func(name string, args object) object {
		if name != "t3_thread_read" || args["threadId"] != "child" || args["environmentId"] != "remote" {
			t.Errorf("核对请求不匹配：%s %#v", name, args)
		}
		return object{
			"thread": object{
				"threadId": "child", "projectId": "p", "parentThreadId": "parent", "readOnly": true,
				"branch": "main", "worktreePath": nil, "latestRunId": "r2", "providerInstanceId": "provider", "model": "current", "link": link,
			},
			"recentRuns": []object{
				{"runId": "r2", "providerInstanceId": "provider", "model": "current"},
				{"runId": "r1", "providerInstanceId": "provider", "model": "historical"},
			},
		}
	})
	b, err := c.LookupBinding(ctx, Binding{ThreadID: "child", EnvironmentID: "remote", Branch: "main"})
	if err != nil || b.RunID != "r2" || b.Link != link || b.ProjectID != "p" || b.ModelSelection.Model != "current" {
		t.Fatalf("最新轮绑定 = %+v，错误 = %v", b, err)
	}
	b, err = c.LookupBinding(ctx, Binding{ThreadID: "child", Link: link, RunID: "r1", MessageID: "sent"})
	if err != nil || b.RunID != "r1" || b.EnvironmentID != "remote" || b.ProjectID != "p" || b.ModelSelection.Model != "historical" || b.MessageID != "sent" {
		t.Fatalf("原生 send 回执绑定 = %+v，错误 = %v", b, err)
	}
	for _, b := range []Binding{
		{ThreadID: "child", Link: link, RunID: "another-run"},
		{ThreadID: "child", Link: link, ProjectID: "another-project"},
		{ThreadID: "child", Link: link, EnvironmentID: "other"},
		{ThreadID: "another-thread", Link: link},
		{ThreadID: "child", Link: link, RunID: "r1", ModelSelection: Model{InstanceID: "provider", Model: "current"}},
	} {
		if bound, err := c.LookupBinding(ctx, b); !errors.Is(err, ErrTaken) {
			t.Errorf("目标冲突时返回绑定 %+v，错误 %v", bound, err)
		}
	}
}

// TestBindingScope 检查原生链接的环境，以及同名会话在不同环境时的冲突。
func TestBindingScope(t *testing.T) {
	b, err := BindingScope(Binding{ThreadID: "thread%id", Link: "[会话](<t3-thread://v2/remote/thread%id>)"})
	if err != nil || b.EnvironmentID != "remote" {
		t.Fatalf("链接绑定 = %+v，错误 = %v", b, err)
	}
	_, err = BindingScope(Binding{ThreadID: "same", EnvironmentID: "local", Link: "t3-thread://v2/remote/same"})
	if !errors.Is(err, ErrTaken) {
		t.Fatalf("跨环境冲突错误 = %v", err)
	}
}

// TestRecoverInitialTurn 检查首次回执丢失可按请求号恢复，多轮会话则保持待核对。
func TestRecoverInitialTurn(t *testing.T) {
	for _, count := range []int{1, 2} {
		c := turnsClient(t, func(name string, args object) object {
			switch name {
			case "t3_thread_list":
				if args["clientRequestId"] != "original-request" || args["allProjects"] != true {
					t.Errorf("首轮恢复的请求号不匹配：%#v", args)
				}
				return object{"threads": []object{{"threadId": "thread", "projectId": "p", "link": "<t3-thread://v2/remote/thread>"}}}
			case "t3_thread_read":
				if args["threadId"] != "thread" || args["environmentId"] != "remote" {
					t.Errorf("首轮恢复的环境不匹配：%#v", args)
				}
				runs := []object{{"runId": "r1", "providerInstanceId": "provider", "model": "selected"}}
				if count == 2 {
					runs = append(runs, object{"runId": "r2"})
				}
				return object{
					"thread":     object{"threadId": "thread", "projectId": "p", "latestRunId": "r1", "runtimeMode": "full-access", "runCount": count},
					"recentRuns": runs,
				}
			default:
				t.Errorf("意外的恢复请求：%s", name)
				return nil
			}
		})
		b, err := c.Recover(context.Background(), "original-request")
		if count == 1 && (err != nil || b.RunID != "r1" || b.ProjectID != "p" || b.EnvironmentID != "remote" || b.ModelSelection.Model != "selected") ||
			count == 2 && !errors.Is(err, ErrTaken) {
			t.Errorf("轮次数 %d，绑定 %+v，错误 %v", count, b, err)
		}
	}
}

// TestNextBindingHistoryWindow 检查完整窗口按序恢复，缺口只使用最新轮并明确标记。
func TestNextBindingHistoryWindow(t *testing.T) {
	runs := make([]object, 0, 50)
	for i := 60; i >= 11; i-- {
		runs = append(runs, object{"runId": fmt.Sprintf("run-%d", i), "ordinal": i})
	}
	c := turnsClient(t, func(name string, args object) object {
		if name != "t3_thread_read" || args["runLimit"] != float64(50) || args["environmentId"] != "remote" {
			t.Errorf("意外的补查请求 %s %v", name, args)
		}
		return object{
			"thread":     object{"threadId": "thread", "projectId": "p", "latestRunId": "run-60", "branch": "current"},
			"recentRuns": runs,
		}
	})
	for _, tc := range []struct {
		name, start, anchor, want string
		gap                       bool
	}{
		{name: "窗口内按序恢复", start: "run-5", anchor: "run-11", want: "run-12"},
		{name: "已有开始轮但结果轮缺失", start: "run-11", anchor: "restarted-unavailable", want: "run-60", gap: true},
		{name: "窗口外只恢复最新轮", start: "run-5", anchor: "run-10", want: "run-60", gap: true},
		{name: "回退使用原始轮次", start: "run-58", want: "run-59"},
		{name: "无后续结果轮", start: "run-55", anchor: "run-60"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := Binding{ThreadID: "thread", ProjectID: "p", EnvironmentID: "remote", Branch: "old", RunID: tc.start}
			next, err := c.NextBinding(t.Context(), b, tc.anchor)
			if err != nil || next.RunID != tc.want || next.HistoryGap != tc.gap {
				t.Fatalf("后续轮次 = %+v，错误 %v", next, err)
			}
			if tc.want != "" && (next.ThreadID != b.ThreadID || next.ProjectID != b.ProjectID || next.EnvironmentID != b.EnvironmentID) {
				t.Fatalf("恢复目标改变：%+v", next)
			}
		})
	}
}
