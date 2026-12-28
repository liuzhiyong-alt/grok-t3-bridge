// Package desktop 承载原生菜单栏和内嵌管理窗口，不监听本机 HTTP 端口。
package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/delivery"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/gateway"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/t3"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/tasks"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/update"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

type host struct {
	ctx                      context.Context
	engine                   *tasks.Engine
	app                      *application.App
	window                   *application.WebviewWindow
	dir                      string
	updates                  *update.Manager
	gate                     sync.RWMutex
	installing               bool
	checkingUpdate           atomic.Bool
	mu                       sync.Mutex
	routeCode, login, notice string
	route                    delivery.Route
	pending, closing         atomic.Bool
}

// Run 由 Helper 主线程运行，后台登录时默认不弹出窗口。
func Run(ctx context.Context, e *tasks.Engine) error {
	exe, _ := os.Executable()
	h := &host{ctx: ctx, engine: e, dir: contentDir(exe)}
	h.login = h.system("status")
	if err := h.startUpdates(); err != nil {
		return err
	}
	h.app = application.New(application.Options{Name: "Grok T3 Bridge", Mac: application.MacOptions{ActivationPolicy: application.ActivationPolicyAccessory}, Assets: application.AssetOptions{Handler: h}})
	h.window = h.app.Window.NewWithOptions(application.WebviewWindowOptions{Name: "main", Title: "Grok T3 Bridge", Width: 1000, Height: 700, MinWidth: 780, MinHeight: 580, Hidden: true, URL: "/"})
	h.window.RegisterHook(events.Common.WindowClosing, func(ev *application.WindowEvent) {
		ev.Cancel()
		application.InvokeAsync(func() {
			if h.window.IsFullscreen() {
				h.closing.Store(true)
				h.window.UnFullscreen()
			} else {
				h.window.Hide()
			}
		})
	})
	h.window.OnWindowEvent(events.Mac.WindowDidExitFullScreen, func(*application.WindowEvent) {
		if h.closing.Swap(false) {
			h.window.Hide()
		}
	})
	h.app.Event.OnApplicationEvent(events.Mac.ApplicationShouldHandleReopen, func(*application.ApplicationEvent) { h.show() })
	h.tray()
	h.app.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		if slices.Contains(os.Args, "--show") || filepath.Base(exe) != "BridgeHelper" && !slices.Contains(os.Args, "--managed") {
			h.show()
		}
	})
	if err := gateway.Serve(ctx, h.show, h.call, h.native); err != nil {
		return err
	}
	return h.app.Run()
}

// show 显示已有窗口，不再启动新进程。
func (h *host) show() {
	application.InvokeAsync(func() { h.closing.Store(false); h.window.Show().Focus() })
}

// call 将 Bridge 自有工具交给任务引擎。
func (h *host) call(c gateway.Call) gateway.Reply {
	// 安装时不允许新任务在排空检查后进入。
	h.gate.RLock()
	defer h.gate.RUnlock()
	if h.installing {
		return gateway.Reply{Error: "正在安装更新，请稍后再试"}
	}
	var input tasks.Input
	if gateway.Decode(c.Arguments, &input) != nil {
		return gateway.Reply{Error: "INVALID_ARGUMENTS"}
	}
	out, err := h.engine.Call(c.Name, input)
	if err != nil {
		return gateway.Reply{Error: err.Error()}
	}
	return gateway.Reply{Value: out}
}

// native 转发原生方法，并分别传回上游 JSON-RPC 错误、通知和结果。
func (h *host) native(ctx context.Context, method string, params json.RawMessage) gateway.Reply {
	if method == "tools/call" {
		// 安装排空检查必须等到已进入的工具调用和跟踪登记结束。
		if !h.gate.TryRLock() {
			return gateway.Reply{Error: "正在安装更新，请稍后再试"}
		}
		defer h.gate.RUnlock()
		if h.installing {
			return gateway.Reply{Error: "正在安装更新，请稍后再试"}
		}
	}
	notifyCtx := t3.WithNativeNotifications(ctx, func(raw json.RawMessage) error { return gateway.Notify(ctx, raw) })
	result, err := h.engine.Native(notifyCtx, method, params)
	var rpcErr *t3.RPCError
	switch {
	case errors.As(err, &rpcErr):
		return gateway.Reply{RPCError: rpcErr.Raw}
	case err != nil:
		return gateway.Reply{Error: err.Error()}
	default:
		return gateway.Reply{Result: result}
	}
}

