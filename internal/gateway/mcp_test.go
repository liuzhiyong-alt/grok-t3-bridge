package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type mcpMessage struct {
	ID     json.RawMessage
	Result json.RawMessage
	Error  json.RawMessage
	Method string
	Params json.RawMessage
}

// connectLocal 为测试创建独立的双向本机通道。
func connectLocal(ctx context.Context, h localHandler) func() (net.Conn, error) {
	return func() (net.Conn, error) {
		client, server := net.Pipe()
		go h.serve(ctx, server)
		return client, nil
	}
}

// openSession 用真实 stdio 编解码与本机消息处理运行一个连接器。
func openSession(t *testing.T, h localHandler, refresh time.Duration) (*json.Encoder, *json.Decoder, func()) {
	t.Helper()
	client, server := net.Pipe()
	_ = client.SetDeadline(time.Now().Add(12 * time.Second))
	result := make(chan error, 1)
	go func() {
		defer server.Close()
		result <- stdio(server, server, connectLocal(t.Context(), h), refresh)
	}()
	closeSession := func() {
		client.Close()
		select {
		case err := <-result:
			if err != nil && !errors.Is(err, io.ErrClosedPipe) {
				t.Error(err)
			}
		case <-time.After(time.Second):
			t.Error("连接器未关闭")
		}
	}
	t.Cleanup(closeSession)
	return json.NewEncoder(client), json.NewDecoder(client), func() { client.Close() }
}

// sendMCP 写入一条连接器可读的请求或通知。
func sendMCP(t *testing.T, enc *json.Encoder, raw string) {
	t.Helper()
	if err := enc.Encode(json.RawMessage(raw)); err != nil {
		t.Fatal(err)
	}
}

// receiveMCP 等待下一条回复或通知。
func receiveMCP(t *testing.T, dec *json.Decoder) mcpMessage {
	t.Helper()
	var msg mcpMessage
	if err := dec.Decode(&msg); err != nil {
		t.Fatal(err)
	}
	return msg
}

// expectMCP 核对 JSON 语义，保留数字字面量，避免精度损失漏检。
func expectMCP(t *testing.T, actual json.RawMessage, want string) {
	t.Helper()
	var a, b any
	adec := json.NewDecoder(bytes.NewReader(actual))
	bdec := json.NewDecoder(strings.NewReader(want))
	adec.UseNumber()
	bdec.UseNumber()
	if adec.Decode(&a) != nil || bdec.Decode(&b) != nil || !bytes.Equal(encode(a), encode(b)) {
		t.Fatalf("收到 %s，期望 %s", actual, want)
	}
}

// TestMCPUnavailable 验证打包探测的短输入和 T3 不可用时的 Bridge 工具发现。
func TestMCPUnavailable(t *testing.T) {
	var b bytes.Buffer
	err := stdio(strings.NewReader(`{"id":1,"method":"initialize"}
{"method":"notifications/initialized"}
{"id":2,"method":"tools/list"}
`), &b, func() (net.Conn, error) { return nil, errors.New("offline") }, 0)
	if err != nil || bytes.Count(b.Bytes(), []byte("\n")) != 2 {
		t.Fatal(err, b.String())
	}
	d := json.NewDecoder(&b)
	expectMCP(t, receiveMCP(t, d).ID, "1")
	msg := receiveMCP(t, d)
	var result struct {
		Tools []obj
		Meta  map[string]string `json:"_meta"`
	}
	if json.Unmarshal(msg.Result, &result) != nil || len(result.Tools) != len(tools()) || result.Meta["grok-t3-bridge/upstreamError"] == "" {
		t.Fatal(msg)
	}
}

