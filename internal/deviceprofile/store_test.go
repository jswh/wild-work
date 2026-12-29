package deviceprofile

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"
)

func loadFile(t *testing.T, dir, channel string) storeFile {
	t.Helper()
	raw, err := os.ReadFile(dir + "/device-profiles-" + channel + ".json")
	if err != nil {
		t.Fatalf("read file: %v", err)
	}
	var f storeFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("parse file: %v", err)
	}
	return f
}

// TestStoreLazyThenReuse 首次惰性生成；二次复用不重生（identity 稳定，仅 16 随交接刷新）。
func TestStoreLazyThenReuse(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	now1 := time.UnixMilli(1_700_000_000_000)
	now2 := now1.Add(time.Hour)

	p1, err := s.Profile("workbuddyai", "u1", IntlVariant(), now1)
	if err != nil {
		t.Fatalf("first Profile: %v", err)
	}
	if err := Validate(p1); err != nil {
		t.Fatalf("synthesized profile invalid: %v", err)
	}
	if p1["16"] != strconv.FormatInt(now1.UnixMilli(), 10) {
		t.Fatalf("field 16 = %q, want %d", p1["16"], now1.UnixMilli())
	}
	seed1 := loadFile(t, dir, "workbuddyai").Accounts["u1"].Seed
	if seed1 == "" {
		t.Fatal("seed not persisted")
	}

	p2, err := s.Profile("workbuddyai", "u1", IntlVariant(), now2)
	if err != nil {
		t.Fatalf("second Profile: %v", err)
	}
	// identity 稳定：除 "16" 外完全一致（不重生）。
	diff := diffFields(p1, p2)
	if len(diff) != 1 || !diff["16"] {
		t.Fatalf("second call must reuse identity, only field 16 may differ; diff=%v", keysOf(diff))
	}
	if p2["16"] != strconv.FormatInt(now2.UnixMilli(), 10) {
		t.Fatalf("field 16 not refreshed on handoff: %q", p2["16"])
	}
	// seed 不变。
	if seed2 := loadFile(t, dir, "workbuddyai").Accounts["u1"].Seed; seed2 != seed1 {
		t.Fatalf("seed changed across calls: %q -> %q", seed1, seed2)
	}
}

// TestStoreCrossChannelSeparateFiles 两渠道各自一个文件、互不覆盖。
func TestStoreCrossChannelSeparateFiles(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	now := time.UnixMilli(1_700_000_000_000)
	if _, err := s.Profile("workbuddy", "u1", CNVariant(), now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Profile("workbuddyai", "u1", IntlVariant(), now); err != nil {
		t.Fatal(err)
	}
	for _, ch := range []string{"workbuddy", "workbuddyai"} {
		f := loadFile(t, dir, ch)
		if f.Accounts["u1"] == nil {
			t.Fatalf("channel %s missing u1", ch)
		}
	}
}

// TestStoreCorruptFileDegrades 损坏文件不拖垮调用，按缺省处理并覆写为有效。
func TestStoreCorruptFileDegrades(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	bad := dir + "/device-profiles-workbuddyai.json"
	if err := os.WriteFile(bad, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewStore(dir)
	p, err := s.Profile("workbuddyai", "u9", IntlVariant(), time.UnixMilli(1_700_000_000_000))
	if err != nil {
		t.Fatalf("corrupt file should degrade, got err: %v", err)
	}
	if err := Validate(p); err != nil {
		t.Fatalf("regenerated profile invalid: %v", err)
	}
	// 原文件被隔离为 .corrupt-<ts>（保留现场，不就地覆写）。
	matches, _ := filepath.Glob(bad + ".corrupt-*")
	if len(matches) == 0 {
		t.Fatal("corrupt file was not quarantined")
	}
	// 覆写后应可被正常解析。
	if loadFile(t, dir, "workbuddyai").Accounts["u9"] == nil {
		t.Fatal("u9 not persisted after corrupt-file recovery")
	}
}

// TestStoreReuseFromDisk 新建 Store 实例（模拟重启）仍从磁盘复用同一 identity，不重生。
func TestStoreReuseFromDisk(t *testing.T) {
	dir := t.TempDir()
	now := time.UnixMilli(1_700_000_000_000)
	p1, err := NewStore(dir).Profile("workbuddyai", "u1", IntlVariant(), now)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := NewStore(dir).Profile("workbuddyai", "u1", IntlVariant(), now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if diff := diffFields(p1, p2); len(diff) != 1 || !diff["16"] {
		t.Fatalf("fresh Store must reuse persisted identity; diff=%v", keysOf(diff))
	}
}

// TestStoreConcurrentAccess 并发读写不崩、无丢失。
func TestStoreConcurrentAccess(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	now := time.UnixMilli(1_700_000_000_000)
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			uid := "u" + strconv.Itoa(i)
			if _, err := s.Profile("workbuddyai", uid, IntlVariant(), now); err != nil {
				t.Errorf("uid %s: %v", uid, err)
			}
		}(i)
	}
	wg.Wait()
	f := loadFile(t, dir, "workbuddyai")
	if len(f.Accounts) != 24 {
		t.Fatalf("expected 24 accounts, got %d", len(f.Accounts))
	}
}
