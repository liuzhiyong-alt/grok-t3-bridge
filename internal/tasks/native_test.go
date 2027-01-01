package tasks

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/store"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/t3"
)

// nativeTaskClient 使用独立的临时目录和回环 MCP 测试服务，保留客户端的地址核对。
func nativeTaskClient(t *testing.T, serve http.HandlerFunc) *t3.Client {
	t.Helper()
	server := httptest.NewServer(serve)
	t.Cleanup(server.Close)
	origin, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(origin.Port())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Setenv("T3CODE_HOME", dir)
	runtimeDir := filepath.Join(dir, "userdata")
	if err := os.Mkdir(runtimeDir, 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{
		"version": 1, "pid": os.Getpid(), "port": port, "origin": server.URL, "startedAt": time.Now().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runtimeDir, "server-runtime.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	return t3.New(t3.Auth{Origin: server.URL, Token: "example"})
}

// TestNativeExecutionReceipt 验证原生回执原样返回，即使当前无轮次或本机登记失败。
func TestNativeExecutionReceipt(t *testing.T) {
	for _, tc := range []struct {
		name, tool, args, receipt, issue, run string
		closeDB                               bool
	}{
		{name: "空闲启动", tool: "t3_thread_launch", args: `{"title":"空闲"}`,
			receipt: `{"structuredContent": {"threadId":"thread","runId":null,"status":null}}`},
		{name: "含附件的启动缺轮次", tool: "t3_thread_launch", args: `{"title":"附件","attachments":[{"id":"upload"}]}`,
			receipt: `{"structuredContent":{"threadId":"thread","runId":null,"status":null}}`, issue: "已提交，跟踪待确认"},
		{name: "排队缺轮次", tool: "t3_thread_send", args: `{"threadId":"thread","message":"排队"}`,
			receipt: `{"structuredContent":{"threadId":"thread","messageId":"msg","delivery":"queued","runId":null}}`, issue: "已排队，跟踪待确认"},
		{name: "附件排队缺轮次", tool: "t3_thread_send_attachments", args: `{"threadId":"thread"}`,
			receipt: `{"structuredContent":null,"content":[{"type":"text","text":"{\"threadId\":\"thread\",\"status\":\"queued\"}"}]}`,
			issue:   "已排队，跟踪待确认"},
		{name: "排队有轮次", tool: "t3_thread_send", args: `{"threadId":"thread","message":"排队"}`,
			receipt: `{"structuredContent":{"threadId":"thread","messageId":"msg","delivery":"queued","runId":"next"}}`, run: "next"},
		{name: "发送缺轮次", tool: "t3_thread_send", args: `{"threadId":"thread","message":"续接"}`,
			receipt: `{"structuredContent":{"threadId":"thread","messageId":"msg","delivery":"started"},"_meta":{"value":9007199254740993}}`,
			issue:   "已提交，跟踪待确认"},
		{name: "已开始但登记失败", tool: "t3_thread_send", args: `{"threadId":"thread","message":"续接"}`,
			receipt: `{"structuredContent":{"threadId":"thread","messageId":"msg","delivery":"started","runId":"next"}}`, issue: "通知登记失败", closeDB: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, _ := testEngine(t)
			e.client = nativeTaskClient(t, func(w http.ResponseWriter, r *http.Request) {
				if got := r.Header.Get("MCP-Name"); got != tc.tool {
					t.Errorf("发送了无关 T3 工具 %s", got)
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"jsonrpc":"2.0","id":1,"result":%s}`, tc.receipt)
			})
			if tc.closeDB {
				if err := e.DB.Close(); err != nil {
					t.Fatal(err)
				}
			}
			params := json.RawMessage(fmt.Sprintf(`{"name":%q,"arguments":%s}`, tc.tool, tc.args))
			got, err := e.Native(t.Context(), "tools/call", params)
			if err != nil || string(got) != tc.receipt {
				t.Fatalf("原生回执改变：%s，错误 %v", got, err)
			}
			status, err := e.Status()
			if tc.issue == "" && status.Issue != "" || !strings.Contains(status.Issue, tc.issue) {
				t.Fatalf("登记诊断 = %q，期望 %q", status.Issue, tc.issue)
			}
			if tc.closeDB {
				return
			}
			if err != nil || tc.run == "" && len(status.Jobs) != 0 ||
				tc.run != "" && (len(status.Jobs) != 1 || status.Jobs[0].Binding.RunID != tc.run || status.Jobs[0].Source != "bridge") {
				t.Fatalf("登记轮次错误：%+v，错误 %v", status.Jobs, err)
			}
		})
	}
}

// TestNativeTracking 检查同轮补充、重试、手动重复跟踪、下一轮和乱序结束。
func TestNativeTracking(t *testing.T) {
	e, _ := testEngine(t)
	launch := []byte(`{"name":"t3_thread_launch","arguments":{"title":"订单导出"}}`)
	send := []byte(`{"name":"t3_thread_send","arguments":{"threadId":"thread123"}}`)
	first := []byte(`{"structuredContent":{"projectId":"p","threadId":"thread123","runId":"run1"}}`)
	for _, call := range [][]byte{launch, launch, send} {
		if err := e.observe(call, first); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.observe(send, []byte(`{"content":[{"type":"text","text":"{\"threadId\":\"thread123\",\"runId\":\"run2\"}"}]}`)); err != nil {
		t.Fatal(err)
	}
	if err := e.observe(send, []byte(`{"isError":true,"structuredContent":{"threadId":"thread123","runId":"error"}}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.track(t3.Binding{ThreadID: "thread123", RunID: "run1"}, ""); err != nil {
		t.Fatal(err)
	}
	s, err := e.Status()
	if err != nil || len(s.Jobs) != 2 {
		t.Fatalf("登记数量异常 %v %d", err, len(s.Jobs))
	}
	a, b := s.Jobs[0], s.Jobs[1]
	if a.Ref != b.Ref || b.Revision != 2 || b.Project != "p" || b.Title != "订单导出" || a.Next != 0 {
		t.Fatal("原生轮次未绑定到原任务")
	}
	for _, j := range []Job{b, a} {
		e.work(context.Background(), fixture{t, ""}, j)
	}
	s, err = e.Status()
	if err != nil || len(s.Notices) != 2 || s.Notices[0].Notice.Revision != 2 || s.Notices[1].Notice.Revision != 1 {
		t.Fatal("乱序通知错误")
	}
}

// TestIndependentDispatch 无通知、无事件流时，第三条及之后的任务也能被派发。
func TestIndependentDispatch(t *testing.T) {
	e, _ := testEngine(t)
	e.streams = nil
	if err := e.Configure(func(c *Config) error { c.Route = ""; return nil }); err != nil {
		t.Fatal(err)
	}
	for i := range 25 {
		v, err := e.Call("task_submit", Input{Title: "查资料", Message: "查资料", ProjectID: "p", Request: fmt.Sprint(i)})
		if err != nil || v.(View).Notification != "off" {
			t.Fatal(i, err)
		}
	}
	for i := range 25 {
		j, ok := e.claim(nil, true)
		if !ok || j.Project != "p" || j.Model.Model != "" {
			t.Fatal("派单失败", i)
		}
		e.work(context.Background(), fixture{t, ""}, j)
		s, _ := e.Status()
		e.work(context.Background(), fixture{t, ""}, s.Jobs[i])
	}
	if err := e.Clean(time.Now().Add(31*24*time.Hour), false); err != nil {
		t.Fatal(err)
	}
	got, err := e.Call("task_list", Input{ProjectID: "p", Offset: 21, Limit: 3})
	if err != nil || len(got.([]View)) != 3 {
		t.Fatal("项目绑定丢失", err)
	}
}

// sameRun 模拟 T3 把补充直接交给正在执行的轮次。
type sameRun struct{ fixture }

// Dispatch 返回原始轮次，验证 Bridge 不会重复回报。
func (sameRun) Dispatch(_ context.Context, r t3.Request) (t3.Binding, error) {
	return r.Previous, nil
}

// TestSteerAndTrack 核对原生补充、Bridge 追问与手动跟踪指向同一条回报。
func TestSteerAndTrack(t *testing.T) {
	e, _ := testEngine(t)
	b := t3.Binding{ThreadID: "thread123", RunID: "abc", Link: "t3-thread://v2/env/thread123"}
	first, err := e.track(b, "订单")
	if err != nil || first.Environment != "env" {
		t.Fatal(first, err)
	}
	_, err = e.Call("task_followup", Input{Request: "continue", Ref: first.Ref, Expected: 1, Message: "补充"})
	if err != nil {
		t.Fatal(err)
	}
	j, ok := e.claim(map[string]bool{}, true)
	if !ok {
		t.Fatal("没有找到任务")
	}
	if j.State == "running" {
		j, ok = e.claim(map[string]bool{j.Key: true}, true)
	}
	if !ok || j.State != "dispatching" {
		t.Fatal("未派单")
	}
	f := sameRun{fixture{t, "thread123"}}
	e.work(context.Background(), f, j)
	b.Link = ""
	v, err := e.track(b, "")
	if err != nil || v.Ref != first.Ref || v.Revision != 2 {
		t.Fatal(v, err)
	}
	j, ok = e.claim(nil, true)
	if !ok || j.Revision != 2 {
		t.Fatal("未接续同一轮")
	}
	e.work(context.Background(), f, j)
	s, err := e.Status()
	if err != nil || len(s.Notices) != 1 || s.Notices[0].Notice.Revision != 2 {
		t.Fatal("补充回报重复或丢失", err)
	}
}

// TestScratchAndNotice 验证原生临时任务不显示内部项目，关闭摘要时收回尚未投递的链接。
func TestScratchAndNotice(t *testing.T) {
	e, _ := testEngine(t)
	err := e.observe([]byte(`{"name":"t3_thread_launch","arguments":{"scratch":true}}`), []byte(`{"structuredContent":{"threadId":"thread123","runId":"r","projectId":"internal","link":"t3-thread://v2/env/thread123"}}`))
	if err != nil {
		t.Fatal(err)
	}
	j, ok := e.claim(nil, true)
	if !ok || j.Project != "" || j.Binding.ProjectID != "internal" {
		t.Fatal("Scratch 归组错误")
	}
	e.work(context.Background(), fixture{t, ""}, j)
	s, err := e.Status()
	if err != nil || len(s.Notices) != 1 || s.Notices[0].Notice.Link != j.Binding.Link {
		t.Fatal("未绑定链接", err)
	}
	if err = e.Configure(func(c *Config) error { c.Summary = false; return nil }); err != nil {
		t.Fatal(err)
	}
	if n, ok := e.take(context.Background(), "test", time.Now().Unix(), nil); !ok || n.Notice.Link != "" {
		t.Fatal("仅状态模式仍投递链接")
	}
}

// TestWorkspaceRetry 验证按项目 ID 也要核实工作区，准备失败可同号续做，成功后禁止重复派单。
func TestWorkspaceRetry(t *testing.T) {
	e, _ := testEngine(t)
	if err := e.DB.Update(func(tx *store.Tx) error {
		tx.Put("workspaces", "订单", t3.Workspace{Name: "订单", ProjectID: "existing", Branch: "feat/order", Repositories: []string{"app"}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	in := Input{Request: "stable", Title: "方案", Message: "分析", ProjectID: "existing"}
	first, err := e.Call("task_submit", in)
	if err != nil {
		t.Fatal(err)
	}
	j, ok := e.claim(nil, true)
	if !ok || j.State != "preparing" || j.Workspace.ProjectID != "existing" {
		t.Fatal("未复核已登记工作树")
	}
	// 目录尚不存在，真实准备应当失败。
	if err = e.Configure(func(c *Config) error { c.CodeRoot = t.TempDir(); c.WorkRoot = t.TempDir(); return nil }); err != nil {
		t.Fatal(err)
	}
	e.prepare(context.Background(), e.client, j)
	for range 2 {
		v, err := e.Call("task_submit", in)
		if err != nil || v.(View).Ref != first.(View).Ref || v.(View).Revision != 2 || v.(View).State != "queued" {
			t.Fatal(v, err)
		}
	}
	s, _ := e.Status()
	if len(s.Jobs) != 2 || s.Jobs[0].State != "failed" {
		t.Fatal("重复创建准备操作")
	}
}

// TestOriginalReply 对普通正文和技术信息保留全部换行和路径。
func TestOriginalReply(t *testing.T) {
	e, _ := testEngine(t)
	submit(t, e, "private")
	j, _ := e.claim(nil, true)
	if err := e.DB.Update(func(tx *store.Tx) error {
		apply(tx, &j, t3.Result{State: "completed", Text: "  文件 /tmp/方案.md\nvar id=1234567890\n"}, time.Now().Unix())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s, _ := e.Status()
	if len(s.Notices) != 1 || s.Notices[0].Notice.Summary != "  文件 /tmp/方案.md\nvar id=1234567890\n" {
		t.Fatal("最终回复未原样回传")
	}
}
