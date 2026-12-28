package desktop

import (
	"context"
	"errors"
	"net/url"
	"os/exec"
	"strings"
	"time"

	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/delivery"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/t3"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/tasks"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/vault"
	"github.com/wailsapp/wails/v3/pkg/application"
)

// confirm 通过系统窗口确认，避免 WebView 默认禁用脚本对话框而无法操作。
func confirm(label string) bool {
	var yes bool
	application.InvokeSync(func() { yes = vault.Confirm(label) })
	return yes
}

// manage 本地敏感操作不提供给外部 MCP。项目登记必须由用户在 Mac 上明确确认。
func (h *host) manage(cmd command) error {
	switch cmd.Action {
	case "open":
		return h.openThread(cmd.Value)
	case "project":
		if cmd.Value != "" && !confirm("确认该目录是你允许通过 Grok 派发开发任务的个人仓库？受监督模式仍允许提出文件变更。\n"+cmd.Value) {
			return nil
		}
		ctx, cancel := context.WithTimeout(h.ctx, 15*time.Second)
		defer cancel()
		return h.engine.Project(ctx, cmd.Value)
	case "replay":
		if !confirm("补发可能产生重复消息并消耗 Grok 额度，继续？") {
			return nil
		}
		return h.engine.Replay(cmd.Value)
	case "withdraw":
		if !confirm("停止尝试发送这条通知？已受理的请求无法撤回。") {
			return nil
		}
		return h.engine.Withdraw(cmd.Value)
	case "clean":
		if !confirm("删除已结束的本机记录及其去重信息？此操作不可恢复，不会删除 T3 或 Grok 中的记录。") {
			return nil
		}
		return h.engine.Clean(time.Now(), true)
	case "forget":
		if !confirm("停止接单、关闭外发并移除本机的 T3 和 Webhook 凭据？远端授权请另行撤销。") {
			return nil
		}
		if err := h.engine.Configure(func(c *tasks.Config) error { *c = tasks.Config{}; return nil }); err != nil {
			return err
		}
		h.engine.Connect(h.ctx, t3.Auth{})
		h.engine.SetRoute(delivery.Route{})
		h.mu.Lock()
		h.route = delivery.Route{}
		h.routeCode = ""
		h.mu.Unlock()
		return errors.Join(vault.Set("oauth", nil), vault.Set("webhook", nil))
	}
	return errors.New("未知操作")
}

// openThread 只接受登记操作关联的原始 T3 链接，禁止传入任意应用协议。
func (h *host) openThread(key string) error {
	s, err := h.engine.Status()
	if err != nil {
		return err
	}
	for _, j := range s.Jobs {
		if j.Key != key || j.Binding.ThreadID == "" {
			continue
		}
		if target, ok := threadURL(j.Binding); ok {
			return exec.Command("/usr/bin/open", target).Run()
		}
	}
	return errors.New("没有可核验的原会话链接，请在 T3 按标题查找")
}

// threadURL 把 MCP 返回的会话引用转换为 macOS 注册的 T3 应用链接。
// 只保留环境和会话两个精确路径段，不允许附带 prompt 或其他操作。
func threadURL(b t3.Binding) (string, bool) {
	raw := b.Link
	if i := strings.LastIndex(raw, "]("); i != -1 && strings.HasSuffix(raw, ")") {
		raw = raw[i+2 : len(raw)-1]
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", false
	}
	path := u.Path
	switch {
	case u.Scheme == "t3-thread" && u.Host == "v2":
	case u.Scheme == "t3code" && u.Host == "threads":
	case u.Scheme == "https" && u.Host == "app.t3.codes" && strings.HasPrefix(path, "/threads/"):
		path = strings.TrimPrefix(path, "/threads")
	default:
		return "", false
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(parts) != 2 || parts[1] != b.ThreadID || b.EnvironmentID != "" && parts[0] != b.EnvironmentID {
		return "", false
	}
	for _, v := range parts {
		if v == "" || v == "." || v == ".." || strings.ContainsAny(v, "%?#\\\r\n") {
			return "", false
		}
	}
	return "t3code://threads/" + url.PathEscape(parts[0]) + "/" + url.PathEscape(parts[1]), true
}
