package gateway

import (
	"context"
	"encoding/json"
	"time"
)

type toolPage struct {
	fields map[string]json.RawMessage
	tools  []json.RawMessage
}

type toolCatalog struct {
	pages       map[string]toolPage
	bridge      map[string]string
	fingerprint string
}

// listTools 刷新首页，并用同一份清单返回所有后续分页。
func (s *session) listTools(ctx context.Context, raw json.RawMessage) Reply {
	params, cursor, problem := listParams(raw)
	if problem != nil {
		return Reply{RPCError: problem}
	}
	s.mu.Lock()
	catalog := s.catalog
	s.mu.Unlock()
	if cursor == "" {
		var failure Reply
		catalog, failure = s.loadTools(ctx, params)
		if catalog == nil {
			return failure
		}
		if ctx.Err() == nil {
			s.mu.Lock()
			s.catalog, s.seen = catalog, catalog.fingerprint
			s.mu.Unlock()
		}
	}
	if catalog != nil {
		if page, ok := catalog.pages[cursor]; ok {
			return Reply{Result: encode(page.fields)}
		}
	}
	return Reply{RPCError: protocolError(-32602, "无效或过期的工具清单游标，请重新读取首页")}
}

// listParams 读取游标，其余参数直接带到每次上游发现请求。
func listParams(raw json.RawMessage) (map[string]json.RawMessage, string, json.RawMessage) {
	params := make(map[string]json.RawMessage)
	if len(raw) > 0 && (json.Unmarshal(raw, &params) != nil || params == nil) {
		return nil, "", protocolError(-32602, "工具清单参数必须为对象")
	}
	var cursor string
	if value := params["cursor"]; len(value) != 0 && (value[0] != '"' || json.Unmarshal(value, &cursor) != nil) {
		return nil, "", protocolError(-32602, "工具清单游标必须为字符串")
	}
	return params, cursor, nil
}

// loadTools 读取完整的上游分页后再合并，避免后续页上的同名工具被 Bridge 覆盖。
func (s *session) loadTools(ctx context.Context, params map[string]json.RawMessage) (*toolCatalog, Reply) {
	ctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()
	catalog := &toolCatalog{pages: make(map[string]toolPage), bridge: make(map[string]string)}
	names := make(map[string]bool)
	var nativeTools []json.RawMessage
	cursor := ""
	for {
		upstream := s.native(ctx, "tools/list", encode(params))
		if len(upstream.RPCError) > 0 || upstream.Error != "" && len(catalog.pages) > 0 {
			return nil, upstream
		}
		var page toolPage
		switch {
		case upstream.Error != "":
			// 无连接时仍让客户端发现 Bridge 工具，并告知原生工具暂不可用。
			page.fields = map[string]json.RawMessage{
				"_meta": encode(obj{"grok-t3-bridge/upstreamError": upstream.Error}),
			}
		case json.Unmarshal(upstream.Result, &page.fields) != nil || json.Unmarshal(page.fields["tools"], &page.tools) != nil:
			return nil, Reply{Error: "T3 返回了无效的工具清单"}
		}
		for _, raw := range page.tools {
			var tool struct{ Name string }
			if json.Unmarshal(raw, &tool) != nil || tool.Name == "" {
				return nil, Reply{Error: "T3 返回了没有名称的工具"}
			}
			names[tool.Name] = true
		}
		nativeTools = append(nativeTools, page.tools...)
		// 没有 nextCursor 或其值为 null 时，这是最后一页。
		if raw := page.fields["nextCursor"]; len(raw) == 0 || string(raw) == "null" {
			page.tools = appendBridgeTools(page.tools, names, catalog.bridge)
			page.fields["tools"] = encode(page.tools)
			catalog.pages[cursor] = page
			catalog.fingerprint = upstream.Error + string(encode(nativeTools))
			return catalog, Reply{}
		}
		var next string
		if json.Unmarshal(page.fields["nextCursor"], &next) != nil || next == "" || next == cursor || catalog.pages[next].fields != nil {
			return nil, Reply{Error: "T3 返回了无效或重复的工具清单游标"}
		}
		catalog.pages[cursor] = page
		// 用新对象更新游标，保留原始页请求的元数据。
		if params == nil {
			params = make(map[string]json.RawMessage)
		}
		params["cursor"] = encode(next)
		cursor = next
	}
}

// appendBridgeTools 保留 T3 原名，并为冲突的 Bridge 工具分配可调用的别名。
func appendBridgeTools(entries []json.RawMessage, names map[string]bool, routes map[string]string) []json.RawMessage {
	bridgeTools := tools()
	reserved := make(map[string]bool)
	for _, tool := range bridgeTools {
		reserved[tool["name"].(string)] = true
	}
	for _, tool := range bridgeTools {
		name := tool["name"].(string)
		alias := name
		if names[alias] {
			for names[alias] || reserved[alias] {
				alias = "bridge_" + alias
			}
		}
		names[alias] = true
		routes[alias] = name
		tool["name"] = alias
		entries = append(entries, encode(tool))
	}
	return entries
}

// callTool 使用发现时的 Bridge 工具路由，其他工具直接交给 T3 解析。
func (s *session) callTool(ctx context.Context, raw json.RawMessage) Reply {
	var c Call
	if json.Unmarshal(raw, &c) != nil || c.Name == "" {
		return Reply{RPCError: protocolError(-32602, "工具名称不能为空")}
	}
	s.mu.Lock()
	catalog := s.catalog
	s.mu.Unlock()
	if catalog == nil {
		for _, tool := range tools() {
			if c.Name == tool["name"] {
				discovered, failure := s.loadTools(ctx, nil)
				if discovered == nil {
					return failure
				}
				catalog = discovered
				break
			}
		}
	}
	if catalog != nil {
		if original, ok := catalog.bridge[c.Name]; ok {
			c.Name = original
			if len(c.Arguments) == 0 {
				c.Arguments = json.RawMessage("{}")
			}
			res := exchange(ctx, s.connect, localRequest{Bridge: &c}, nil)
			text := string(encode(res.Value))
			if res.Error != "" {
				text = res.Error
			}
			return Reply{Result: encode(obj{
				"content": []obj{{"type": "text", "text": text}},
				"isError": res.Error != "",
			})}
		}
	}
	return s.native(ctx, "tools/call", raw)
}

// watchTools 补充无会话 HTTP 的发现通知。检测到变动后由客户端重新读取分页。
func (s *session) watchTools(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.mu.Lock()
			current := s.catalog
			s.mu.Unlock()
			if current == nil {
				continue
			}
			catalog, _ := s.loadTools(ctx, nil)
			if catalog == nil || ctx.Err() != nil {
				continue
			}
			s.mu.Lock()
			changed := s.catalog == current && s.seen != catalog.fingerprint
			if changed {
				s.seen = catalog.fingerprint
			}
			s.mu.Unlock()
			if changed {
				_ = s.write(obj{"jsonrpc": "2.0", "method": "notifications/tools/list_changed"})
			}
		}
	}
}

// protocolError 用标准 JSON-RPC 错误形状返回本地参数校验失败。
func protocolError(code int, message string) json.RawMessage {
	return encode(obj{"code": code, "message": message})
}
