package devtoken

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStoreSetValidExpire(t *testing.T) {
	s := NewStore("")
	s.Set("v3:abc", time.Now().Add(time.Minute).Unix())
	tok, exp := s.Valid()
	if tok != "v3:abc" || exp <= 0 {
		t.Fatalf("want valid token, got %q exp=%d", tok, exp)
	}
	// 过期后不可用
	s.Set("v3:abc", time.Now().Add(-time.Minute).Unix())
	if tok, exp := s.Valid(); tok != "" || exp != 0 {
		t.Fatalf("expired token must be unusable, got %q exp=%d", tok, exp)
	}
	// 无过期信息按有效处理
	s.Set("v3:abc", 0)
	if tok, _ := s.Valid(); tok != "v3:abc" {
		t.Fatalf("no-expiry token must stay valid, got %q", tok)
	}
	if s.ExpiresAt() != 0 {
		t.Fatalf("ExpiresAt with no expiry must be 0, got %d", s.ExpiresAt())
	}
}

func TestStorePersistRoundtrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "device-token-workbuddy.json")
	exp := time.Now().Add(10 * time.Minute).Unix()
	s := NewStore(path)
	if err := s.Set("v3:xyz", exp); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("persist file missing: %v", err)
	}
	s2 := NewStore(path)
	if tok, e2 := s2.Valid(); tok != "v3:xyz" || e2 != exp {
		t.Fatalf("roundtrip mismatch: tok=%q exp=%d want exp=%d", tok, e2, exp)
	}
}
