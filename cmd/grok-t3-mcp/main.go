// 命令 grok-t3-mcp 是 Grok「这台电脑」连接器的 stdio 入口。
package main

import (
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/gateway"
	"os"
)

// main 仅用退出码报告传输错误。
func main() {
	if gateway.Stdio(os.Stdin, os.Stdout) != nil {
		os.Exit(1)
	}
}
