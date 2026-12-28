// Package delivery 将经过筛选的单条事件发送给用户验证过的 Grok 例程。
package delivery

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type Route struct{ URL, Secret, ID string }
type Notice struct {
	Link      string `json:"link,omitempty"`
	Workspace string `json:"workspace,omitempty"`
	Schema    string `json:"schema"`
	ID        string `json:"delivery_id"`
	Ref       string `json:"task_ref"`
	Revision  int    `json:"revision"`
	Kind      string `json:"kind"`
	Title     string `json:"title,omitempty"`
	Summary   string `json:"summary,omitempty"`
}
type Entry struct {
	Notice       Notice
	Route, State string
	Attempts     int
	Due          int64
}

var hookPath = regexp.MustCompile(`^/automations/webhook/[a-zA-Z0-9_-]+$`)
var sensitive = regexp.MustCompile("(?i)(password|bearer|api.?key|secret|token|密码|密钥|凭据|私钥|令牌|授权码|[a-zA-Z0-9_=-]{24}|[0-9]{9}|[./\\\\\\x60@~]|[[:cntrl:]])")

// Safe 对无法明确放行的字段不截断，直接留空。
func Safe(s string, max int) string {
	s = strings.TrimSpace(s)
	if !utf8.ValidString(s) || utf8.RuneCountInString(s) > max || sensitive.MatchString(s) {
		return ""
	}
	return s
}

// Summary 只接受明确标注的末行摘要。
func Summary(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	s, ok := strings.CutPrefix(strings.TrimSpace(lines[len(lines)-1]), "公开摘要：")
	if !ok {
		return ""
	}
	return Safe(s, 300)
}

// Valid 限制出站主机、路径与传输方式，不接受任意回调地址。
func (r Route) Valid() bool {
	u, e := url.Parse(r.URL)
	if e != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || u.RawQuery != "" || u.RawPath != "" || strings.Contains(u.Path, "..") || r.Secret == "" || r.ID == "" {
		return false
	}
	// Grok Bot 1.15.1 的例程详情实际使用该地址，禁止重定向或猜测其他域名。
	return u.Host == "api2.cursor.sh" && hookPath.MatchString(u.Path)
}

// Send 只发送一次，超时或网关错误无法证明未受理，保留给用户判断。
func (r Route) Send(ctx context.Context, n Notice) (string, int64) {
	if !r.Valid() {
		return "blocked", 0
	}
	data, _ := json.Marshal(n)
	req, e := http.NewRequestWithContext(ctx, "POST", r.URL, bytes.NewReader(data))
	if e != nil {
		return "blocked", 0
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+r.Secret)
	c := http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, e := c.Do(req)
	if e != nil {
		return "unknown", 0
	}
	defer resp.Body.Close()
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
