package main

import (
	"errors"
	"golang.org/x/sys/windows"
	"os"
	"strconv"
)

// privateDefaults Windows 使用用户配置目录的继承权限。
func privateDefaults() {}

// privateDir 拒绝经重解析点重定向的目录。
func privateDir(info os.FileInfo) bool { return info.Mode()&(os.ModeSymlink|os.ModeIrregular) == 0 }

// claim 进程退出后系统随句柄释放独占锁。
func claim(lock *os.File) (bool, error) {
	err := windows.LockFileEx(windows.Handle(lock.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{})
	if err == windows.ERROR_LOCK_VIOLATION {
		return false, nil
	}
	return err == nil, err
}

// waitPrevious 升级重启时避免旧实例截获新实例的唤起请求。
func waitPrevious() error {
	if len(os.Args) != 3 || os.Args[1] != "--updated" {
		return nil
	}
	pid, err := strconv.ParseUint(os.Args[2], 10, 32)
	if err != nil {
		return err
	}
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err == windows.ERROR_INVALID_PARAMETER {
		return nil
	}
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	status, err := windows.WaitForSingleObject(handle, 30000)
	if err != nil {
		return err
	}
	if status != windows.WAIT_OBJECT_0 {
		return errors.New("请在旧版退出后重新打开应用")
	}
	return nil
}
