//go:build !windows

package update

import "os/exec"

// hideConsole 非 Windows 平台无需额外窗口选项。
func hideConsole(*exec.Cmd) {}
