package desktop

import (
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/t3"
	"testing"
)

// TestThreadURL 只允许本轮原始绑定对应的 T3 应用链接，禁止向链接注入提示词。
func TestThreadURL(t *testing.T) {
	b := t3.Binding{EnvironmentID: "env", ThreadID: "mcp:launch:example", Link: "[题目](t3-thread://v2/env/mcp:launch:example)"}
	if got, ok := threadURL(b); !ok || got != "t3code://threads/env/mcp:launch:example" {
		t.Fatal(got)
	}
	for _, s := range []string{"t3-thread://v2/env/mcp:launch:example?prompt=go", "t3-thread://v2/other/mcp:launch:example", "t3-thread://v2/env/mcp:launch:example2", "t3code://new?prompt=bad", "https://example.com/env/mcp:launch:example"} {
		b.Link = s
		if _, ok := threadURL(b); ok {
			t.Error(s)
		}
	}
}
