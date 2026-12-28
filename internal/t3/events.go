package t3

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Probe 检查服务身份、事件与工具，并返回真实提供方可选的模型。
func (c *Client) Probe(ctx context.Context) ([]Model, error) {
	var info struct {
		Meta struct {
			ServerInfo struct{ Name string } `json:"io.modelcontextprotocol/serverInfo"`
		} `json:"_meta"`
		SupportedVersions []string
		Capabilities      struct{ Extensions map[string]any }
	}
	if err := c.call(ctx, "server/discover", object{}, &info); err != nil {
		return nil, err
	}
	if !slices.Contains(info.SupportedVersions, protocol) {
		return nil, errors.New("T3 不支持当前事件协议")
	}
	if _, ok := info.Capabilities.Extensions["io.modelcontextprotocol/events"]; !ok || info.Meta.ServerInfo.Name != "T3 Code" {
		return nil, fmt.Errorf("T3 事件扩展不可用（服务 %q）", info.Meta.ServerInfo.Name)
	}
	for _, spec := range []struct {
		kind  string
		names []string
	}{{"events", Events}, {"tools", []string{"t3_thread_launch", "t3_thread_send", "t3_thread_wait", "t3_thread_read", "t3_thread_list", "orchestrator_capabilities"}}} {
		var page map[string]json.RawMessage
		if err := c.call(ctx, spec.kind+"/list", object{}, &page); err != nil {
			return nil, err
		}
		var entries []struct{ Name string }
		if json.Unmarshal(page[spec.kind], &entries) != nil {
			return nil, errors.New("无法读取 T3 能力清单")
		}
		seen := map[string]bool{}
		for _, e := range entries {
			seen[e.Name] = true
		}
		for _, name := range spec.names {
			if !seen[name] {
				return nil, fmt.Errorf("缺少 %s", name)
			}
		}
	}
	var data struct {
		Providers []struct {
			ProviderInstanceID string
			Models             []struct{ ID string }
		}
	}
	if err := c.tool(ctx, "orchestrator_capabilities", object{}, &data); err != nil {
		return nil, err
	}
	var models []Model
	for _, p := range data.Providers {
		for _, m := range p.Models {
			if m.ID != "" && p.ProviderInstanceID != "" {
				models = append(models, Model{p.ProviderInstanceID, m.ID})
			}
		}
	}
	if len(models) == 0 {
		return nil, errors.New("没有可选模型")
	}
	return models, nil
}

type Event struct {
	Cursor, Name, EventID string
	Truncated             bool
	Data                  struct{ ThreadID, RunID, RequestID string }
}

// Stream 从已提交游标收取一种里程碑。心跳超时后断开，交由调用者恢复。
func (c *Client) Stream(ctx context.Context, name, cursor string, accept func(string, Event) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	p := object{"name": name, "arguments": object{"includeSubagentChildren": true}, "heartbeatMs": 10000}
	if cursor != "" {
		p["cursor"] = cursor
	}
	res, err := c.post(ctx, "events/stream", p)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	timer := time.AfterFunc(55*time.Second, cancel)
	defer timer.Stop()
	sc := bufio.NewScanner(res.Body)
	sc.Buffer(nil, maxResponseBytes)
	for sc.Scan() {
		line, ok := strings.CutPrefix(sc.Text(), "data:")
		if !ok {
			continue
		}
		var msg struct {
			Method string
			Params Event
			Error  *struct{ Code int }
		}
		if json.Unmarshal([]byte(line), &msg) != nil {
			return errors.New("T3 事件格式错误")
		}
		kind := strings.TrimPrefix(msg.Method, "notifications/events/")
		switch kind {
		case "active", "heartbeat", "event":
			if kind == "event" && (msg.Params.Name != name || msg.Params.EventID == "") {
				return errors.New("事件归属异常")
			}
			timer.Reset(55 * time.Second)
			if err := accept(kind, msg.Params); err != nil {
				return err
			}
		default:
			return fmt.Errorf("监听中断 %s", name)
		}
	}
	return ErrUnavailable
}
