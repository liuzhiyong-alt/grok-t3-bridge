package desktop

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"errors"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/delivery"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/t3"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/tasks"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/vault"
	"github.com/wailsapp/wails/v3/pkg/application"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

//go:embed index.html
var index []byte

//go:embed ui.js
var script []byte

//go:embed style.css
var styles []byte

type command struct {
	Action, Value string
	Model         t3.Model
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
	json.NewEncoder(w).Encode(map[string]any{"state": state, "login": h.login, "message": h.notice, "command": filepath.Join(h.dir, "MacOS/grok-t3-mcp"), "checking": h.pending.Load()})
}

// action 只允许固定管理操作。模型、授权以及回调路由不能通过 MCP 修改。
func (h *host) action(cmd command) error {
	switch cmd.Action {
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
		// 交给独立启动器完成托管切换，避免注销时杀死负责后续启动的进程。
		if !confirm("切换登录项将短暂重启菜单栏服务。已登记的任务会自动核对，是否继续？") {
			return nil
		}
		if err := exec.Command("/usr/bin/open", "-n", filepath.Dir(h.dir), "--args", cmd.Value, strconv.Itoa(os.Getpid())).Run(); err != nil {
			return errors.New("无法启动登录项管理程序")
		}
		time.AfterFunc(350*time.Millisecond, func() { application.InvokeAsync(func() { h.app.Quit() }) })
		return nil
	case "copy":
		text := filepath.Join(h.dir, "MacOS/grok-t3-mcp")
		if cmd.Value == "skill" || cmd.Value == "routine" {
			data, err := os.ReadFile(filepath.Join(h.dir, "Resources/bot", cmd.Value+".md"))
			if err != nil {
				return errors.New("模板不可用")
			}
			text = string(data)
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
		if err := vault.Set("webhook", h.route); err != nil {
			return err
		}
		h.engine.SetRoute(h.route)
		h.routeCode = ""
		return h.engine.Configure(func(c *tasks.Config) error { c.Route = h.route.ID; c.QueryOnly = false; return nil })
	case "recheck":
		return h.engine.Recheck(cmd.Value)
	case "replay", "withdraw", "project", "clean", "forget", "open":
		return h.manage(cmd)
	case "model", "pause", "quiet", "summary", "enabled", "query", "confirm":
		s, err := h.engine.Status()
		if err != nil {
			return err
		}
		return h.engine.Configure(func(c *tasks.Config) error {
			switch cmd.Action {
			case "model":
				if !slices.Contains(s.Models, cmd.Model) {
					return errors.New("模型不可用")
				}
				c.Model = cmd.Model
			case "confirm":
				if cmd.Value == "" || cmd.Value != s.Probe {
					return errors.New("连接校验码不匹配")
				}
				c.Probe = cmd.Value
			case "enabled":
				if !c.Enabled && (c.Probe == "" || c.Model.Model == "" || c.Route == "" && !c.QueryOnly) {
					return errors.New("请选模型、核验连接器并验证通知或选择仅查询")
				}
				c.Enabled = !c.Enabled
			case "pause":
				c.Pause = !c.Pause
			case "quiet":
				c.Quiet = !c.Quiet
			case "summary":
				c.Summary = !c.Summary
			case "query":
				c.QueryOnly = !c.QueryOnly
			}
			return nil
		})
	}
	return errors.New("不支持该操作")
}

// authorize 在系统浏览器授权，完成后直接写入钥匙串。
func (h *host) authorize() {
	defer h.pending.Store(false)
	ctx, cancel := context.WithTimeout(h.ctx, 8*time.Minute)
	defer cancel()
	a, err := t3.Login(ctx, func(address string) error { return exec.Command("/usr/bin/open", address).Run() })
	if err == nil {
		err = vault.Set("oauth", a)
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
