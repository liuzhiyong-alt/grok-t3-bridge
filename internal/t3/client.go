// Package t3 只使用当前用户的本机 MCP 服务。发现和协议校验沿用 Kitchen Pass 的约束。
package t3

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/version"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"
)

type T3Options struct {
	Origin, HomeDir, RuntimePath string
	Port                         int
}

var ErrUnavailable = errors.New("请启动本机 T3 Code")

const protocol = "2026-07-28"
const maxResponseBytes = 8 << 20

type object = map[string]any
type Auth struct {
	Origin, Token, ID string
	Expires           int64
}
type Client struct {
	Auth
	http *http.Client
}
type Model struct {
	InstanceID string `json:"instanceId"`
	Model      string `json:"model"`
}

var Events = []string{"thread.run_settled", "thread.needs_input", "thread.input_resolved"}

// New 禁止系统代理和跨站跳转，每次发送凭据前重新核对本机地址。
func New(a Auth) *Client {
	return &Client{a, &http.Client{Transport: &http.Transport{ResponseHeaderTimeout: 12 * time.Second, IdleConnTimeout: 30 * time.Second}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// post 采用无会话的新版协议，方法和工具名同时写入路由头。
func (c *Client) post(ctx context.Context, method string, p object) (*http.Response, error) {
	state, err := discover(T3Options{})
	if err != nil {
		return nil, err
	}
	if state.Origin != c.Origin || c.Token == "" || c.Expires > 0 && time.Now().Unix() >= c.Expires {
		return nil, errors.New("T3 地址变化或授权过期，请重新授权")
	}
	p["_meta"] = object{"io.modelcontextprotocol/protocolVersion": protocol, "io.modelcontextprotocol/clientInfo": object{"name": "Grok T3 Bridge", "version": version.Current}, "io.modelcontextprotocol/clientCapabilities": object{"extensions": object{"io.modelcontextprotocol/events": object{}}}}
	data, err := json.Marshal(object{"jsonrpc": "2.0", "id": 1, "method": method, "params": p})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", c.Origin+"/mcp", bytes.NewReader(data))
	if err != nil {
		return nil, ErrUnavailable
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", protocol)
	req.Header.Set("MCP-Method", method)
	if n, ok := p["name"].(string); ok {
		req.Header.Set("MCP-Name", n)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, ErrUnavailable
	}
	if resp.StatusCode != 200 {
		resp.Body.Close()
		return nil, fmt.Errorf("T3 %s HTTP %d", method, resp.StatusCode)
	}
	return resp, nil
}

// call 仅解码当前请求的返回值，不记录服务器原文。
func (c *Client) call(ctx context.Context, method string, p object, out any) error {
	resp, err := c.post(ctx, method, p)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := readResponse(resp, 1)
	if err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}
	if json.Unmarshal(raw, out) != nil {
		return fmt.Errorf("%s 返回格式不兼容", method)
	}
	return nil
}

// rpcResponse 是 JSON-RPC 2.0 请求对应的返回信封。
type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   json.RawMessage `json:"error"`
}

// readResponse 接收 JSON 单包或标准 SSE 事件，并按 JSON-RPC 请求 ID 匹配响应。
func readResponse(resp *http.Response, id int) (json.RawMessage, error) {
	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	reader := io.LimitReader(resp.Body, maxResponseBytes+1)
	switch mediaType {
	case "application/json":
		data, err := io.ReadAll(reader)
		if err != nil {
			return nil, ErrUnavailable
		}
		if len(data) > maxResponseBytes {
			return nil, errors.New("MCP JSON 响应读取失败")
		}
		result, matched, err := decodeResponse(data, id)
		if err != nil {
			return nil, err
		}
		if !matched {
			return nil, errors.New("MCP 响应 ID 不匹配")
		}
		return result, nil
	case "text/event-stream":
		return readSSE(reader, id)
	default:
		return nil, errors.New("MCP 响应类型不是 JSON 或 SSE")
	}
}

// readSSE 合并同一事件多行 data，忽略心跳与其他请求的通知，仅返回匹配的响应。
func readSSE(reader io.Reader, id int) (json.RawMessage, error) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), maxResponseBytes)
	var lines []string
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if len(lines) == 0 {
				continue
			}
			data := []byte(strings.Join(lines, "\n"))
			lines = nil
			result, matched, err := decodeResponse(data, id)
			if err != nil || matched {
				return result, err
			}
			continue
		}
		if field, value, ok := strings.Cut(line, ":"); ok && field == "data" {
			lines = append(lines, strings.TrimPrefix(value, " "))
		}
	}
	if scanner.Err() != nil {
		return nil, ErrUnavailable
	}
	return nil, errors.New("MCP SSE 流未返回匹配响应")
}

// decodeResponse 检查信封版本和 ID，不转发远端原始错误内容。
func decodeResponse(data []byte, id int) (json.RawMessage, bool, error) {
	var response rpcResponse
	if json.Unmarshal(data, &response) != nil || response.JSONRPC != "2.0" {
		return nil, false, errors.New("MCP JSON-RPC 响应无效")
	}
	var responseID int
	if json.Unmarshal(response.ID, &responseID) != nil || responseID != id {
		return nil, false, nil
	}
	if len(response.Error) > 0 || len(response.Result) == 0 || bytes.Equal(response.Result, []byte("null")) {
		return nil, true, errors.New("MCP JSON-RPC 请求失败")
	}
	return response.Result, true, nil
}

// tool 只解析指定工具结果。服务端错误可能含本机路径、正文或凭证，只映射已知错误码。
func (c *Client) tool(ctx context.Context, name string, args map[string]any, out any) error {
	var result struct {
		IsError           bool
		StructuredContent json.RawMessage
		Content           []struct{ Type, Text string }
	}
	if err := c.call(ctx, "tools/call", map[string]any{"name": name, "arguments": args}, &result); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	raw := result.StructuredContent
	if len(raw) == 0 && len(result.Content) > 0 && result.Content[0].Type == "text" {
		raw = []byte(result.Content[0].Text)
	}
	var failure struct {
		Code  string
		Error struct{ Code string }
	}
	_ = json.Unmarshal(raw, &failure)
	if failure.Code == "" {
		failure.Code = failure.Error.Code
	}
	switch failure.Code {
	case "capability_denied":
		return fmt.Errorf("%s: T3 授权不足，请检查应用权限", name)
	case "runtime_mode_escalation_denied":
		return errors.New("目标会话权限超出当前 T3 授权，请检查绑定")
	case "thread_not_found", "invalid_request":
		return fmt.Errorf("%s: T3 目标失效或参数无效，请检查配置", name)
	}
	if result.IsError || failure.Code != "" {
		return fmt.Errorf("%s: T3 拒绝或未完成请求", name)
	}
	if len(raw) == 0 || string(raw) == "null" || json.Unmarshal(raw, out) != nil {
		return fmt.Errorf("%s: T3 工具响应格式无效", name)
	}
	return nil
}
