package t3

import (
	"context"
	"errors"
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
				return object{"items": []object{{"itemId": "target", "runId": "answer", "sourceThreadId": "thread", "text": "result"}}}
			case args["beforePosition"] == float64(8):
				return object{"items": []object{{"itemId": "target", "type": "assistant_message", "runId": "answer", "sourceThreadId": "thread", "text": "exact ", "textTruncated": true, "nextTextOffset": 6}}}
			case args["view"] == "messages":
				return object{"items": []object{
					{"type": "assistant_message", "runId": "new-user-run", "sourceThreadId": "thread", "text": "wrong run"},
					{"type": "assistant_message", "runId": "answer", "sourceThreadId": "child", "text": "wrong thread"},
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
	if err != nil || got != (Result{State: "completed", Text: "exact result", ResultRun: "answer"}) {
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
		if run != "" && (err != nil || got != (Result{State: "completed", ResultRun: run})) ||
			run == "" && !errors.Is(err, ErrTaken) {
			t.Errorf("wait 回执来自 %q，得到 %+v，错误 %v", run, got, err)
		}
	}
}
