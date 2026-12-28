package t3

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/version"
)

// RPCError 保存 T3 原始的 JSON-RPC 错误对象，供连接器完整返回。
type RPCError struct {
	Raw json.RawMessage
}

// Error 为内部日志提供不含上游正文的错误消息。
func (e *RPCError) Error() string { return "T3 JSON-RPC 请求失败" }

type notificationKey struct{}

// WithNativeNotifications 将原生请求期间的上游通知交给当前连接器。
func WithNativeNotifications(ctx context.Context, notify func(json.RawMessage) error) context.Context {
	return context.WithValue(ctx, notificationKey{}, notify)
}

// Native 用 T3 的无会话协议调用任意 MCP 方法，保留完整的参数、结果和错误。
func (c *Client) Native(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
	data, name, err := nativeRequest(method, params)
	if err != nil {
		return nil, err
	}
	resp, err := c.send(ctx, c.nativeHTTP, method, name, data)
	if err != nil {
		if err == ErrUnavailable && method == "tools/call" {
			return nil, errors.New("T3 连接中断，结果未知。请用原 clientRequestId 按 T3 工具说明核对。")
		}
		return nil, err
	}
	defer resp.Body.Close()
	result, err := readNativeResponse(ctx, resp, method)
	if err != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var rpcErr *RPCError
	if err != nil && resp.StatusCode == http.StatusOK && method == "tools/call" && !errors.As(err, &rpcErr) {
		return nil, fmt.Errorf("T3 工具结果未知，请用原 clientRequestId 按 T3 工具说明核对：%w", err)
	}
	return result, err
}

// nativeRequest 只替换无会话传输使用的保留元数据，保留包括进度令牌在内的其余字段。
func nativeRequest(method string, raw json.RawMessage) ([]byte, string, error) {
	params := make(map[string]json.RawMessage)
	if len(raw) != 0 && (json.Unmarshal(raw, &params) != nil || params == nil) {
		return nil, "", errors.New("MCP 参数必须为对象")
	}
	meta := make(map[string]json.RawMessage)
	if raw := params["_meta"]; len(raw) > 0 && (json.Unmarshal(raw, &meta) != nil || meta == nil) {
		return nil, "", errors.New("MCP _meta 必须为对象")
	}
	meta["io.modelcontextprotocol/protocolVersion"], _ = json.Marshal(protocol)
	meta["io.modelcontextprotocol/clientInfo"], _ = json.Marshal(object{"name": "Grok T3 Bridge", "version": version.Current})
	meta["io.modelcontextprotocol/clientCapabilities"] = json.RawMessage(`{"extensions":{"io.modelcontextprotocol/events":{}}}`)
	params["_meta"], _ = json.Marshal(meta)

	key := "name"
	if method == "resources/read" {
		key = "uri"
	}
	var name string
	_ = json.Unmarshal(params[key], &name)
	// 仅对新会话补默认模式，避免改动追问、调用方显式模式或其他原生参数。
	if method == "tools/call" && name == "t3_thread_launch" {
		args := make(map[string]json.RawMessage)
		if raw := params["arguments"]; len(raw) == 0 || json.Unmarshal(raw, &args) == nil && args != nil {
			if _, ok := args["runtimeMode"]; !ok {
				args["runtimeMode"], _ = json.Marshal(DefaultRuntimeMode)
				params["arguments"], _ = json.Marshal(args)
			}
		}
	}
	msg := object{"jsonrpc": "2.0", "method": method, "params": params}
	if !strings.HasPrefix(method, "notifications/") {
		// 每个无会话 HTTP 请求有独立的响应流，ID 无需跨流共享。
		msg["id"] = 1
	}
	data, err := json.Marshal(msg)
	return data, routingHeader(name), err
}

// routingHeader 按 T3 的无会话协议编码 HTTP 不能原样传递的名称和 URI。
func routingHeader(name string) string {
	plain := strings.TrimSpace(name) == name && !(strings.HasPrefix(name, "=?base64?") && strings.HasSuffix(name, "?="))
	for _, r := range name {
		if r < 0x20 || r > 0x7e {
			plain = false
			break
		}
	}
	if plain {
		return name
	}
	return "=?base64?" + base64.StdEncoding.EncodeToString([]byte(name)) + "?="
}

// readNativeResponse 保留 HTTP 错误响应中有效的 JSON-RPC 错误。
func readNativeResponse(ctx context.Context, resp *http.Response, method string) (json.RawMessage, error) {
	if strings.HasPrefix(method, "notifications/") && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil, nil
	}
	media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if media == "application/json" {
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, err
		}
		result, matched, err := nativeResponse(ctx, data)
		var rpcErr *RPCError
		if errors.As(err, &rpcErr) || matched && resp.StatusCode == http.StatusOK {
			return result, err
		}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("T3 %s HTTP %d", method, resp.StatusCode)
	}
	if media == "text/event-stream" {
		return readNativeSSE(ctx, resp.Body, method == "events/stream")
	}
	return nil, errors.New("T3 MCP 未返回匹配的 JSON-RPC 响应")
}

// readNativeSSE 按 SSE 空行分隔消息，逐条转发通知，长流不累计历史事件。
func readNativeSSE(ctx context.Context, body io.Reader, eventStream bool) (json.RawMessage, error) {
	reader := bufio.NewReader(body)
	var data bytes.Buffer
	received := false
	for {
		line, err := reader.ReadString('\n')
		line = strings.TrimRight(line, "\r\n")
		if value, ok := strings.CutPrefix(line, "data:"); ok {
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimPrefix(value, " "))
		}
		if (line == "" || errors.Is(err, io.EOF)) && data.Len() > 0 {
			result, matched, decodeErr := nativeResponse(ctx, data.Bytes())
			if matched || decodeErr != nil {
				return result, decodeErr
			}
			received = true
			data.Reset()
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				// T3 的事件扩展通过通知传数据，正常结束时没有单独的结果。
				if eventStream && received {
					return json.RawMessage("{}"), nil
				}
				return nil, errors.New("T3 MCP 事件流已结束，未收到请求结果")
			}
			return nil, err
		}
	}
}

// nativeResponse 提取原始结果或错误，并分流同一 SSE 响应内的通知。
func nativeResponse(ctx context.Context, data []byte) (json.RawMessage, bool, error) {
	var response struct {
		rpcResponse
		Method string `json:"method"`
	}
	if json.Unmarshal(data, &response) != nil || response.JSONRPC != "2.0" {
		return nil, false, errors.New("T3 MCP JSON-RPC 响应无效")
	}
	if len(response.ID) == 0 && strings.HasPrefix(response.Method, "notifications/") {
		if notify, ok := ctx.Value(notificationKey{}).(func(json.RawMessage) error); ok {
			return nil, false, notify(bytes.Clone(data))
		}
		return nil, false, nil
	}
	if !bytes.Equal(response.ID, []byte("1")) {
		// 传输层失败可能在 T3 进入工具前生成，JSON-RPC 允许错误 ID 为 null。
		if !bytes.Equal(response.ID, []byte("null")) || len(response.Error) == 0 {
			return nil, false, nil
		}
	}
	if len(response.Error) != 0 {
		var problem struct {
			Code    *int
			Message *string
		}
		if json.Unmarshal(response.Error, &problem) == nil && problem.Code != nil && problem.Message != nil {
			return nil, true, &RPCError{Raw: response.Error}
		}
		return nil, true, errors.New("T3 MCP JSON-RPC 错误格式无效")
	}
	if len(response.Result) == 0 {
		return nil, true, errors.New("T3 MCP JSON-RPC 响应缺少结果")
	}
	return response.Result, true, nil
}
