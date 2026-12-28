package gateway

import (
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

// Home 使用本机用户配置目录，避免同步数据库到漫游用户配置。
func Home() string {
	root, err := os.UserCacheDir()
	if err != nil {
		panic(err)
	}
	return filepath.Join(root, "Grok T3 Bridge")
}

// pipe 以当前用户 SID 区分同一机器的多个登录账号。
func pipe() (string, string, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", "", err
	}
	sid := u.User.Sid.String()
	return `\\.\pipe\app.grokt3.bridge.` + sid, sid, nil
}

// listen 限制为本机当前用户，go-winio 同时拒绝远程管道客户端。
func listen() (net.Listener, error) {
	name, sid, err := pipe()
	if err != nil {
		return nil, err
	}
	return winio.ListenPipe(name, &winio.PipeConfig{SecurityDescriptor: "D:P(A;;GA;;;" + sid + ")"})
}

// dial 不使用网络端口，未启动时快速返回。
func dial() (net.Conn, error) {
	name, _, err := pipe()
	if err != nil {
		return nil, err
	}
	timeout := time.Second
	return winio.DialPipe(name, &timeout)
}
