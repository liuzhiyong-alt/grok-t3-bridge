package desktop

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/liuzhiyong-alt/grok-t3-bridge/bot"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/delivery"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/t3"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/tasks"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/vault"
	"github.com/wailsapp/wails/v3/pkg/application"
)

//go:embed pigeon.png
var pigeon []byte

//go:embed index.html
var index []byte

//go:embed ui.js
var script []byte

//go:embed style.css
var styles []byte

type command struct {
	Action, Value      string
	CodeRoot, WorkRoot string
}

// ServeHTTP 仅由内嵌资源处理器调用，管理动作必须由同源页面发起。
func (h *host) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
	if r.URL.Path == "/" || r.URL.Path == "/index.html" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(index)
		return
	}
	if r.URL.Path == "/pigeon.png" {
		w.Header().Set("Content-Type", "image/png")
		w.Write(pigeon)
		return
	}
	if r.URL.Path == "/ui.js" {
		w.Header().Set("Content-Type", "text/javascript")
		w.Write(script)
		return
	}
	if r.URL.Path == "/style.css" {
		w.Header().Set("Content-Type", "text/css")
		w.Write(styles)
		return
	}
	if r.URL.Path != "/api" || r.Method != "POST" || r.Header.Get("X-Bridge") != "local" {
		http.NotFound(w, r)
		return
	}
	var cmd command
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&cmd) != nil {
		http.Error(w, "请求无效", 400)
		return
	}
	if err := h.action(cmd); err != nil {
		http.Error(w, err.Error(), 409)
		return
	}
	state, err := h.engine.Status()
	if err != nil {
		http.Error(w, "无法读取本地数据", 500)
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"state": state, "login": h.login, "message": h.notice, "command": h.connector(),
		"checking": h.pending.Load(), "windows": runtime.GOOS == "windows",
		"update": h.updates.Status(), "updateBlocked": updateBlockReason(state),
	})
}

// action 只接受管理窗口提供的固定操作。
func (h *host) action(cmd command) error {
	switch cmd.Action {
	case "update":
		return h.updateAction(cmd.Value)
	case "status":
		return nil
	case "authorize":
		if !h.pending.CompareAndSwap(false, true) {
			return errors.New("正在等待授权")
		}
		go h.authorize()
		return nil
	case "login":
		if cmd.Value != "enable" && cmd.Value != "disable" {
			return errors.New("未知登录项操作")
		}
		return h.changeLogin(cmd.Value)
	case "copy":
		text := h.connector()
		switch cmd.Value {
		case "chief", "description", "skill", "memory", "tutu-stack", "routine":
			data, err := bot.Text(cmd.Value)
			if err != nil {
				return errors.New("模板不可用")
			}
			text = data
		}
		h.app.Clipboard.SetText(text)
		return nil
	case "route":
		return h.setup()
	case "verify":
		h.mu.Lock()
		defer h.mu.Unlock()
		if cmd.Value == "" || cmd.Value != h.routeCode {
			return errors.New("验证码不匹配")
		}
		if err := h.credentials.SaveRoute(h.route); err != nil {
			return err
		}
		h.engine.SetRoute(h.route)
		h.routeCode = ""
		return h.engine.Configure(func(c *tasks.Config) error { c.Route = h.route.ID; c.QueryOnly = false; return nil })
	case "unwatch":
		_, err := h.engine.Unwatch(cmd.Value)
		return err
	case "recheck":
		return h.engine.Recheck(cmd.Value)
	case "replay", "withdraw", "clean", "forget", "open":
		return h.manage(cmd)
	case "roots":
		return h.saveRoots(cmd.CodeRoot, cmd.WorkRoot)
	case "pause", "quiet", "summary":
		return h.engine.Configure(func(c *tasks.Config) error {
			switch cmd.Action {
			case "pause":
				c.Pause = !c.Pause
			case "quiet":
				// 旧的仅查询配置可从同一个通知开关恢复。
				c.Quiet = !(c.Quiet || c.QueryOnly)
				c.QueryOnly = false
			case "summary":
				c.Summary = !c.Summary
			}
			return nil
		})
	}
	return errors.New("不支持该操作")
}

// saveRoots 一次保存两个目录。留空由任务引擎恢复默认路径。
func (h *host) saveRoots(codeRoot, workRoot string) error {
	codeRoot, workRoot = strings.TrimSpace(codeRoot), strings.TrimSpace(workRoot)
	if codeRoot != "" && !filepath.IsAbs(codeRoot) {
		return errors.New("仓库来源目录须为绝对路径，留空使用默认目录")
	}
	if workRoot != "" && !filepath.IsAbs(workRoot) {
		return errors.New("需求工作区根目录须为绝对路径，留空使用默认目录")
	}
	return h.engine.Configure(func(c *tasks.Config) error {
		c.CodeRoot, c.WorkRoot = codeRoot, workRoot
		return nil
	})
}

// authorize 在系统浏览器授权，完成后保存至本机凭据库。
func (h *host) authorize() {
	defer h.pending.Store(false)
	ctx, cancel := context.WithTimeout(h.ctx, 8*time.Minute)
	defer cancel()
	a, err := t3.Login(ctx, openURL)
	if err == nil {
		err = h.credentials.SaveAuth(a)
	}
	if err == nil {
		h.engine.Connect(h.ctx, a)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.notice = ""
	if err != nil {
		h.notice = err.Error()
	}
}

// setup 使用原生安全输入控件收集地址与密钥，验证完成前保留旧配置。
func (h *host) setup() error {
	if !h.pending.CompareAndSwap(false, true) {
		return errors.New("请先完成正在进行的设置")
	}
	defer h.pending.Store(false)
	r := delivery.Route{ID: rand.Text()}
	application.InvokeSync(func() {
		r.URL = strings.TrimSpace(vault.Prompt("粘贴 Grok 例程 Webhook 地址"))
		if r.URL != "" {
			r.Secret = strings.TrimSpace(vault.Prompt("粘贴 Bearer 密钥（不含 Bearer 前缀）"))
		}
	})
	if !r.Valid() {
		return errors.New("已取消或地址、密钥无效")
	}
	code := rand.Text()[:8]
	state, _ := r.Send(h.ctx, delivery.Notice{Schema: "bridge.notice.v1", ID: rand.Text(), Ref: code, Kind: "verification", Revision: 1})
	if state != "accepted" {
		return errors.New("验证通知未确认受理，请核对配置")
	}
	h.mu.Lock()
	h.route = r
	h.routeCode = code
	h.mu.Unlock()
	return nil
}