// TestMCPNativeCatalog 通过两个入口验证完整分页、同名冲突和控制动作隔离。
func TestMCPNativeCatalog(t *testing.T) {
	var shown atomic.Int32
	h := localHandler{
		show: func() { shown.Add(1) },
		bridge: func(c Call) Reply {
			return Reply{Value: c.Name}
		},
		native: func(ctx context.Context, method string, params json.RawMessage) Reply {
			switch method {
			case "server/discover":
				return Reply{Result: json.RawMessage(`{"capabilities":{"tools":{},"resources":{"subscribe":true},"prompts":{},"completions":{}}}`)}
			case "tools/list":
				var p struct{ Cursor string }
				_ = json.Unmarshal(params, &p)
				switch p.Cursor {
				case "":
					return Reply{Result: json.RawMessage(`{"tools":[{"name":"show","inputSchema":{"type":"object"},"outputSchema":{"type":"object"},"annotations":{"readOnlyHint":true}}],"nextCursor":"later","_meta":{"page":1}}`)}
				case "later":
					return Reply{Result: json.RawMessage(`{"tools":[{"name":"bridge_ping"},{"name":"bridge_bridge_ping"}],"_meta":{"page":2}}`)}
				}
			case "tools/call":
				var p Call
				_ = json.Unmarshal(params, &p)
				if p.Name == "show" {
					if err := Notify(ctx, json.RawMessage(`{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":"p","progress":1}}`)); err != nil {
						t.Error(err)
					}
					return Reply{Result: json.RawMessage(`{"content":[{"type":"image","data":"AA==","mimeType":"image/png"}],"structuredContent":` + string(p.Arguments) + `,"isError":true,"_meta":{"kept":true}}`)}
				}
				return Reply{Result: encode(obj{"structuredContent": obj{"native": p.Name}})}
			case "resources/read":
				expectMCP(t, params, `{"uri":"file:///report"}`)
				return Reply{Result: json.RawMessage(`{"contents":[{"uri":"file:///report","text":"hello"}]}`)}
			case "prompts/get":
				return Reply{RPCError: json.RawMessage(`{"code":-32042,"message":"restricted","data":{"id":9007199254740993}}`)}
			}
			return Reply{RPCError: protocolError(-32601, "upstream only")}
		},
	}
	enc, dec, _ := openSession(t, h, 0)
	sendMCP(t, enc, `{"id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`)
	var init struct {
		ProtocolVersion string
		Capabilities    map[string]json.RawMessage
	}
	if msg := receiveMCP(t, dec); json.Unmarshal(msg.Result, &init) != nil || init.ProtocolVersion != "2025-11-25" {
		t.Fatal(msg)
	}
	expectMCP(t, init.Capabilities["tools"], `{"listChanged":true}`)
	expectMCP(t, init.Capabilities["resources"], `{"subscribe":true}`)

	sendMCP(t, enc, `{"id":2,"method":"tools/list"}`)
	expectMCP(t, receiveMCP(t, dec).Result, `{"tools":[{"name":"show","inputSchema":{"type":"object"},"outputSchema":{"type":"object"},"annotations":{"readOnlyHint":true}}],"nextCursor":"later","_meta":{"page":1}}`)
	sendMCP(t, enc, `{"id":3,"method":"tools/list","params":{"cursor":"later"}}`)
	var page struct{ Tools []struct{ Name string } }
	if msg := receiveMCP(t, dec); json.Unmarshal(msg.Result, &page) != nil || len(page.Tools) != len(tools())+2 {
		t.Fatal(msg)
	}
	names := make(map[string]bool)
	for _, tool := range page.Tools {
		if names[tool.Name] {
			t.Fatal("工具重复", tool.Name)
		}
		names[tool.Name] = true
	}
	if !names["bridge_bridge_bridge_ping"] {
		t.Fatal(names)
	}

	sendMCP(t, enc, `{"id":"a","method":"tools/call","params":{"name":"show","arguments":{"id":9007199254740993},"_meta":{"progressToken":"p"}}}`)
	if msg := receiveMCP(t, dec); msg.Method != "notifications/progress" {
		t.Fatal(msg)
	}
	msg := receiveMCP(t, dec)
	expectMCP(t, msg.ID, `"a"`)
	expectMCP(t, msg.Result, `{"content":[{"type":"image","data":"AA==","mimeType":"image/png"}],"structuredContent":{"id":9007199254740993},"isError":true,"_meta":{"kept":true}}`)
	if shown.Load() != 0 {
		t.Fatal("MCP show 触发本机唤起")
	}
	if res := exchange(t.Context(), connectLocal(t.Context(), h), Call{Name: "show"}, nil); res.Value != true || shown.Load() != 1 {
		t.Fatal("旧本机唤起失效", res)
	}

	sendMCP(t, enc, `{"id":4,"method":"tools/call","params":{"name":"bridge_ping"}}`)
	expectMCP(t, receiveMCP(t, dec).Result, `{"structuredContent":{"native":"bridge_ping"}}`)
	sendMCP(t, enc, `{"id":5,"method":"tools/call","params":{"name":"bridge_bridge_bridge_ping"}}`)
	expectMCP(t, receiveMCP(t, dec).Result, `{"content":[{"type":"text","text":"\"bridge_ping\""}],"isError":false}`)
	sendMCP(t, enc, `{"id":6,"method":"resources/read","params":{"uri":"file:///report"}}`)
	expectMCP(t, receiveMCP(t, dec).Result, `{"contents":[{"uri":"file:///report","text":"hello"}]}`)
	sendMCP(t, enc, `{"id":7,"method":"prompts/get","params":{"name":"p"}}`)
	expectMCP(t, receiveMCP(t, dec).Error, `{"code":-32042,"message":"restricted","data":{"id":9007199254740993}}`)
}

