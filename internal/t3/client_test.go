package t3

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestDiscovery 通过本机回环服务验证新版发现元数据、路由头、事件流和跨轮结果。
func TestDiscovery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string
			Params struct {
				Name string
				Meta object `json:"_meta"`
			}
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || r.Header.Get("MCP-Method") != req.Method || req.Params.Meta["io.modelcontextprotocol/protocolVersion"] != protocol || r.Header.Get("MCP-Name") != req.Params.Name {
			t.Error("协议头不匹配")
			w.WriteHeader(400)
			return
		}
		var res any
		switch req.Method {
		case "server/discover":
			res = object{"_meta": object{"io.modelcontextprotocol/serverInfo": object{"name": "T3 Code"}}, "supportedVersions": []string{protocol}, "capabilities": object{"extensions": object{"io.modelcontextprotocol/events": object{}}}}
		case "tools/list", "events/list":
			names := Events
			if req.Method == "tools/list" {
				names = []string{"t3_thread_launch", "t3_thread_send", "t3_thread_read", "t3_thread_wait", "t3_thread_list", "orchestrator_capabilities"}
			}
			var entries []object
			for _, n := range names {
				entries = append(entries, object{"name": n})
			}
			res = object{strings.Split(req.Method, "/")[0]: entries}
		case "events/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			w.Write([]byte("data: {\"method\":\"notifications/events/active\",\"params\":{\"cursor\":\"1\"}}\n\n"))
			return
		case "tools/call":
			var payload object
			switch req.Params.Name {
			case "orchestrator_capabilities":
				payload = object{"providers": []object{{"providerInstanceId": "p", "models": []object{{"id": "m"}}}}}
			case "t3_thread_wait":
				payload = object{"threadId": "a", "runId": "r1", "status": "completed", "resultRun": object{"runId": "r2", "status": "completed"}}
			case "t3_thread_read":
				payload = object{"thread": object{"threadId": "a", "latestRunId": "r2", "runtimeMode": "approval-required"}, "items": []object{{"type": "assistant_message", "sourceThreadId": "a", "runId": "r2", "text": "ok"}, {"type": "assistant_message", "sourceThreadId": "b", "runId": "r2", "text": "bad"}}}
			}
			res = object{"structuredContent": payload}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(object{"jsonrpc": "2.0", "id": 1, "result": res})
	}))
	defer srv.Close()
	dir := t.TempDir()
	t.Setenv("T3CODE_HOME", dir)
	_, port, _ := loopbackOrigin(srv.URL)
	data, _ := json.Marshal(runtimeState{Version: 1, PID: os.Getpid(), Port: port, Origin: srv.URL, StartedAt: time.Now().Format(time.RFC3339)})
	if err := os.Mkdir(filepath.Join(dir, "userdata"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "userdata/server-runtime.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	c := New(Auth{Origin: srv.URL, Token: "example"})
	ctx := context.Background()
	if err := c.Probe(ctx); err != nil {
		t.Fatal(err)
	}
	// 模型能力改走原生接口，验证嵌套信息完整返回。
	raw, err := c.Native(ctx, "tools/call", json.RawMessage(`{"name":"orchestrator_capabilities","arguments":{}}`))
	if err != nil || !strings.Contains(string(raw), `"models":[{"id":"m"}]`) {
		t.Fatal(string(raw), err)
	}
	got := false
	c.Stream(ctx, Events[0], "", func(kind string, event Event) error { got = kind == "active" && event.Cursor == "1"; return nil })
	if !got {
		t.Fatal("未收到事件")
	}
	result, err := c.Resolve(ctx, Binding{ThreadID: "a", RunID: "r1"})
	if err != nil || result.ResultRun != "r2" || result.Text != "ok" {
		t.Fatal(err, result)
	}
}
