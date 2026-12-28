package gateway

import (
	"net"
	"os"
	"path/filepath"
	"time"
)

// Home 返回当前用户的私有存储目录。
func Home() string {
	h, err := os.UserHomeDir()
	if err != nil {
		panic(err)
	}
	return filepath.Join(h, "Library", "Application Support", "Grok T3 Bridge")
}

// socket 返回当前用户的短路径。
func socket() string { return filepath.Join(Home(), "bridge.sock") }

// listen 只有持有实例锁的进程才可清理失效的套接字。
func listen() (net.Listener, error) {
	path := socket()
	if stat, e := os.Lstat(path); e == nil && stat.Mode()&os.ModeSocket != 0 {
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	l, e := net.Listen("unix", path)
	if e != nil {
		return nil, e
	}
	if e = os.Chmod(path, 0600); e != nil {
		l.Close()
		return nil, e
	}
	return l, nil
}

// dial 限制连接等待时间。
func dial() (net.Conn, error) { return net.DialTimeout("unix", socket(), time.Second) }
