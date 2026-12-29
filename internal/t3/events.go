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

// Probe 检查协议与服务身份，模型选择由当前调用方交给 T3。
func (c *Client) Probe(ctx context.Context) error {
	var info struct {
		Meta struct {
			ServerInfo struct{ Name string } `json:"io.modelcontextprotocol/serverInfo"`
		} `json:"_meta"`
		SupportedVersions []string
	}
	if err := c.call(ctx, "server/discover", object{}, &info); err != nil {
		return err
	}
	if !slices.Contains(info.SupportedVersions, protocol) {
		return errors.New("T3 不支持当前事件协议")
	}
	if info.Meta.ServerInfo.Name != "T3 Code" {
		return fmt.Errorf("未知 MCP 服务 %q", info.Meta.ServerInfo.Name)
	}
	return nil
}

// Valid 检查本机已知的授权期限，连接异常交给实际请求处理。
func (c *Client) Valid() bool { return c.Expires == 0 || time.Now().Unix() < c.Expires }

type Event struct {
	Cursor, Name, EventID string
	Truncated             bool
	Data                  struct{ ThreadID, RunID, RequestID, EnvironmentID string }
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
