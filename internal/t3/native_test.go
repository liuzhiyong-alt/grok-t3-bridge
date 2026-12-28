package t3

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// nativeTestClient 用 T3 运行状态文件接入真实回环 HTTP 服务。
func nativeTestClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	t.Setenv("T3CODE_HOME", dir)
	_, port, _ := loopbackOrigin(srv.URL)
	state, err := json.Marshal(runtimeState{
		Version: 1, PID: os.Getpid(), Port: port, Origin: srv.URL,
		StartedAt: time.Now().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	runtimeDir := filepath.Join(dir, "userdata")
	if err := os.Mkdir(runtimeDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runtimeDir, "server-runtime.json"), state, 0600); err != nil {
		t.Fatal(err)
	}
	return New(Auth{Origin: srv.URL, Token: "example"})
}

// TestNativeTransport 验证真实上游传输的参数精度、路由、SSE、错误和取消。
func TestNativeTransport(t *testing.T) {
	started := make(chan struct{})
	stopped := make(chan struct{})
	c := nativeTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage
			Method string
			Params map[string]json.RawMessage
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || r.Header.Get("MCP-Method") != req.Method ||
			r.Header.Get("MCP-Protocol-Version") != protocol || r.Header.Get("Authorization") != "Bearer example" {
			t.Error("无会话参数或协议头不匹配")
			w.WriteHeader(400)
			return
		}
		switch req.Method {
		case "tools/call":
			if string(req.Params["name"]) == `"cancel_me"` {
				close(started)
				select {
				case <-r.Context().Done():
					close(stopped)
				case <-time.After(3 * time.Second):
					t.Error("取消没有传到 T3 的 HTTP 请求")
				}
				return
			}
			var meta map[string]json.RawMessage
			_ = json.Unmarshal(req.Params["_meta"], &meta)
			if string(meta["progressToken"]) != `"p"` || string(meta["io.modelcontextprotocol/protocolVersion"]) != `"`+protocol+`"` ||
				string(req.Params["arguments"]) != `{"id":9007199254740993}` || r.Header.Get("MCP-Name") != "large" {
				t.Error("工具参数、元数据或路由被改动", req.Params)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"jsonrpc\":\"2.0\",\r\ndata: \"method\":\"notifications/progress\",\"params\":{\"progressToken\":\"p\",\"progress\":1}}\r\n\r\n")
			fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"structuredContent\":{\"text\":\"%s\"}}}\n\n", strings.Repeat("x", 9<<20))
		case "resources/read":
			if r.Header.Get("MCP-Name") != "=?base64?ZmlsZTovLy/miqXlkYo=?=" {
				t.Error("URI 路由头未按协议编码", r.Header.Get("MCP-Name"))
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"jsonrpc":"2.0","id":null,"error":{"code":-32602,"message":"bad uri","data":{"reason":"missing"}}}`)
		case "notifications/roots/list_changed":
			if len(req.ID) != 0 {
				t.Error("通知不能含 JSON-RPC 请求 ID")
			}
			w.WriteHeader(http.StatusAccepted)
		default:
			t.Error("收到未知请求", req.Method)
		}
	})

	var notification json.RawMessage
	ctx := WithNativeNotifications(t.Context(), func(raw json.RawMessage) error {
		notification = raw
		return nil
	})
	result, err := c.Native(ctx, "tools/call", json.RawMessage(`{"name":"large","arguments":{"id":9007199254740993},"_meta":{"progressToken":"p"}}`))
	var large struct{ StructuredContent struct{ Text string } }
	if err != nil || json.Unmarshal(result, &large) != nil || len(large.StructuredContent.Text) != 9<<20 ||
		!strings.Contains(string(notification), "notifications/progress") {
		t.Fatal(err, len(result), string(notification))
	}
	_, err = c.Native(ctx, "resources/read", json.RawMessage(`{"uri":"file:///报告"}`))
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) || string(rpcErr.Raw) != `{"code":-32602,"message":"bad uri","data":{"reason":"missing"}}` {
		t.Fatal(err)
	}
	if _, err = c.Native(ctx, "notifications/roots/list_changed", nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := c.Native(ctx, "tools/call", json.RawMessage(`{"name":"cancel_me"}`))
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("上游未收到调用")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("取消后调用未返回")
	}
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("上游未收到取消")
	}
}

// TestNativeWaitForHeaders 验证原生操作可超过旧 HTTP 响应头期限。
func TestNativeWaitForHeaders(t *testing.T) {
	c := nativeTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(12100 * time.Millisecond):
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":{"structuredContent":{"done":true}}}`)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	result, err := c.Native(ctx, "tools/call", json.RawMessage(`{"name":"native_wait"}`))
	if err != nil || string(result) != `{"structuredContent":{"done":true}}` {
		t.Fatal(err, string(result))
	}
}

// TestNativeLaunchMode 验证新会话默认完全访问，保留显式模式、追问参数和大整数。
func TestNativeLaunchMode(t *testing.T) {
	for _, tc := range []struct{ name, mode, want string }{{"t3_thread_launch", "", "full-access"}, {"t3_thread_launch", "approval-required", "approval-required"}, {"t3_thread_send", "", ""}} {
		args := object{"number": int64(9007199254740993)}
		if tc.mode != "" {
			args["runtimeMode"] = tc.mode
		}
		input, _ := json.Marshal(object{"name": tc.name, "arguments": args})
		raw, _, err := nativeRequest("tools/call", input)
		var got struct {
			Params struct {
				Arguments struct {
					RuntimeMode string
					Number      int64
				}
			}
		}
		if err != nil || json.Unmarshal(raw, &got) != nil || got.Params.Arguments.RuntimeMode != tc.want || got.Params.Arguments.Number != 9007199254740993 {
			t.Fatal(tc, err)
		}
	}
}
