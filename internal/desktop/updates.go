package desktop

import (
	"errors"
	"path/filepath"
	"time"

	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/gateway"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/tasks"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/update"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/version"
	"github.com/wailsapp/wails/v3/pkg/application"
)

// startUpdates 在后台检查和下载，不阻塞连接器或自动安装。
func (h *host) startUpdates() error {
	m, err := update.NewManager(update.Options{
		Version: version.Current, DataDir: filepath.Join(gateway.Home(), "updates"),
		Executable: h.executable(), Config: update.Config{AutoCheck: true, AutoDownload: true},
	})
	if err != nil {
		return err
	}
	h.updates = m
	go func() { _ = m.CleanupOld(); m.Run(h.ctx) }()
	return nil
}

// updateAction 只有本机设置页能发起安装，网络操作异步进行。
func (h *host) updateAction(action string) error {
	switch action {
	case "check":
		if h.checkingUpdate.CompareAndSwap(false, true) {
			go func() { defer h.checkingUpdate.Store(false); _ = h.updates.Check(h.ctx) }()
		}
		return nil
	case "later":
		return h.updates.Dismiss()
	case "install":
		return h.installUpdate()
	}
	return errors.New("未知更新操作")
}

// installUpdate 复核确认的版本并阻止排空期间新任务进入。
func (h *host) installUpdate() error {
	if !h.pending.CompareAndSwap(false, true) {
		return errors.New("请先完成当前设置")
	}
	defer h.pending.Store(false)
	candidate := h.updates.Status()
	if candidate.State != "ready" {
		return errors.New("更新包尚未就绪")
	}
	if !confirm("安装 " + candidate.NewVersion + " 并重启 Bridge？现有连接配置和任务记录会保留。") {
		return nil
	}
	h.gate.Lock()
	defer h.gate.Unlock()
	if h.installing {
		return errors.New("正在安装")
	}
	s, err := h.engine.Status()
	if err != nil {
		return err
	}
	if reason := updateBlockReason(s); reason != "" {
		return errors.New(reason)
	}
	if err = h.updates.ApplyApproved(h.ctx, candidate, h.restart); err != nil && h.updates.Status().State != "installed" {
		return err
	}
	h.installing = true
	time.AfterFunc(350*time.Millisecond, func() { application.InvokeAsync(func() { h.app.Quit() }) })
	return nil
}

// updateBlockReason 共用窗口提示和安装前检查，避免中断仍在落盘的工作区操作。
func updateBlockReason(s tasks.Status) string {
	for _, j := range s.Jobs {
		switch j.State {
		case "preparing":
			return "有任务正在准备工作区，请稍后安装"
		case "queued", "dispatching", "running", "waiting", "uncertain":
			return "有任务正在处理，请稍后安装"
		}
	}
	for _, n := range s.Notices {
		if n.State == "sending" {
			return "通知正在发送，请稍后安装"
		}
	}
	return ""
}
