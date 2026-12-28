package t3

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// oauthPost 仅请求已验证的本机服务，不跨地址携带授权码，不向前端返回原始响应。
func oauthPost(ctx context.Context, endpoint, kind, body string, out any) error {
	client := http.Client{Transport: &http.Transport{}, Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", kind)
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return errors.New("T3 未批准本次授权")
	}
	return json.NewDecoder(io.LimitReader(res.Body, 65536)).Decode(out)
}

// Login 为独立客户端申请用户所选的 T3 授权，随机回环端口只在 PKCE 流程期间存在。
func Login(ctx context.Context, open func(string) error) (Auth, error) {
	state, err := discover(T3Options{})
	if err != nil {
		return Auth{}, err
	}
	origin := state.Origin
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return Auth{}, err
	}
	defer ln.Close()
	redirect := "http://" + ln.Addr().String() + "/callback"
	verifier, nonce := rand.Text()+rand.Text(), rand.Text()
	data, _ := json.Marshal(object{"client_name": "Grok T3 Bridge", "redirect_uris": []string{redirect}, "token_endpoint_auth_method": "none", "grant_types": []string{"authorization_code"}, "response_types": []string{"code"}})
	var reg struct {
		ID string `json:"client_id"`
	}
	if oauthPost(ctx, origin+"/oauth/mcp/register", "application/json", string(data), &reg) != nil || reg.ID == "" {
		return Auth{}, errors.New("T3 注册失败")
	}
	sum := sha256.Sum256([]byte(verifier))
	values := url.Values{"response_type": {"code"}, "client_id": {reg.ID}, "redirect_uri": {redirect}, "state": {nonce}, "scope": {"orchestration:read orchestration:operate"}, "resource": {origin + "/mcp"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}}
	done := make(chan Auth, 1)
	var once sync.Once
	srv := http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != "GET" || r.Host != ln.Addr().String() || r.URL.Path != "/callback" || q.Get("state") != nonce || q.Get("iss") != "" && q.Get("iss") != origin {
			http.Error(w, "invalid callback", 400)
			return
		}
		once.Do(func() {
			form := url.Values{"client_id": {reg.ID}, "code": {q.Get("code")}, "code_verifier": {verifier}, "resource": {origin + "/mcp"}, "grant_type": {"authorization_code"}, "redirect_uri": {redirect}}
			var t struct {
				Token string `json:"access_token"`
				TTL   int64  `json:"expires_in"`
			}
			current, e := discover(T3Options{})
			w.Header().Set("Referrer-Policy", "no-referrer")
			if e != nil || current != state || q.Get("code") == "" || oauthPost(ctx, origin+"/oauth/mcp/token", "application/x-www-form-urlencoded", form.Encode(), &t) != nil || t.Token == "" {
				http.Error(w, "授权失败，请回到 Bridge 重试", 403)
				done <- Auth{}
				return
			}
			a := Auth{Origin: origin, Token: t.Token, ID: reg.ID}
			if t.TTL > 0 {
				a.Expires = time.Now().Unix() + t.TTL
			}
			io.WriteString(w, "T3 已授权，可以关闭此页面并返回 Grok T3 Bridge。")
			done <- a
		})
	})}
	go srv.Serve(ln)
	defer srv.Shutdown(context.Background())
	if open(origin+"/oauth/mcp/authorize?"+values.Encode()) != nil {
		return Auth{}, errors.New("无法打开浏览器")
	}
	select {
	case a := <-done:
		if a.Token != "" {
			return a, nil
		}
		return Auth{}, errors.New("未获得授权")
	case <-ctx.Done():
		return Auth{}, ctx.Err()
	}
}
