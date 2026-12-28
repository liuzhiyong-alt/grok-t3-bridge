// Package gateway 将连接器的 MCP 消息经本机通道转给 Bridge 或 T3。
package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"time"
)

type obj = map[string]any

type Request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type session struct {
	enc     *json.Encoder
	writeMu sync.Mutex
	err     error

	connect func() (net.Conn, error)
	mu      sync.Mutex
	pending map[string]context.CancelFunc
	catalog *toolCatalog
	seen    string
}

// Stdio 按行收发 JSON-RPC。原生调用并行运行，标准输出只写协议消息。
func Stdio(in io.Reader, out io.Writer) error {
	return stdio(in, out, dial, 30*time.Second)
}

// stdio 按输入顺序处理握手和取消，其余请求独立等待上游响应。
func stdio(in io.Reader, out io.Writer, connect func() (net.Conn, error), refresh time.Duration) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &session{enc: json.NewEncoder(out), connect: connect, pending: make(map[string]context.CancelFunc)}
	var watch, pending sync.WaitGroup
	startWatch := sync.OnceFunc(func() {
		if refresh > 0 {
			watch.Go(func() { s.watchTools(ctx, refresh) })
		}
	})

	reader := bufio.NewReader(in)
	for {
		line, err := reader.ReadBytes('\n')
		var r Request
		if len(bytes.TrimSpace(line)) != 0 {
			switch {
			case !json.Valid(line):
				_ = s.write(reply(nil, Reply{}, -32700, "无效的 JSON"))
			case json.Unmarshal(line, &r) != nil || r.Method == "" || r.JSONRPC != "" && r.JSONRPC != "2.0":
				_ = s.write(reply(r.ID, Reply{}, -32600, "无效的 MCP 请求"))
			case r.Method == "initialize" || r.Method == "server/discover":
				if len(r.ID) != 0 {
					_ = s.write(reply(r.ID, s.initialize(ctx, r), 0, ""))
					if r.Method == "server/discover" {
						startWatch()
					}
				}
			case r.Method == "notifications/initialized":
				startWatch()
			case r.Method == "notifications/cancelled":
				s.cancel(r.Params)
			default:
				s.start(ctx, r, &pending)
			}
		}
		if err != nil {
			cancel()
			pending.Wait()
			watch.Wait()
			if s.err != nil {
				return s.err
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// start 注册请求 ID 后再启动调用，使紧接着到达的取消也能生效。
func (s *session) start(parent context.Context, r Request, pending *sync.WaitGroup) {
	if r.Method == "tools/list" || r.Method == "ping" {
		// 允许有独立期限的发现请求完成命令行探测，即使管道输入已关闭。
		parent = context.WithoutCancel(parent)
	}
	ctx, cancel := context.WithCancel(parent)
	key := requestKey(r.ID)
	if len(r.ID) != 0 {
		if key == "" {
			cancel()
			_ = s.write(reply(nil, Reply{}, -32600, "无效的 MCP 请求 ID"))
			return
		}
		s.mu.Lock()
		if s.pending[key] != nil {
			s.mu.Unlock()
			cancel()
			_ = s.write(reply(r.ID, Reply{}, -32600, "MCP 请求 ID 已在使用"))
			return
		}
		s.pending[key] = cancel
		s.mu.Unlock()
	}
	pending.Go(func() {
		defer cancel()
		res := s.respond(ctx, r)
		if len(r.ID) != 0 && ctx.Err() == nil {
			_ = s.write(reply(r.ID, res, 0, ""))
		}
		s.mu.Lock()
		delete(s.pending, key)
		s.mu.Unlock()
	})
}

// cancel 只取消指定的进行中请求，JSON-RPC 通知无需回包。
func (s *session) cancel(params json.RawMessage) {
	var p struct {
		RequestID json.RawMessage `json:"requestId"`
	}
	if json.Unmarshal(params, &p) == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		if request := s.pending[requestKey(p.RequestID)]; request != nil {
			request()
		}
	}
}

// requestKey 规范化字符串 ID，保留大整数 ID 的精度和类型。
func requestKey(id json.RawMessage) string {
	if len(id) == 0 {
		return ""
	}
	if id[0] == '"' {
		var value string
		if json.Unmarshal(id, &value) == nil {
			return "string:" + value
		}
	}
	if id[0] >= '0' && id[0] <= '9' || id[0] == '-' || bytes.Equal(id, []byte("null")) {
		return string(id)
	}
	return ""
}

// write 串行编码结果和通知，避免并发调用交错写入同一行。
func (s *session) write(msg any) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.err == nil {
		s.err = s.enc.Encode(msg)
	}
	return s.err
}

// reply 保留上游的 JSON-RPC 错误对象与原始结果，单独报告本机或传输错误。
func reply(id json.RawMessage, res Reply, code int, message string) obj {
	msg := obj{"jsonrpc": "2.0", "id": id}
	switch {
	case code != 0:
		msg["error"] = obj{"code": code, "message": message}
	case len(res.RPCError) != 0:
		msg["error"] = res.RPCError
	case res.Error != "":
		msg["error"] = obj{"code": -32000, "message": res.Error}
	default:
		msg["result"] = res.Result
	}
	return msg
}

// respond 把 Bridge 自有工具与其余 T3 方法分到独立的本机请求。
func (s *session) respond(ctx context.Context, r Request) Reply {
	if len(r.ID) == 0 && !strings.HasPrefix(r.Method, "notifications/") {
		return Reply{}
	}
	switch r.Method {
	case "ping":
		return Reply{Result: json.RawMessage("{}")}
	case "tools/list":
		return s.listTools(ctx, r.Params)
	case "tools/call":
		return s.callTool(ctx, r.Params)
	default:
		return s.native(ctx, r.Method, r.Params)
	}
}

// native 转发 T3 方法及其通知，短连接只绑定当前请求的生命周期。
func (s *session) native(ctx context.Context, method string, params json.RawMessage) Reply {
	return exchange(ctx, s.connect, localRequest{Method: method, Params: params}, func(raw json.RawMessage) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return s.write(raw)
	})
}

// Decode 严格拒绝 Bridge 自有工具的未知属性或非对象参数。
func Decode(raw json.RawMessage, v any) error {
	if !strings.HasPrefix(strings.TrimSpace(string(raw)), "{") {
		return errors.New("参数必须为对象")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(v)
}
