package t3

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

// TestResolveExactHistoricalRun 验证新手工轮次运行时仍读旧结果，分页也限定在原环境。
func TestResolveExactHistoricalRun(t *testing.T) {
	c := turnsClient(t, func(name string, args object) object {
		if args["environmentId"] != "remote" || args["threadId"] != "thread" {
			t.Errorf("结果查询未绑定原会话环境：%#v", args)
		}
		switch name {
		case "t3_thread_wait":
			if args["runId"] != "source" || args["untilDelegatedWorkSettled"] != true {
				t.Errorf("应按指定源轮次等待：%#v", args)
			}
			return object{"threadId": "thread", "runId": "source", "status": "completed", "resultRun": object{"runId": "answer", "status": "completed"}}
		case "t3_thread_read":
			switch {
			case args["itemId"] == "target":
				if args["textOffset"] != float64(6) {
					t.Errorf("分段位置不匹配：%#v", args)
				}
				return object{"items": []object{{"itemId": "target", "runId": "answer", "text": "result"}}}
			case args["beforePosition"] == float64(8):
				return object{"items": []object{{"itemId": "target", "type": "assistant_message", "runId": "answer", "text": "exact ", "textTruncated": true, "nextTextOffset": 6}}}
			case args["view"] == "messages":
				return object{"items": []object{
					{"type": "assistant_message", "runId": "new-user-run", "sourceThreadId": "thread", "text": "wrong run"},
					{"type": "assistant_message", "runId": "answer", "sourceThreadId": "child", "text": "wrong thread"},
					{"type": "assistant_message", "runId": "answer", "visibility": "inherited", "text": "wrong inherited message"},
				}, "earlierPosition": 8}
			default:
				return object{"thread": object{
					"threadId": "thread", "projectId": "p", "parentThreadId": "parent", "readOnly": true,
					"branch": "main", "worktreePath": nil, "latestRunId": "new-user-run", "activeRunId": "new-user-run", "pendingRequestCount": 1,
				}}
			}
		default:
			t.Errorf("意外请求：%s", name)
			return nil
		}
	})
	got, err := c.Resolve(context.Background(), Binding{ThreadID: "thread", RunID: "source", ProjectID: "p", Branch: "main", Link: "t3-thread://v2/remote/thread"})
	if err != nil || !reflect.DeepEqual(got, Result{State: "completed", Text: "exact result", ResultRun: "answer"}) {
		t.Fatalf("旧轮次结果 = %+v，错误 = %v", got, err)
	}
}

// TestResolveNativeCompletion 验证原生结构化完成可只回状态，并跟随 T3 的重启链，拒绝空轮次。
func TestResolveNativeCompletion(t *testing.T) {
	for _, run := range []string{"requested", "restarted", ""} {
		c := turnsClient(t, func(name string, args object) object {
			switch name {
			case "t3_thread_wait":
				if args["runId"] != "requested" {
					t.Error("未指定原轮次")
				}
				return object{"threadId": "thread", "runId": run, "status": "completed", "output": object{"ok": true}}
			case "t3_thread_read":
				return object{"thread": object{"threadId": "thread", "projectId": "p", "latestRunId": "newer"}, "items": []object{}}
			default:
				t.Errorf("意外请求：%s", name)
				return nil
			}
		})
		got, err := c.Resolve(context.Background(), Binding{ThreadID: "thread", RunID: "requested", ProjectID: "p"})
		if run != "" && (err != nil || !reflect.DeepEqual(got, Result{State: "completed", ResultRun: run})) ||
			run == "" && !errors.Is(err, ErrTaken) {
			t.Errorf("wait 回执来自 %q，得到 %+v，错误 %v", run, got, err)
		}
	}
}

// TestFollowOrder 验证乱序的历史轮次从委派最终结果之后恢复，模型变化不干扰续接。
func TestFollowOrder(t *testing.T) {
	c := turnsClient(t, func(name string, args object) object {
		if name != "t3_thread_read" || args["environmentId"] != "mac" {
			t.Fatal("不应发送新消息")
		}
		return object{"thread": object{"threadId": "th", "projectId": "p", "latestRunId": "last"}, "recentRuns": []object{
			{"runId": "last", "ordinal": 4}, {"runId": "third", "ordinal": 3}, {"runId": "final", "ordinal": 2}, {"runId": "start", "ordinal": 1},
		}}
	})
	b, err := c.NextBinding(context.Background(), Binding{ThreadID: "th", RunID: "start", EnvironmentID: "mac"}, "final")
	if err != nil || b.RunID != "third" || b.EnvironmentID != "mac" {
		t.Fatal(b, err)
	}
}

// TestQuestionID 获取原生卡片标识，避免把权限请求误报为可回答的问题。
func TestQuestionID(t *testing.T) {
	c := turnsClient(t, func(name string, args object) object {
		if name == "t3_thread_wait" {
			return object{"threadId": "th", "runId": "r", "status": "waiting"}
		}
		return object{"thread": object{"threadId": "th", "activeRunId": "r", "pendingQuestionRequestIds": []string{"card"}}}
	})
	r, err := c.Resolve(context.Background(), Binding{ThreadID: "th", RunID: "r"})
	if err != nil || r.State != "waiting" || !reflect.DeepEqual(r.Questions, []string{"card"}) {
		t.Fatal(r, err)
	}
}

// TestWaitingWithOnlyCount 复现实机仅提供计数的外部 MCP，普通问题可回答，审批保留原入口。
func TestWaitingWithOnlyCount(t *testing.T) {
	for _, ids := range [][]string{nil, {"one", "two"}} {
		c := turnsClient(t, func(name string, args object) object {
			if args["environmentId"] != "mac" || args["threadId"] != "owner" {
				t.Error("查询了错误会话")
			}
			switch name {
			case "t3_thread_wait":
				return object{"threadId": "owner", "runId": "r", "timedOut": true, "status": "running"}
			case "t3_pending_request":
				if args["action"] != "list" {
					t.Error("只能读问题标识")
				}
				return object{"requestIds": ids}
			default:
				return object{"thread": object{"threadId": "owner", "activeRunId": "r", "pendingRequestCount": 1}}
			}
		})
		r, err := c.Resolve(context.Background(), Binding{ThreadID: "owner", EnvironmentID: "mac", RunID: "r"})
		if err != nil || r.State != "waiting" || !reflect.DeepEqual(r.Questions, ids) {
			t.Fatal(r, err)
		}
	}
}
