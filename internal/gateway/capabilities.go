package gateway

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/version"
)

const discoveryTimeout = 8 * time.Second

const connectionInstructions = "若连接器没有自动更新 T3 工具清单，请刷新连接。"

// initialize 从 T3 server/discover 读取能力，再使用下游可用的 MCP 握手格式。
func (s *session) initialize(ctx context.Context, r Request) Reply {
	ctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()
	upstream := s.native(ctx, "server/discover", nil)
	caps := map[string]json.RawMessage{}
	result := map[string]json.RawMessage{}
	if json.Unmarshal(upstream.Result, &result) == nil {
		_ = json.Unmarshal(result["capabilities"], &caps)
	}
	if result == nil {
		result = map[string]json.RawMessage{}
	}
	var instructions string
	_ = json.Unmarshal(result["instructions"], &instructions)
	if instructions != "" {
		instructions += "\n\n"
	}
	instructions += connectionInstructions
	if caps == nil {
		caps = map[string]json.RawMessage{}
	}
	toolCaps := map[string]json.RawMessage{}
	_ = json.Unmarshal(caps["tools"], &toolCaps)
	if toolCaps == nil {
		toolCaps = map[string]json.RawMessage{}
	}
	toolCaps["listChanged"] = json.RawMessage("true")
	caps["tools"] = encode(toolCaps)

	server := obj{"name": "grok-t3-bridge", "version": version.Current}
	if r.Method == "server/discover" {
		// 无会话客户端使用同样的发现格式。保留上游的扩展和额外结果字段。
		meta := map[string]json.RawMessage{}
		_ = json.Unmarshal(result["_meta"], &meta)
		if meta == nil {
			meta = map[string]json.RawMessage{}
		}
		meta["io.modelcontextprotocol/serverInfo"] = encode(server)
		result["_meta"] = encode(meta)
		result["supportedVersions"] = encode([]string{"2026-07-28"})
	} else {
		var p struct{ ProtocolVersion string }
		_ = json.Unmarshal(r.Params, &p)
		versions := []string{"2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25"}
		if !slices.Contains(versions, p.ProtocolVersion) {
			p.ProtocolVersion = "2025-06-18"
		}
		result = map[string]json.RawMessage{
			"protocolVersion": encode(p.ProtocolVersion),
			"serverInfo":      encode(server),
		}
	}
	result["capabilities"] = encode(caps)
	result["instructions"] = encode(instructions)
	return Reply{Result: encode(result)}
}

// encode 序列化本模块构造的协议对象或已经校验过的上游 JSON。
func encode(value any) json.RawMessage {
	raw, _ := json.Marshal(value)
	return raw
}
