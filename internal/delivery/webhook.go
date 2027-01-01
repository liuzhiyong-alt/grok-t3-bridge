// Package delivery 将已登记的单条事件发送给用户验证过的 Grok 例程。
package delivery

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

type Route struct{ URL, Secret, ID string }
type Notice struct {
	UpdatedAt      string                     `json:"updated_at,omitempty"`
	Source         string                     `json:"source,omitempty"`
	Attention      []string                   `json:"attention,omitempty"`
	Error          string                     `json:"error,omitempty"`
	Thread         string                     `json:"thread_id,omitempty"`
	Environment    string                     `json:"environment_id,omitempty"`
	Run            string                     `json:"run_id,omitempty"`
	ResultRun      string                     `json:"result_run_id,omitempty"`
	Questions      []string                   `json:"question_ids,omitempty"`
	QuestionBodies map[string]json.RawMessage `json:"questions,omitempty"`
	Fetch          bool                       `json:"fetch_result,omitempty"`
	Link           string                     `json:"link,omitempty"`
	Workspace      string                     `json:"workspace,omitempty"`
	Schema         string                     `json:"schema"`
	ID             string                     `json:"delivery_id"`
	Ref            string                     `json:"task_ref"`
	Revision       int                        `json:"revision"`
	Kind           string                     `json:"kind"`
	Title          string                     `json:"title,omitempty"`
	Summary        string                     `json:"summary,omitempty"`
}
type Entry struct {
	Notice          Notice
	UnreadQuestions []string `json:",omitempty"` // 已入队且尚未读取的原卡。
	Route, State    string
	Attempts        int
	Due             int64
}

var hookPath = regexp.MustCompile(`^/automations/webhook/[a-zA-Z0-9_-]+$`)

// Valid 限制出站主机、路径与传输方式，不接受任意回调地址。
func (r Route) Valid() bool {
	u, e := url.Parse(r.URL)
	if e != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || u.RawQuery != "" || u.RawPath != "" || strings.Contains(u.Path, "..") || r.Secret == "" || r.ID == "" {
		return false
	}
	// Grok Bot 1.15.1 的例程详情实际使用该地址，禁止重定向或猜测其他域名。
	return u.Host == "api2.cursor.sh" && hookPath.MatchString(u.Path)
}

// Send 只有明确拒绝过大载荷时才改发原结果或原卡索引，超时不重复唤醒。
func (r Route) Send(ctx context.Context, n Notice) (string, int64) {
	return r.SendChecked(ctx, n, nil)
}

// SendChecked 仅在首次请求被明确拒收后调用检查函数，避免补发已解决的问题。
func (r Route) SendChecked(ctx context.Context, n Notice, canRetry func() bool) (string, int64) {
	if !r.Valid() {
		return "blocked", 0
	}
	data, e := json.Marshal(n)
	if e != nil {
		return "blocked", 0
	}
	req, e := http.NewRequestWithContext(ctx, "POST", r.URL, bytes.NewReader(data))
	if e != nil {
		return "blocked", 0
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+r.Secret)
	// 实测冷连接在取得连接前就可能超过 15 秒。此时请求尚未发出，可安全重试。
	var connected atomic.Bool
	trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }}
	req = req.WithContext(httptrace.WithClientTrace(ctx, trace))
	c := http.Client{Timeout: 45 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, e := c.Do(req)
	if e != nil {
		if !connected.Load() {
			return "retry", 0
		}
		// 已取得连接后无法证明对方没收到请求，继续保留未知状态。
		return "unknown", 0
	}
	defer resp.Body.Close()
	// 仅状态没有可补取的载荷，不能通过 413 把它升级成正文查询。
	if resp.StatusCode == http.StatusRequestEntityTooLarge && !n.Fetch && n.HasContent() {
		if canRetry != nil && !canRetry() {
			return "withdrawn", 0
		}
		// 问题卡按原请求定位，保留任务标题及会话信息供例程回查。
		if len(n.QuestionBodies) == 0 {
			n.Title, n.Workspace = "", ""
		}
		n.Summary, n.Error, n.Fetch, n.QuestionBodies = "", "", true, nil
		return r.Send(ctx, n)
	}
	return classify(resp.StatusCode, resp.Header.Get("Retry-After"), time.Now())
}

// classify 明确限流才自动重试，遵守秒数和标准日期格式。
func classify(code int, retry string, now time.Time) (string, int64) {
	switch {
	case code >= 200 && code < 300:
		return "accepted", 0
	case code == 429:
		if sec, e := strconv.ParseInt(retry, 10, 32); e == nil && sec > 0 {
			return "retry", now.Unix() + sec
		}
		if t, e := http.ParseTime(retry); e == nil {
			return "retry", t.Unix()
		}
		return "retry", 0
	case code >= 500 || code == 408:
		return "unknown", 0
	default:
		return "blocked", 0
	}
}

// HasContent 判断完整载荷是否包含可用索引回查的字段，兼容没有来源的旧通知。
func (n Notice) HasContent() bool {
	return n.Summary != "" || n.Error != "" || len(n.QuestionBodies) > 0 || n.Thread != "" || n.Title != ""
}

// StatusOnly 仅保留协议和投递标识，用于用户选择仅状态及到期清理。
func (n *Notice) StatusOnly() {
	*n = Notice{Schema: n.Schema, ID: n.ID, Ref: n.Ref, Revision: n.Revision, Kind: n.Kind}
}
