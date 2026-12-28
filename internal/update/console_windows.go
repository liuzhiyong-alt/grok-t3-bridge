package update

import (
	"os/exec"
	"syscall"
)

// hideConsole 后台检查更新时不弹出命令窗口。
func hideConsole(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true} }
