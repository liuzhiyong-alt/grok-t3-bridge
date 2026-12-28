// 主程序是单实例菜单栏 Helper。启动前必须取得当前用户的排他锁。
package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/delivery"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/desktop"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/gateway"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/store"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/t3"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/tasks"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/vault"
	"os"
	"path/filepath"
)

// main 仅输出脱敏诊断，不在加载失败时重复派单。
func main() {
	// Windows 单文件发行版复用当前程序提供 stdio，避免升级后连接器版本滞后。
	if len(os.Args) == 2 && os.Args[1] == "--mcp" {
		if gateway.Stdio(os.Stdin, os.Stdout) != nil {
			os.Exit(1)
		}
		return
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		desktop.Report(err.Error())
	}
}

// run 按单实例、密钥、存储、服务、桌面的顺序启动，按逆序退出。
func run() error {
	privateDefaults()
	if err := waitPrevious(); err != nil {
		return err
	}
	dir := gateway.Home()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || !privateDir(info) {
		return errors.New("请检查应用数据目录权限")
	}
	lock, err := os.OpenFile(filepath.Join(dir, "instance.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	owned, err := claim(lock)
	if err != nil {
		return err
	}
	if !owned {
		gateway.Forward(gateway.Call{Name: "show"})
		return nil
	}
	path := filepath.Join(dir, "bridge.sqlite")
	var key []byte
	if err = vault.Get("database", &key); err != nil {
		return err
	}
	if len(key) == 0 {
		if _, err = os.Stat(path); !os.IsNotExist(err) {
			return errors.New("现有数据库密钥不可用，已停止启动")
		}
		key = make([]byte, 32)
		rand.Read(key)
		if err = vault.Set("database", key); err != nil {
			return err
		}
	}
	db, err := store.Open(path, key)
	if err != nil {
		return err
	}
	defer db.Close()
	e, err := tasks.New(db)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer func() { cancel(); e.Wait() }()
	var a t3.Auth
	var r delivery.Route
	if err = vault.Get("oauth", &a); err != nil {
		return err
	}
	if err = vault.Get("webhook", &r); err != nil {
		return err
	}
	e.SetRoute(r)
	e.Connect(ctx, a)
	e.Start(ctx)
	return desktop.Run(ctx, e)
}
