// Package devtoken 渠道级设备令牌存储：一条真机 token 全渠道账号共用（owner 12-30 令）。
// token 本身是设备级凭证（不含 uid），绑定发生在上游登录时（会话↔设备），故按渠道
// 存一份即可。可选落盘（服务重启不丢，客户端续推前仍可用）。
package devtoken

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Store 某渠道当前的设备令牌。并发安全；path 非空时 Set 原子落盘、New 时自动加载。
type Store struct {
	mu    sync.RWMutex
	token string
	exp   int64 // Unix 秒；0 = 无过期信息（按有效处理，兼容手工写入）
	path  string
}

// fileFormat 落盘格式。
type fileFormat struct {
	Token    string `json:"token"`
	ExpireAt int64  `json:"expire_at"`
}

// NewStore 创建并加载已有令牌（path 为空则纯内存）。
func NewStore(path string) *Store {
	s := &Store{path: path}
	if path == "" {
		return s
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return s
	}
	var f fileFormat
	if json.Unmarshal(raw, &f) == nil && f.Token != "" {
		s.token, s.exp = f.Token, f.ExpireAt
	}
	return s
}

// Set 写入令牌与到期时刻（exp<=0 视为无过期信息）；path 非空时原子落盘。
func (s *Store) Set(token string, exp int64) error {
	if exp <= 0 {
		exp = 0
	}
	s.mu.Lock()
	s.token, s.exp = token, exp
	path := s.path
	s.mu.Unlock()
	if path == "" {
		return nil
	}
	raw, err := json.Marshal(fileFormat{Token: token, ExpireAt: exp})
	if err != nil {
		return err
	}
	if dir := filepath.Dir(path); dir != "" {
		_ = os.MkdirAll(dir, 0o755)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Valid 返回当前可用令牌与到期时刻：无 token 或已过期 ⇒ ("",0)；有 token 无过期信息
// ⇒ 原样返回。与旧 per-account 口径一致（过期即不可用，不外发）。
func (s *Store) Valid() (string, int64) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.token == "" {
		return "", 0
	}
	if s.exp > 0 && time.Now().Unix() >= s.exp {
		return "", 0
	}
	return s.token, s.exp
}

// ExpiresAt 返回到期时刻（无 token/已过期/无过期信息均按 0）。
func (s *Store) ExpiresAt() int64 {
	_, exp := s.Valid()
	return exp
}
