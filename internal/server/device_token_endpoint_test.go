package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wild-work/internal/auth"
	"wild-work/internal/pool"
	"wild-work/internal/provider"
	"wild-work/internal/workbuddyai"
)

// newDeviceTokenHandler 装配只含 workbuddyai 渠道的 handler，并放一个带凭据文件的账号。
func newDeviceTokenHandler(t *testing.T) (*Handler, string) {
	t.Helper()
	dir := t.TempDir()
	fp := filepath.Join(dir, "workbuddyai-u1.json")
	doc := map[string]any{
		"auth":    map[string]any{"accessToken": "tok", "refreshToken": "rt", "expiresAt": time.Now().Add(time.Hour).Unix(), "domain": "www.workbuddy.ai"},
		"account": map[string]any{"uid": "u1", "nickname": "n1"},
	}
	raw, _ := json.MarshalIndent(doc, "", "  ")
	if err := os.WriteFile(fp, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := auth.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	a.Kind, a.FilePath = "workbuddyai", fp
	p := pool.New(filepath.Join(dir, "state.json"))
	p.Add(a)
	h := NewHandler(Config{
		Runtimes: map[provider.Kind]*Runtime{
			provider.WorkBuddyAI: {Kind: provider.WorkBuddyAI, Pool: p},
		},
		APIKey: "k", HardCooldown: time.Hour, SoftCooldown: time.Minute,
		ErrThreshold: 1, ErrCooldown: time.Minute,
	})
	return h, fp
}

func putDeviceToken(t *testing.T, h *Handler, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer k")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// TestSetDeviceTokenWritesAndPersists 全局端点：写入内存 Extra + 落盘 + 返回 updated 计数。
func TestSetDeviceTokenWritesAndPersists(t *testing.T) {
	h, fp := newDeviceTokenHandler(t)
	rec := putDeviceToken(t, h, "/settings/device-token", `{"token":"v3:abc","ttl_seconds":600}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		Updated   int   `json:"updated"`
		TTL       int   `json:"ttl"`
		ExpiresAt int64 `json:"expires_at"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Updated != 1 || out.TTL != 600 || out.ExpiresAt == 0 {
		t.Fatalf("unexpected response: %+v", out)
	}
	// 落盘检查
	raw, err := os.ReadFile(fp)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "v3:abc") || !strings.Contains(string(raw), workbuddyai.ExtraDeviceTokenExpiresAt) {
		t.Fatalf("token not persisted: %s", raw)
	}
	// 内存可见（热生效，无需重启）
	rt := h.getRuntime(provider.WorkBuddyAI)
	if got := workbuddyai.DeviceTokenOf(rt.Pool.AuthByUID("u1")); got != "v3:abc" {
		t.Fatalf("in-memory token = %q, want v3:abc", got)
	}
}

// TestSetDeviceTokenExpiredNotUsable 写入即过期的 ttl ⇒ 读取侧按「缺 token」处理。
func TestSetDeviceTokenExpiredNotUsable(t *testing.T) {
	h, _ := newDeviceTokenHandler(t)
	rec := putDeviceToken(t, h, "/settings/device-token", `{"token":"v3:abc","ttl_seconds":1}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	rt := h.getRuntime(provider.WorkBuddyAI)
	acct := rt.Pool.AuthByUID("u1")
	time.Sleep(1200 * time.Millisecond)
	if got := workbuddyai.DeviceTokenOf(acct); got != "" {
		t.Fatalf("expired token still usable: %q", got)
	}
}

// TestSetDeviceTokenBadInput 空 token / 坏 JSON ⇒ 400。
func TestSetDeviceTokenBadInput(t *testing.T) {
	h, _ := newDeviceTokenHandler(t)
	if rec := putDeviceToken(t, h, "/settings/device-token", `{"token":"  "}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty token status = %d", rec.Code)
	}
	if rec := putDeviceToken(t, h, "/settings/device-token", `{bad`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad json status = %d", rec.Code)
	}
}

// TestSetDeviceTokenRequiresAPIKey 无 API Key ⇒ 401。
func TestSetDeviceTokenRequiresAPIKey(t *testing.T) {
	h, _ := newDeviceTokenHandler(t)
	req := httptest.NewRequest(http.MethodPut, "/settings/device-token", strings.NewReader(`{"token":"v3:abc"}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

// TestSetDeviceTokenSingleAccount 单账号端点只写指定 uid。
func TestSetDeviceTokenSingleAccount(t *testing.T) {
	h, _ := newDeviceTokenHandler(t)
	rec := putDeviceToken(t, h, "/settings/device-token/accounts/u1", `{"token":"v3:xyz"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	rt := h.getRuntime(provider.WorkBuddyAI)
	if got := workbuddyai.DeviceTokenOf(rt.Pool.AuthByUID("u1")); got != "v3:xyz" {
		t.Fatalf("token = %q", got)
	}
}
