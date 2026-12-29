// store.go 指纹存储层：把每账号的 seed 与 profile 持久化到
// data/device-profiles-<channel>.json。
//
// 为什么独立于 auth 文件（D7/S3）：账号重登/刷新会整文件重写 auth，若把 seed/profile
// 塞进 auth.Extra 就会被冲掉，等于每次重登都换一台机器（上游风控视角）。
//
// 形态（§7.1）：{ "accounts": { "<uid>": { seed, profile, created_at, updated_at } } }。
// 键是 uid（账号级常量），channel 由文件名区分。原子写（tmp+rename），并发安全。
package deviceprofile

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// entry 是一个账号的持久化指纹记录。profile 为交接真源，seed 留作审计/重建。
type entry struct {
	Seed      string  `json:"seed"`
	Profile   Profile `json:"profile"`
	CreatedAt int64   `json:"created_at"`
	UpdatedAt int64   `json:"updated_at"`
}

// storeFile 是单个渠道文件的根结构。
type storeFile struct {
	Accounts map[string]*entry `json:"accounts"`
}

// Store 按渠道管理指纹文件（每渠道一个 JSON，uid 为键）。并发安全（单锁）。
type Store struct {
	dir string
	mu  sync.Mutex
}

// NewStore 创建以 dir 为根目录的存储（不预建目录，首次写时才建）。
func NewStore(dir string) *Store { return &Store{dir: dir} }

func (s *Store) path(channel string) string {
	return filepath.Join(s.dir, "device-profiles-"+channel+".json")
}

// Profile 返回该账号当前应交接的画像：
//   - 存储缺该号（或画像损坏）⇒ 用 seed 惰性合成并落盘（字段 "16" 记为 now）；
//   - 已有有效画像 ⇒ 复用，只把易变字段 "16" 刷新为 now（不重生、不改 identity）。
//
// 已有画像的 "16" 刷新只作用于返回副本，不回写文件（每次 targets 轮询都写盘毫无
// 必要；identity 才是真源，别的时间字段一律冻结）。
func (s *Store) Profile(channel, uid string, v Variant, now time.Time) (Profile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	f, err := s.loadLocked(channel)
	if err != nil {
		return nil, err
	}
	e := f.Accounts[uid]
	if e != nil && len(e.Profile) > 0 {
		if err := Validate(e.Profile); err == nil {
			return Refresh(e.Profile, now), nil
		}
		// 已有画像损坏：保留 seed（若有）重建，避免身份漂移。
	}

	seed := ""
	if e != nil {
		seed = e.Seed
	}
	if seed == "" {
		seed = newSeed()
	}
	prof := Synthesize(seed, v, now)

	created := now.Unix()
	if e != nil && e.CreatedAt > 0 {
		created = e.CreatedAt
	}
	f.Accounts[uid] = &entry{Seed: seed, Profile: prof, CreatedAt: created, UpdatedAt: now.Unix()}
	if err := s.saveLocked(channel, f); err != nil {
		return nil, err
	}
	return prof, nil
}

// loadLocked 读取渠道文件：
//   - 文件不存在 ⇒ 空表（正常）；
//   - 读错误（权限/IO）⇒ 返回 err，**不覆写**（避免瞬态故障把已有账号表写成只剩一个号）；
//   - JSON 损坏 ⇒ 把原文件隔离为 .corrupt-<ts> 保留现场，再按空表处理（§7.1 只增，
//     绝不就地用半截表覆写掉别的账号）。
//
// 调用方必须持锁。
func (s *Store) loadLocked(channel string) (*storeFile, error) {
	empty := func() *storeFile { return &storeFile{Accounts: map[string]*entry{}} }
	raw, err := os.ReadFile(s.path(channel))
	if err != nil {
		if os.IsNotExist(err) {
			return empty(), nil
		}
		return nil, err
	}
	var f storeFile
	if err := json.Unmarshal(raw, &f); err != nil {
		backup := s.path(channel) + ".corrupt-" + strconv.FormatInt(time.Now().UnixNano(), 10)
		if rerr := os.Rename(s.path(channel), backup); rerr == nil {
			log.Printf("deviceprofile: quarantined corrupt %s -> %s: %v", s.path(channel), backup, err)
		} else {
			log.Printf("deviceprofile: corrupt %s (quarantine failed: %v): %v", s.path(channel), rerr, err)
		}
		return empty(), nil
	}
	if f.Accounts == nil {
		f.Accounts = map[string]*entry{}
	}
	return &f, nil
}

// saveLocked 原子写渠道文件（tmp + rename）。调用方必须持锁。
func (s *Store) saveLocked(channel string, f *storeFile) error {
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, ".device-profiles-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, s.path(channel)); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

// newSeed 生成一枚随机、可读的 seed（16 字节 hex）。合成是确定性的：同 seed 同画像。
func newSeed() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// 极不可能；退化到时间派生仍保证唯一性足够（仅本机）。
		return fmt.Sprintf("t%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
