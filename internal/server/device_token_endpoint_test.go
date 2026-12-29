package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"wild-work/internal/devtoken"
	"wild-work/internal/provider"
	"wild-work/internal/workbuddyai"
)

// newDeviceTokenHandler 装配只含 workbuddyai 渠道的 handler，upstream 客户端带渠道级
// DevToken 存储（owner 12-30 令：一条真机 token 全渠道共用）。
func newDeviceTokenHandler(t *testing.T) (*Handler, *devtoken.Store) {
	t.Helper()
	h := NewHandler(Config{
		Runtimes: map[provider.Kind]*Runtime{
			provider.WorkBuddyAI: {Kind: provider.WorkBuddyAI, Upstream: workbuddyai.New()},
		},
		APIKey: "k", HardCooldown: time.Hour, SoftCooldown: time.Minute,
		ErrThreshold: 1, ErrCooldown: time.Minute,
	})
	rt := h.getRuntime(provider.WorkBuddyAI)
	st := devtoken.NewStore("")
	c := rt.Upstream.(*workbuddyai.Client)
	c.DevToken = st
	return h, st
}

func putDeviceToken(t *testing.T, h *Handler, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer k")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// TestSetDeviceTokenWritesChannelStore 旧全局端点：写渠道级 DevToken 存储，返回渠道口径。
func TestSetDeviceTokenWritesChannelStore(t *testing.T) {
	h, st := newDeviceTokenHandler(t)
	rec := putDeviceToken(t, h, "/settings/device-token", `{"token":"v3:abc","ttl_seconds":600}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		Channel   string `json:"channel"`
		Updated   any    `json:"updated"`
		TTL       int    `json:"ttl"`
		ExpiresAt int64  `json:"expires_at"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Channel != "workbuddyai" || out.TTL != 600 || out.ExpiresAt == 0 {
		t.Fatalf("unexpected response: %+v", out)
	}
	// 渠道存储可见（热生效，无需重启）
	if got, exp := st.Valid(); got != "v3:abc" || exp != out.ExpiresAt {
		t.Fatalf("store token = %q exp=%d, want v3:abc exp=%d", got, exp, out.ExpiresAt)
	}
}

// TestSetDeviceTokenExpiredNotUsable 写入即过期的 ttl ⇒ 读取侧按「缺 token」处理。
func TestSetDeviceTokenExpiredNotUsable(t *testing.T) {
	h, st := newDeviceTokenHandler(t)
	rec := putDeviceToken(t, h, "/settings/device-token", `{"token":"v3:abc","ttl_seconds":1}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	time.Sleep(1200 * time.Millisecond)
	if got, _ := st.Valid(); got != "" {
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

// TestSetDeviceTokenAccountEndpointIgnoresUID 单账号旧端点：uid 不再定位账号，同样写渠道存储。
func TestSetDeviceTokenAccountEndpointIgnoresUID(t *testing.T) {
	h, st := newDeviceTokenHandler(t)
	rec := putDeviceToken(t, h, "/settings/device-token/accounts/u1", `{"token":"v3:xyz"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if got, _ := st.Valid(); got != "v3:xyz" {
		t.Fatalf("token = %q", got)
	}
}