// icon 绘制适配深浅色的桥形模板图标。
func icon(alert bool) []byte {
	im := image.NewAlpha(image.Rect(0, 0, 44, 44))
	for x := 3; x < 41; x++ {
		for y := 4; y < 40; y++ {
			d := (x-22)*(x-22) + (y-32)*(y-32)
			if y >= 29 && y <= 32 || y <= 31 && d >= 220 && d <= 324 || y >= 18 && y < 37 && (x >= 9 && x <= 12 || x >= 31 && x <= 34) || alert && x >= 20 && x <= 23 && (y < 10 || y > 18 && y < 26) {
				im.SetAlpha(x, y, color.Alpha{A: 255})
			}
		}
	}
	var b bytes.Buffer
	png.Encode(&b, im)
	return b.Bytes()
}

// tray 通过低频状态快照刷新，点击图标直接展开菜单。
func (h *host) tray() {
	m := h.app.NewMenu()
	status := m.Add("正在连接 T3…").SetEnabled(false)
	counts := m.Add("等待任务").SetEnabled(false)
	m.AddSeparator()
	m.Add("打开任务中心…").OnClick(func(*application.Context) { h.show() })
	pause := m.Add("暂停新派单").OnClick(func(*application.Context) {
		h.engine.Configure(func(c *tasks.Config) error { c.Pause = !c.Pause; return nil })
	})
	quiet := m.Add("暂停通知").OnClick(func(*application.Context) {
		h.engine.Configure(func(c *tasks.Config) error { c.Quiet = !c.Quiet; return nil })
	})
	m.Add("复制连接器路径").OnClick(func(*application.Context) { h.app.Clipboard.SetText(h.connector()) })
	m.AddSeparator()
	m.Add("退出 Grok T3 Bridge").OnClick(func(*application.Context) { go h.quit() })
	tray := h.app.SystemTray.New()
	setIcon := func(alert bool) {
		if runtime.GOOS == "windows" {
			tray.SetIcon(icon(alert))
			return
		}
		tray.SetTemplateIcon(icon(alert))
	}
	setIcon(false)
	tray.SetMenu(m)
	tray.SetTooltip("Grok T3 Bridge")
	h.app.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		go func() {
			tick := time.NewTicker(3 * time.Second)
			defer tick.Stop()
			last := ""
			for {
				select {
				case <-h.ctx.Done():
					return
				case <-tick.C:
					s, err := h.engine.Status()
					if err != nil {
						continue
					}
					pending, running := 0, 0
					for _, j := range s.Jobs {
						switch j.State {
						case "waiting", "review", "uncertain":
							pending++
						case "running", "queued", "preparing", "dispatching":
							running++
						}
					}
					label := "T3 已连接"
					if !s.Connected {
						label = "T3 未连接"
					} else if s.Streams < 3 {
						label = "T3 已连接 · 定时核对中"
					}
					if u := h.updates.Status(); u.NewVersion != "" && !u.Dismissed {
						label += " · 可更新至 " + u.NewVersion
					}
					total := fmt.Sprintf("待处理 %d    执行中 %d", pending, running)
					action := "暂停新派单"
					if s.Config.Pause {
						action = "恢复新派单"
					}
					notification := "暂停通知"
					if s.Config.Quiet {
						notification = "恢复通知"
					}
					if next := label + total + action + notification; next != last {
						last = next
						application.InvokeAsync(func() {
							status.SetLabel(label)
							counts.SetLabel(total)
							pause.SetLabel(action)
							quiet.SetLabel(notification)
							setIcon(pending > 0 || s.Streams != 3)
						})
					}
				}
			}
		}()
	})
}

// quit 菜单退出只停止本机跟踪，不向 T3 发中断请求。
func (h *host) quit() {
	s, err := h.engine.Status()
	active := 0
	for _, j := range s.Jobs {
		switch j.State {
		case "queued", "preparing", "running", "dispatching", "uncertain", "waiting":
			active++
		}
	}
	if err != nil || active > 0 {
		if !confirm(fmt.Sprintf("尚有 %d 个在途任务。退出后 T3 继续执行，Bridge 将暂停跟踪和通知。", active)) {
			return
		}
	}
	application.InvokeAsync(func() { h.app.Quit() })
}
