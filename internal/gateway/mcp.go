// Package gateway 只暴露固定 MCP 工具。后台不可用时不尝试拉起或复制服务。
package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type obj = map[string]any
type Call struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}
type Reply struct {
	Value any
	Error string
}
type Request struct {
	ID     json.RawMessage
	Method string
	Params json.RawMessage
}

const max = 128 << 10

// Home 返回当前用户的私有存储目录。
func Home() string {
	h, err := os.UserHomeDir()
	if err != nil {
		panic(err)
	}
	return filepath.Join(h, "Library", "Application Support", "Grok T3 Bridge")
}

// socket 返回当前用户的短路径。
func socket() string { return filepath.Join(Home(), "bridge.sock") }

// Serve 仅在宿主已取得排他锁时清理旧套接字，文件权限由用户私有目录保护。
func Serve(ctx context.Context, handle func(Call) Reply) error {
	path := socket()
	if stat, e := os.Lstat(path); e == nil && stat.Mode()&os.ModeSocket != 0 {
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	l, e := net.Listen("unix", path)
	if e != nil {
		return e
	}
	if e = os.Chmod(path, 0600); e != nil {
		l.Close()
		return e
	}
	go func() {
		defer l.Close()
		stop := context.AfterFunc(ctx, func() { l.Close() })
		defer stop()
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(5 * time.Second))
				var c Call
				if json.NewDecoder(io.LimitReader(conn, max)).Decode(&c) == nil {
					json.NewEncoder(conn).Encode(handle(c))
				}
			}()
		}
	}()
	return nil
}

// Forward 适配器只发一个本机请求，不接触数据库、凭据和 T3。
func Forward(c Call) Reply {
	conn, err := net.DialTimeout("unix", socket(), time.Second)
	if err != nil {
		return Reply{Error: "Bridge 未运行，请打开应用"}
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(6 * time.Second))
	var result Reply
	if json.NewEncoder(conn).Encode(c) != nil || json.NewDecoder(io.LimitReader(conn, max*2)).Decode(&result) != nil {
		return Reply{Error: "回执未知，请用原 request_id 查询"}
	}
	return result
}

// tools 只描述已受后台授权逻辑保护的参数。
func tools() []obj {
	s := obj{"type": "string", "minLength": 1}
	i := obj{"type": "integer", "minimum": 1}
	tool := func(name, desc string, properties obj, req ...string) obj {
		schema := obj{"type": "object", "properties": properties, "additionalProperties": false}
		if len(req) > 0 {
			schema["required"] = req
		}
		return obj{"name": name, "description": desc, "inputSchema": schema}
	}
	target := obj{"type": "object", "properties": obj{"project_alias": s, "intent": s}, "additionalProperties": false}
	return []obj{
		tool("bridge_ping", "检查本机 Bridge，返回一次性校验码。", obj{}),
		tool("task_submit", "仅在用户要求时向 T3 新派一个独立任务，默认 Scratch。生成唯一 request_id，重试复用。收到回执即停止等待。", obj{"request_id": s, "title": s, "message": s, "target": target}, "request_id", "title", "message"),
		tool("task_list", "列出此 Bridge 登记的最近任务，用于消解指代。", obj{}),
		tool("task_get", "查询指定任务状态与允许展示的摘要。", obj{"task_ref": s, "revision": i}, "task_ref"),
		tool("task_followup", "只在唯一匹配时向原会话追问。使用查询到的当前版本，新请求号，冲突时请用户确认。", obj{"request_id": s, "task_ref": s, "message": s, "expected_revision": i}, "request_id", "task_ref", "message", "expected_revision"),
	}
}

// respond 处理旧版 stdio 协商和只读发现，调用失败以 MCP 工具错误返回。
func respond(r Request, forward func(Call) Reply) obj {
	msg := obj{"jsonrpc": "2.0", "id": r.ID}
	fail := func(code int) obj { msg["error"] = obj{"code": code, "message": "Invalid MCP request"}; return msg }
	if len(r.ID) == 0 {
		return nil
	}
	switch r.Method {
	case "initialize":
		var p struct{ ProtocolVersion string }
		json.Unmarshal(r.Params, &p)
		switch p.ProtocolVersion {
		case "2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25":
		default:
			p.ProtocolVersion = "2025-06-18"
		}
		msg["result"] = obj{"protocolVersion": p.ProtocolVersion, "serverInfo": obj{"name": "grok-t3-bridge", "version": "0.1.0"}, "capabilities": obj{"tools": obj{}}}
	case "ping":
		msg["result"] = obj{}
	case "tools/list":
		msg["result"] = obj{"tools": tools()}
	case "tools/call":
		var c Call
		if json.Unmarshal(r.Params, &c) != nil {
			return fail(-32602)
		}
		allowed := false
		for _, t := range tools() {
			if t["name"] == c.Name {
				allowed = true
			}
		}
		if !allowed {
			return fail(-32602)
		}
		if len(c.Arguments) == 0 {
			c.Arguments = json.RawMessage("{}")
		}
		res := forward(c)
		data, _ := json.Marshal(res.Value)
		if res.Error != "" {
			data = []byte(res.Error)
		}
		msg["result"] = obj{"content": []obj{{"type": "text", "text": string(data)}}, "isError": res.Error != ""}
	default:
		return fail(-32601)
	}
	return msg
}

// Stdio 按行收发 JSON-RPC，通知不回包，标准输出禁止写日志。
func Stdio(in io.Reader, out io.Writer) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(nil, max)
	enc := json.NewEncoder(out)
	for sc.Scan() {
		var r Request
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			r = Request{ID: json.RawMessage("null")}
		}
		if msg := respond(r, Forward); msg != nil {
			if err := enc.Encode(msg); err != nil {
				return err
			}
		}
	}
	return sc.Err()
}

// Decode 严格拒绝外部传递的未知属性或非对象。
func Decode(raw json.RawMessage, v any) error {
	if !strings.HasPrefix(strings.TrimSpace(string(raw)), "{") {
		return errors.New("参数必须为对象")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(v)
}
