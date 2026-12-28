package vault

import (
	"errors"
	"runtime"

	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/delivery"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/store"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/t3"
)

// Credentials 在 macOS 复用主密钥保护连接凭据，Windows 沿用 DPAPI。
type Credentials struct {
	db  *store.DB
	get func(string, any) error
	set func(string, any) error
}

// profile 保留迁移状态，即使用户清空凭据也不会重新导入旧值。
type profile struct {
	Auth    t3.Auth
	Route   delivery.Route
	Cleanup bool
}

// NewCredentials 复用已打开的加密库，不再读取主密钥。
func NewCredentials(db *store.DB) *Credentials {
	return &Credentials{db: db, get: Get, set: Set}
}

// Load 启动时加载两项连接信息，首次升级时才访问旧条目。
func (c *Credentials) Load() (t3.Auth, delivery.Route, error) {
	var p profile
	var err error
	if runtime.GOOS == "windows" {
		err = c.readLegacy(&p)
	} else {
		p, err = c.migrate()
	}
	return p.Auth, p.Route, err
}

// readLegacy 任一读取被拒绝时停止，避免将未授权误判为未配置。
func (c *Credentials) readLegacy(p *profile) error {
	if err := c.get("oauth", &p.Auth); err != nil {
		return err
	}
	return c.get("webhook", &p.Route)
}

// read 从独立事务读取已提交的数据，区分空记录和解密失败。
func (c *Credentials) read() (p profile, found bool, err error) {
	err = c.db.Update(func(tx *store.Tx) error {
		found = tx.Get("credentials", "local", &p)
		return nil
	})
	return
}

// migrate 在单实例启动阶段迁移。系统交互在事务外完成，清理失败可重试。
func (c *Credentials) migrate() (profile, error) {
	p, found, err := c.read()
	if err != nil {
		return profile{}, err
	}
	if !found {
		if err = c.readLegacy(&p); err != nil {
			return profile{}, err
		}
		p.Cleanup = p.Auth != (t3.Auth{}) || p.Route != (delivery.Route{})
		if err = c.db.Update(func(tx *store.Tx) error {
			tx.Put("credentials", "local", p)
			return nil
		}); err != nil {
			return profile{}, err
		}
		// 先核对落盘值，确认完整后才允许删除旧钥匙串项。
		saved, ok, err := c.read()
		if err != nil {
			return profile{}, err
		}
		if !ok || saved != p {
			return profile{}, errors.New("凭据迁移校验失败，已保留原钥匙串项")
		}
	}
	if p.Cleanup {
		if err := c.set("oauth", nil); err != nil {
			return profile{}, err
		}
		if err := c.set("webhook", nil); err != nil {
			return profile{}, err
		}
		p.Cleanup = false
		if err := c.db.Update(func(tx *store.Tx) error {
			tx.Put("credentials", "local", p)
			return nil
		}); err != nil {
			return profile{}, err
		}
	}
	return p, nil
}

// update 在同一事务内读改写，避免并发授权和通知配置互相覆盖。
func (c *Credentials) update(change func(*profile)) error {
	return c.db.Update(func(tx *store.Tx) error {
		var p profile
		if !tx.Get("credentials", "local", &p) {
			return errors.New("未找到本机凭据记录")
		}
		change(&p)
		tx.Put("credentials", "local", p)
		return nil
	})
}

// SaveAuth 保存已完成授权的 T3 连接。
func (c *Credentials) SaveAuth(a t3.Auth) error {
	if runtime.GOOS == "windows" {
		return c.set("oauth", a)
	}
	return c.update(func(p *profile) { p.Auth = a })
}

// SaveRoute 保存验证通过的通知地址和密钥。
func (c *Credentials) SaveRoute(r delivery.Route) error {
	if runtime.GOOS == "windows" {
		return c.set("webhook", r)
	}
	return c.update(func(p *profile) { p.Route = r })
}

// Clear 移除两项连接信息，保留本地任务和数据库密钥。
func (c *Credentials) Clear() error {
	if runtime.GOOS == "windows" {
		return errors.Join(c.set("oauth", nil), c.set("webhook", nil))
	}
	return c.update(func(p *profile) { p.Auth = t3.Auth{}; p.Route = delivery.Route{} })
}
