// Package store 使用 SQLite 单写事务保存加密的任务版本、投递与配置。
package store

import (
	"crypto/aes"
	"crypto/cipher"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	_ "modernc.org/sqlite"
	"sync"
)

type DB struct {
	mu  sync.Mutex
	db  *sql.DB
	box cipher.AEAD
}
type Tx struct {
	tx  *sql.Tx
	box cipher.AEAD
	err error
}

// Open 初始化带完整性校验的记录库。数据库密钥由宿主从钥匙串提供。
func Open(path string, key []byte) (*DB, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	box, err := cipher.NewGCMWithRandomNonce(b)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	d := &DB{db: db, box: box}
	if _, err = db.Exec(`PRAGMA journal_mode=WAL; PRAGMA foreign_keys=ON; PRAGMA synchronous=FULL;
 CREATE TABLE IF NOT EXISTS records(bucket TEXT NOT NULL,id TEXT NOT NULL,data BLOB NOT NULL,PRIMARY KEY(bucket,id));`); err != nil {
		db.Close()
		return nil, err
	}
	// 有历史数据时禁止用错误钥匙开新账本。
	err = d.Update(func(t *Tx) error {
		var marker int
		if !t.Get("meta", "version", &marker) {
			t.Put("meta", "version", 1)
		} else if marker != 1 {
			return errors.New("请升级 Bridge")
		}
		return nil
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	return d, nil
}

// Close 释放 SQLite 连接。
func (d *DB) Close() error { return d.db.Close() }

// Update 串行提交短事务。读写错误优先于业务结果，避免在数据损坏时重新派单。
func (d *DB) Update(fn func(*Tx) error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	tx, e := d.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	t := &Tx{tx: tx, box: d.box}
	e = fn(t)
	if t.err != nil {
		return fmt.Errorf("本地数据读写失败: %w", t.err)
	}
	if e != nil {
		return e
	}
	return tx.Commit()
}

// decode 将表名与记录号纳入认证，防止不同任务的密文被互换。
func (t *Tx) decode(bucket, id string, data []byte, v any) bool {
	raw, e := t.box.Open(nil, nil, data, []byte(bucket+"\x00"+id))
	if e == nil {
		e = json.Unmarshal(raw, v)
	}
	if e != nil {
		t.err = e
	}
	return e == nil
}

// Get 未找到记录返回 false，其他错误使整个事务回滚。
func (t *Tx) Get(bucket, id string, v any) bool {
	if t.err != nil {
		return false
	}
	var data []byte
	err := t.tx.QueryRow("SELECT data FROM records WHERE bucket=? AND id=?", bucket, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return false
	}
	if err != nil {
		t.err = err
		return false
	}
	return t.decode(bucket, id, data, v)
}

// All 按登记顺序读取指定集合，返回前释放游标。
func All[T any](t *Tx, bucket string) []T {
	if t.err != nil {
		return nil
	}
	rows, e := t.tx.Query("SELECT id,data FROM records WHERE bucket=? ORDER BY rowid", bucket)
	if e != nil {
		t.err = e
		return nil
	}
	defer rows.Close()
	var result []T
	for rows.Next() {
		var id string
		var data []byte
		var v T
		if t.err = rows.Scan(&id, &data); t.err != nil || !t.decode(bucket, id, data, &v) {
			return nil
		}
		result = append(result, v)
	}
	t.err = rows.Err()
	return result
}

// Put 对每次写入使用独立随机 nonce。
func (t *Tx) Put(bucket, id string, v any) {
	if t.err != nil {
		return
	}
	raw, e := json.Marshal(v)
	if e != nil {
		t.err = e
		return
	}
	data := t.box.Seal(nil, nil, raw, []byte(bucket+"\x00"+id))
	_, t.err = t.tx.Exec("INSERT INTO records VALUES(?,?,?) ON CONFLICT(bucket,id) DO UPDATE SET data=excluded.data", bucket, id, data)
}

// Delete 仅清理本机记录。
func (t *Tx) Delete(bucket, id string) {
	if t.err == nil {
		_, t.err = t.tx.Exec("DELETE FROM records WHERE bucket=? AND id=?", bucket, id)
	}
}

// IDs 仅在本机维护事务中枚举非敏感记录键。
func (t *Tx) IDs(bucket string) []string {
	if t.err != nil {
		return nil
	}
	rows, e := t.tx.Query("SELECT id FROM records WHERE bucket=?", bucket)
	if e != nil {
		t.err = e
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if t.err = rows.Scan(&id); t.err != nil {
			return nil
		}
		out = append(out, id)
	}
	t.err = rows.Err()
	return out
}
