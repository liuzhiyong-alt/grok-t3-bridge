package t3

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// turnsClient 将真实的 MCP 客户端接到测试服务，检查它实际发送的工具请求。
func turnsClient(t *testing.T, respond func(string, object) object) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var call struct {
			Method string
			Params struct {
				Name      string
				Arguments object
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&call); err != nil || call.Method != "tools/call" {
			t.Errorf("无效 MCP 请求：%v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		payload := respond(call.Params.Name, call.Params.Arguments)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(object{
			"jsonrpc": "2.0", "id": 1, "result": object{"structuredContent": payload},
		})
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	t.Setenv("T3CODE_HOME", dir)
	_, port, err := loopbackOrigin(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	runtime := runtimeState{Version: 1, PID: os.Getpid(), Port: port, Origin: srv.URL, StartedAt: time.Now().Format(time.RFC3339)}
	data, err := json.Marshal(runtime)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "userdata"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "userdata", "server-runtime.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	return New(Auth{Origin: srv.URL, Token: "example"})
}

// TestDispatchWorkspaceStrategies 检查无目录的项目 ID、普通目录、旧工作树和 Scratch 的原生请求。
func TestDispatchWorkspaceStrategies(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"-c", "user.name=Bridge Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-m", "initial"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("准备本地 Git 仓库：%v %s", err, out)
		}
	}
	model := Model{InstanceID: "provider", Model: "selected"}
	cases := []struct {
		name        string
		request     Request
		workspace   object
		listProject bool
		wantError   bool
	}{
		{name: "直接项目 ID", request: Request{Project: "p", Branch: "ignored"}, workspace: object{"type": "root"}},
		{name: "普通目录", request: Request{Project: "p", Root: root, Model: model, RuntimeMode: "approval-required"}, workspace: object{"type": "root"}, listProject: true},
		{name: "旧工作树", request: Request{Project: "p", Root: repo, Base: "main", Branch: "bridge/job"}, workspace: object{"type": "worktree", "branch": "bridge/job", "baseRef": "main", "startFromOrigin": false}, listProject: true},
		{name: "Scratch"},
		{name: "拒绝目录与项目不符", request: Request{Project: "another-project", Root: root}, listProject: true, wantError: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.request.Message = "仅分析 /tmp/测试.go，不改代码。\n保留本行\n"
			c := turnsClient(t, func(name string, args object) object {
				switch name {
				case "t3_project_list":
					if !tc.listProject {
						t.Error("未提供目录时不应查询项目列表")
					}
					return object{"projects": []object{{"id": "p", "workspaceRoot": tc.request.Root}}}
				case "t3_thread_launch":
					if args["message"] != tc.request.Message {
						t.Error("原始指令被修改")
					}
					if tc.wantError {
						t.Error("目录校验失败后不应启动")
					}
					if tc.workspace == nil {
						if args["scratch"] != true || args["projectId"] != nil || args["workspaceStrategy"] != nil {
							t.Errorf("Scratch 参数不匹配：%#v", args)
						}
					} else if args["projectId"] != tc.request.Project || !reflect.DeepEqual(args["workspaceStrategy"], tc.workspace) {
						t.Errorf("项目启动参数不匹配：%#v", args)
					}
					wantMode := tc.request.RuntimeMode
					if wantMode == "" {
						wantMode = "full-access"
					}
					if args["runtimeMode"] != wantMode {
						t.Errorf("执行模式不匹配：%#v", args)
					}
					want := model
					if tc.request.Model == (Model{}) {
						want = Model{InstanceID: "default-provider", Model: "default-model"}
						if _, exists := args["modelSelection"]; exists {
							t.Error("未指定模型时应省略 modelSelection")
						}
					} else if !reflect.DeepEqual(args["modelSelection"], object{"instanceId": model.InstanceID, "model": model.Model}) {
						t.Errorf("模型参数不匹配：%#v", args["modelSelection"])
					}
					receipt := object{"threadId": "thread", "runId": "run", "projectId": tc.request.Project, "modelSelection": want, "link": "[会话](t3-thread://v2/local/thread)"}
					if tc.request.Project != "" && tc.request.Base == "" {
						receipt["branch"] = "main"
					}
					return receipt
				default:
					t.Errorf("意外请求：%s", name)
					return nil
				}
			})
			b, err := c.Dispatch(context.Background(), tc.request)
			if tc.wantError {
				if !errors.Is(err, ErrTaken) {
					t.Fatalf("错误 = %v，期望 ErrTaken", err)
				}
				return
			}
			wantBranch := ""
			if tc.request.Base != "" {
				wantBranch = tc.request.Branch
			} else if tc.request.Project != "" {
				wantBranch = "main"
			}
			if err != nil || b.ThreadID != "thread" || b.RunID != "run" || b.Branch != wantBranch || b.EnvironmentID != "local" || b.ModelSelection == (Model{}) {
				t.Fatalf("派单绑定 = %+v，错误 = %v", b, err)
			}
		})
	}
}