// TestMCPCancel 验证进行中的调用可以取消，退出时会结束剩余请求。
func TestMCPCancel(t *testing.T) {
	started := make(chan struct{}, 2)
	canceled := make(chan struct{}, 2)
	h := localHandler{native: func(ctx context.Context, _ string, _ json.RawMessage) Reply {
		started <- struct{}{}
		<-ctx.Done()
		canceled <- struct{}{}
		return Reply{Error: "canceled"}
	}}
	wait := func(ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(time.Second):
			t.Fatal("未收到开始或取消信号")
		}
	}
	enc, dec, closeInput := openSession(t, h, 0)
	sendMCP(t, enc, `{"id":"wait","method":"tools/call","params":{"name":"native_wait"}}`)
	wait(started)
	sendMCP(t, enc, `{"id":2,"method":"ping"}`)
	expectMCP(t, receiveMCP(t, dec).ID, "2")
	sendMCP(t, enc, `{"method":"notifications/cancelled","params":{"requestId":"w\u0061it"}}`)
	wait(canceled)
	sendMCP(t, enc, `{"id":3,"method":"ping"}`)
	expectMCP(t, receiveMCP(t, dec).ID, "3")
	sendMCP(t, enc, `{"id":4,"method":"tools/call","params":{"name":"native_wait"}}`)
	wait(started)
	closeInput()
	wait(canceled)
}

// TestMCPLongResult 验证原生方法能超过旧本机期限，并保留大输入和大结果。
func TestMCPLongResult(t *testing.T) {
	t.Parallel()
	payload := strings.Repeat("x", 384<<10)
	h := localHandler{native: func(ctx context.Context, _ string, raw json.RawMessage) Reply {
		var req struct {
			Arguments struct{ Value string }
		}
		if err := json.Unmarshal(raw, &req); err != nil || req.Arguments.Value != payload {
			t.Error("参数被截断", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(6100 * time.Millisecond):
		}
		return Reply{Result: encode(obj{"structuredContent": obj{"value": payload}})}
	}}
	enc, dec, _ := openSession(t, h, 0)
	sendMCP(t, enc, string(encode(obj{"id": 1, "method": "tools/call", "params": obj{"name": "native_large", "arguments": obj{"value": payload}}})))
	var result struct{ StructuredContent struct{ Value string } }
	if msg := receiveMCP(t, dec); json.Unmarshal(msg.Result, &result) != nil || result.StructuredContent.Value != payload {
		t.Fatal("结果被截断", string(msg.Error))
	}
}

// TestMCPToolsChanged 验证上游新增工具能触发通知，并在下次发现时可见。
func TestMCPToolsChanged(t *testing.T) {
	var changed atomic.Bool
	h := localHandler{native: func(_ context.Context, method string, _ json.RawMessage) Reply {
		if method == "tools/list" && changed.Load() {
			return Reply{Result: json.RawMessage(`{"tools":[{"name":"t3_new_tool","inputSchema":{"type":"object"}}]}`)}
		}
		return Reply{Result: json.RawMessage(`{"tools":[]}`)}
	}}
	enc, dec, _ := openSession(t, h, 10*time.Millisecond)
	sendMCP(t, enc, `{"method":"notifications/initialized"}`)
	sendMCP(t, enc, `{"id":1,"method":"tools/list"}`)
	expectMCP(t, receiveMCP(t, dec).ID, "1")
	changed.Store(true)
	if msg := receiveMCP(t, dec); msg.Method != "notifications/tools/list_changed" {
		t.Fatal(msg)
	}
	sendMCP(t, enc, `{"id":2,"method":"tools/list"}`)
	var result struct{ Tools []struct{ Name string } }
	if msg := receiveMCP(t, dec); json.Unmarshal(msg.Result, &result) != nil || len(result.Tools) != len(tools())+1 || result.Tools[0].Name != "t3_new_tool" {
		t.Fatal(msg)
	}
}
