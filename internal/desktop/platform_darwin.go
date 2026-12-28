package desktop

import (
	"bytes"
	"errors"
	"github.com/wailsapp/wails/v3/pkg/application"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
)

// Report 应用未能启动时通过系统对话框给出诊断。
func Report(s string) {
	exec.Command("/usr/bin/osascript", "-e", "on run argv", "-e", `display alert "Grok T3 Bridge" message (item 1 of argv)`, "-e", "end run", s).Run()
}

// system 委托外层启动器管理登录项。
func (h *host) system(action string) string {
	data, err := exec.Command(filepath.Join(h.dir, "MacOS/Grok T3 Bridge"), action).Output()
	if err != nil {
		return "unavailable"
	}
	return string(bytes.TrimSpace(data))
}

// changeLogin 通过独立启动器切换托管方式。
func (h *host) changeLogin(action string) error {
	// 交给独立启动器完成托管切换，避免注销时杀死负责后续启动的进程。
	if !confirm("切换登录项将短暂重启菜单栏服务。已登记的任务会自动核对，是否继续？") {
		return nil
	}
	if err := exec.Command("/usr/bin/open", "-n", filepath.Dir(h.dir), "--args", action, strconv.Itoa(os.Getpid())).Run(); err != nil {
		return errors.New("无法启动登录项管理程序")
	}
	time.AfterFunc(350*time.Millisecond, func() { application.InvokeAsync(func() { h.app.Quit() }) })
	return nil
}

// contentDir 从嵌套 Helper 定位需要整包替换的外层应用。
func contentDir(exe string) string {
	return filepath.Clean(filepath.Join(filepath.Dir(exe), "../../../../.."))
}

// executable 获取外层主程序路径。
func (h *host) executable() string { return filepath.Join(h.dir, "MacOS/Grok T3 Bridge") }

// connector 连接器通过独立的 stdio 程序访问本机通道。
func (h *host) connector() string { return filepath.Join(h.dir, "MacOS/grok-t3-mcp") }

// openURL 只用于内部构建的授权地址和核验后的会话链接。
func openURL(address string) error { return exec.Command("/usr/bin/open", address).Run() }

// restart 由新版启动器等待旧 Helper 退出，再恢复现有托管方式。
func (h *host) restart() error {
	return exec.Command("/usr/bin/open", "-n", filepath.Dir(h.dir), "--args", "updated", strconv.Itoa(os.Getpid())).Run()
}
