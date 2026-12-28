package delivery

import (
	"strings"
	"testing"
	"time"
)

// TestPolicy 覆盖凭据、地址欺骗、超长摘要和不确定受理。
func TestPolicy(t *testing.T) {
	for _, s := range []string{"仅正文", "公开摘要：/Users/example", "公开摘要：Bearer test", "公开摘要：" + strings.Repeat("长", 301), "公开摘要：hello\n附言"} {
		if Summary(s) != "" {
			t.Error("错误放行")
		}
	}
	for _, address := range []string{"https://grok.com.attacker.com/webhooks/x", "http://grok.com/webhooks/x", "https://a@grok.com/webhooks/x", "https://grok.com/other"} {
		if (Route{address, "x", "id"}).Valid() {
			t.Error("错误放行地址")
		}
	}
	if !(Route{"https://api2.cursor.sh/automations/webhook/example-id", "example", "id"}).Valid() {
		t.Fatal("实测路由格式不可用")
	}
	now := time.Now()
	for code, want := range map[int]string{200: "accepted", 429: "retry", 403: "blocked", 302: "blocked", 503: "unknown", 408: "unknown"} {
		s, due := classify(code, "60", now)
		if s != want || code == 429 && due != now.Unix()+60 {
			t.Fatal(code, s)
		}
	}
}
