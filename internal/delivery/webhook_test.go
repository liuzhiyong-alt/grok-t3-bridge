package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"strings"
	"testing"
	"time"
)

// TestPolicy 覆盖凭据、地址欺骗、完整原文和不确定受理。
func TestPolicy(t *testing.T) {
	body := "普通正文\n/Users/example/示例.txt\nhttps://example.org/a?b=123456789\n" + "示例 token " + strings.Repeat("长", 301)
	raw, err := json.Marshal(Notice{Summary: body})
	var got Notice
	if err != nil || json.Unmarshal(raw, &got) != nil || got.Summary != body {
		t.Fatal("多行原文传递失败")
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

type transportFunc func(*http.Request) (*http.Response, error)

// RoundTrip 只在本测试进程内控制网络阶段，避免请求真实 Webhook。
func (f transportFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// TestSendConnectionBoundary 冷连接失败可以重试，建立连接后中断不能自动重复唤醒。
func TestSendConnectionBoundary(t *testing.T) {
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	r := Route{URL: "https://api2.cursor.sh/automations/webhook/test", Secret: "example", ID: "test"}
	for _, connected := range []bool{false, true} {
		http.DefaultTransport = transportFunc(func(req *http.Request) (*http.Response, error) {
			if connected {
				httptrace.ContextClientTrace(req.Context()).GotConn(httptrace.GotConnInfo{})
			}
			return nil, errors.New("测试连接中断")
		})
		got, _ := r.Send(context.Background(), Notice{})
		if connected && got != "unknown" || !connected && got != "retry" {
			t.Fatal(connected, got)
		}
	}
}

// TestPayloadRejected 确认只有明确的 413 才改用原轮次索引，保留正文及精确查询字段。
func TestPayloadRejected(t *testing.T) {
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	r := Route{URL: "https://api2.cursor.sh/automations/webhook/test", Secret: "example", ID: "test"}
	n := Notice{Ref: "ref", Revision: 3, Run: "start", ResultRun: "end", Summary: strings.Repeat("长文", 1200)}
	calls := 0
	http.DefaultTransport = transportFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		var got Notice
		if err := json.NewDecoder(req.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		status := 413
		if calls == 1 {
			if got.Summary != n.Summary || got.Fetch {
				t.Fatal("正文未经发送就被裁剪")
			}
		} else {
			if got.Summary != "" || !got.Fetch || got.ResultRun != n.ResultRun || got.Ref != n.Ref || got.Revision != 3 {
				t.Fatal("没有定位原轮次的索引")
			}
			status = 202
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	got, _ := r.Send(context.Background(), n)
	if got != "accepted" || calls != 2 || n.Summary == "" {
		t.Fatal(got, calls)
	}
}

// TestQuestionPayloadRejected 验证超大问题卡只回退一次，并保留原请求与会话定位。
func TestQuestionPayloadRejected(t *testing.T) {
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	r := Route{URL: "https://api2.cursor.sh/automations/webhook/test", Secret: "example", ID: "test"}
	n := Notice{
		Schema: "bridge.notice.v1", ID: "delivery", Ref: "ref", Revision: 3, Kind: "waiting",
		Environment: "mac", Thread: "thread", Run: "run", Title: "选项确认", Link: "t3-thread://v2/mac/thread",
		Questions: []string{"card"}, QuestionBodies: map[string]json.RawMessage{"card": json.RawMessage(`{"questions":[{"id":"q","options":["A","B"]}]}`)},
	}
	calls := 0
	http.DefaultTransport = transportFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		var got Notice
		if err := json.NewDecoder(req.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		if got.Schema != n.Schema || got.ID != n.ID || got.Ref != n.Ref || got.Revision != n.Revision ||
			got.Thread != n.Thread || got.Environment != n.Environment || got.Run != n.Run || got.Link != n.Link ||
			got.Title != n.Title || len(got.Questions) != 1 || got.Questions[0] != n.Questions[0] {
			t.Fatalf("原卡定位字段丢失：%+v", got)
		}
		if calls == 1 {
			if string(got.QuestionBodies["card"]) != string(n.QuestionBodies["card"]) || got.Fetch {
				t.Fatal("首次请求未携带完整原卡")
			}
		} else if len(got.QuestionBodies) != 0 || !got.Fetch {
			t.Fatal("413 回退仍携带问题正文")
		}
		return &http.Response{StatusCode: http.StatusRequestEntityTooLarge, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	if state, _ := r.Send(context.Background(), n); state != "blocked" || calls != 2 {
		t.Fatalf("超大问题卡回退次数错误：%s，%d", state, calls)
	}
}
