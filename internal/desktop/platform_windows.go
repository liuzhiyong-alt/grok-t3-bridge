package desktop

import (
	"errors"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"os"
	"os/exec"
	"strconv"
)

const runKey = `Software\Microsoft\Windows\CurrentVersion\Run`
const appName = "Grok T3 Bridge"

// Report 启动异常时不依赖 WebView。
func Report(s string) {
	title, _ := windows.UTF16PtrFromString(appName)
	msg, _ := windows.UTF16PtrFromString(s)
	windows.MessageBox(0, msg, title, windows.MB_ICONERROR)
}

// contentDir Windows 单文件发布直接记录运行程序路径。
func contentDir(exe string) string { return exe }

// executable 返回待升级的程序。
func (h *host) executable() string { return h.dir }

// connector 通过 --mcp 参数进入 stdio 模式。
func (h *host) connector() string { return h.dir }

// openURL 使用系统注册的处理程序，不经过命令解释器。
func openURL(address string) error {
	dest, err := windows.UTF16PtrFromString(address)
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, nil, dest, nil, nil, windows.SW_SHOWNORMAL)
}

// system 以当前用户的实际登录项路径判断自启状态。
func (h *host) system(_ string) string {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return "disabled"
	}
	if err != nil {
		return "unavailable"
	}
	defer k.Close()
	s, _, err := k.GetStringValue(appName)
	if errors.Is(err, registry.ErrNotExist) {
		return "disabled"
	}
	if err != nil {
		return "unavailable"
	}
	if s != `"`+h.dir+`" --managed` {
		return "moved"
	}
	return "enabled"
}

// changeLogin 只变更本产品在当前用户下的 Run 项。
func (h *host) changeLogin(action string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if action == "enable" {
		err = k.SetStringValue(appName, `"`+h.dir+`" --managed`)
	} else {
		err = k.DeleteValue(appName)
	}
	h.mu.Lock()
	h.login = h.system("status")
	h.mu.Unlock()
	return err
}

// restart 新程序等待旧进程释放单实例锁。
func (h *host) restart() error {
	return exec.Command(h.dir, "--updated", strconv.Itoa(os.Getpid())).Start()
}
