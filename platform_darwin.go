package main

import (
	"os"
	"syscall"
)

// privateDefaults 使新建文件只允许当前用户访问。
func privateDefaults() { syscall.Umask(0077) }

// privateDir 拒绝其他用户可以访问的目录。
func privateDir(info os.FileInfo) bool { return info.Mode().Perm()&0077 == 0 }

// claim 区分另一实例已运行和锁服务失败。
func claim(lock *os.File) (bool, error) {
	err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == syscall.EWOULDBLOCK {
		return false, nil
	}
	return err == nil, err
}

// waitPrevious macOS 由外层启动器等待旧实例退出。
func waitPrevious() error { return nil }
