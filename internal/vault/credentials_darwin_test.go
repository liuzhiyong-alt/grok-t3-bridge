package vault

import (
	"bytes"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/delivery"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/store"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/t3"
)

// TestCredentialsMigration 使用真实 SQLite 文件，隔离系统钥匙串边界并记录访问顺序。
func TestCredentialsMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bridge.sqlite")
	key := make([]byte, 32)
	rand.Read(key)
	db, err := store.Open(path, key)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if db != nil {
			db.Close()
		}
	}()
	c := NewCredentials(db)
	auth := t3.Auth{Token: "private-test-token", Expires: 123}
	route := delivery.Route{URL: "https://example.invalid/hook", Secret: "private-test-secret"}
	denied := errors.New("拒绝访问")
	reads, deletes := 0, 0
	c.get = func(k string, v any) error {
		reads++
		if k == "oauth" {
			*v.(*t3.Auth) = auth
			return nil
		}
		if reads == 2 {
			return denied
		}
		*v.(*delivery.Route) = route
		return nil
	}
	c.set = func(k string, v any) error {
		deletes++
		// 每次删除前必须已经能从提交后的数据库恢复完整记录。
		p, ok, e := c.read()
		if e != nil || !ok || p.Auth != auth || p.Route != route || v != nil {
			t.Fatal("未完成校验就开始清理")
		}
		if deletes == 2 {
			return denied
		}
		return nil
	}
	if _, _, err = c.Load(); !errors.Is(err, denied) || deletes != 0 {
		t.Fatal("读取失败应保留旧条目")
	}
	if _, _, err = c.Load(); !errors.Is(err, denied) || deletes != 2 {
		t.Fatal("清理中断应可恢复")
	}
	// 模拟进程退出后重新打开数据库，不能再读已删除的旧值。
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(path, key)
	if err != nil {
		t.Fatal(err)
	}
	c.db = db
	a, r, err := c.Load()
	if err != nil || a != auth || r != route || reads != 4 || deletes != 4 {
		t.Fatal("恢复迁移失败", err)
	}
	c.get = func(string, any) error { t.Fatal("重复读取钥匙串"); return denied }
	c.set = func(string, any) error { t.Fatal("重复写入钥匙串"); return denied }
	auth.ID = "updated"
	route.ID = "changed"
	if err = c.SaveAuth(auth); err != nil {
		t.Fatal(err)
	}
	if err = c.SaveRoute(route); err != nil {
		t.Fatal(err)
	}
	a, r, err = c.Load()
	if err != nil || a != auth || r != route {
		t.Fatal("保存后读取不一致", err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 || bytes.Contains(raw, []byte(auth.Token)) || bytes.Contains(raw, []byte(route.Secret)) {
		t.Fatal("凭据未加密或数据库不可读")
	}
	db, err = store.Open(path, key)
	if err != nil {
		t.Fatal(err)
	}
	c.db = db
	if err = c.Clear(); err != nil {
		t.Fatal(err)
	}
	a, r, err = c.Load()
	if err != nil || a != (t3.Auth{}) || r != (delivery.Route{}) {
		t.Fatal("清除后凭据复活", err)
	}
}

// TestEmptyProfile 确认全新安装即使没有连接信息也只检查一次旧条目。
func TestEmptyProfile(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "test.sqlite"), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c := NewCredentials(db)
	reads := 0
	c.get = func(string, any) error { reads++; return nil }
	c.set = func(string, any) error { t.Fatal("空配置无需清理"); return nil }
	for range 2 {
		if _, _, err = c.Load(); err != nil {
			t.Fatal(err)
		}
	}
	if reads != 2 {
		t.Fatal("空配置重复迁移")
	}
}