// TestDispatchFollowup 检查在原环境续做，并拒绝过时或指向其他轮次的回执。
func TestDispatchFollowup(t *testing.T) {
	cases := []struct {
		name, current, active, status, delivery, sentRun, sentLink string
		reject                                                     bool
	}{
		{name: "运行中追加到原轮", current: "r1", active: "r1", status: "running", delivery: "steered", sentRun: "r1"},
		{name: "运行中排队并绑定新轮", current: "r1", active: "r1", status: "running", delivery: "queued", sentRun: "r2"},
		{name: "失败后开启下一轮", current: "r1", status: "failed", delivery: "started", sentRun: "r2"},
		{name: "拒绝人工新轮", current: "other-run", active: "other-run", reject: true},
		{name: "拒绝串轮追加回执", current: "r1", active: "r1", delivery: "steered", sentRun: "r2", reject: true},
		{name: "拒绝其他环境回执", current: "r1", delivery: "started", sentRun: "r2", sentLink: "<t3-thread://v2/other/thread>", reject: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			c := turnsClient(t, func(name string, args object) object {
				if args["environmentId"] != "remote" || args["threadId"] != "thread" {
					t.Errorf("跨环境参数不匹配：%#v", args)
				}
				switch name {
				case "t3_thread_read":
					reads++
					current, active := tc.current, tc.active
					if reads > 1 {
						current = tc.sentRun
					}
					return object{
						"thread":     object{"threadId": "thread", "projectId": "p", "model": "selected", "providerInstanceId": "provider", "runtimeMode": "full-access", "latestRunId": current, "activeRunId": active},
						"recentRuns": []object{{"runId": current, "model": "selected", "providerInstanceId": "provider", "status": tc.status}},
					}
				case "t3_thread_send":
					if tc.sentRun == "" || args["mode"] != "auto" || args["freshContext"] != nil || args["modelSelection"] != nil || args["runtimeMode"] != nil {
						t.Errorf("追加参数不匹配：%#v", args)
					}
					return object{"threadId": "thread", "runId": tc.sentRun, "messageId": "msg", "delivery": tc.delivery, "link": tc.sentLink}
				default:
					t.Errorf("意外请求：%s", name)
					return nil
				}
			})
			oldLink := "[原会话](t3-thread://v2/remote/thread)"
			b, err := c.Dispatch(context.Background(), Request{Previous: Binding{ThreadID: "thread", RunID: "r1", ProjectID: "p", Link: oldLink}})
			if tc.reject {
				if !errors.Is(err, ErrTaken) {
					t.Fatalf("错误 = %v，期望 ErrTaken", err)
				}
				return
			}
			want := Binding{ThreadID: "thread", RunID: tc.sentRun, ProjectID: "p", EnvironmentID: "remote", Link: oldLink, MessageID: "msg", ModelSelection: Model{InstanceID: "provider", Model: "selected"}}
			if err != nil || b != want {
				t.Fatalf("绑定 = %+v，错误 = %v，期望 %+v", b, err, want)
			}
		})
	}
}

// TestMissingDefaultModel 仅在 T3 明确没有默认模型时，复用旧设置和同一请求号。
func TestMissingDefaultModel(t *testing.T) {
	calls := 0
	c := turnsClient(t, func(name string, args object) object {
		calls++
		if name != "t3_thread_launch" || args["clientRequestId"] != "stable" || args["runtimeMode"] != "full-access" {
			t.Error("启动参数错误", args)
		}
		if args["modelSelection"] == nil {
			return object{"code": "invalid_request", "message": "Pass modelSelection: the project has no default model."}
		}
		return object{"threadId": "thread", "projectId": "p", "runId": "r", "modelSelection": args["modelSelection"]}
	})
	model := Model{InstanceID: "provider", Model: "saved"}
	b, err := c.Dispatch(t.Context(), Request{Key: "stable", Project: "p", FallbackModel: model})
	if err != nil || b.ModelSelection != model || calls != 2 {
		t.Fatal(b, err, calls)
	}
}
