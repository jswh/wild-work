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
	"wild-work/internal/upstream"
	"wild-work/internal/workbuddyai"
)

// newChannelTokenHandler 装配 workbuddy（CN）+ workbuddyai（Intl）双渠道 handler，
// upstream 客户端带渠道级 DevToken 存储。
func newChannelTokenHandler(t *testing.T) (*Handler, map[string]*devtoken.Store) {
	t.Helper()
	stores := map[string]*devtoken.Store{
		"workbuddy":   devtoken.NewStore(""),
		"workbuddyai": devtoken.NewStore(""),
	}
	h := NewHandler(Config{
		Runtimes: map[provider.Kind]*Runtime{
			provider.WorkBuddy:   {Kind: provider.WorkBuddy, Upstream: upstream.New()},
			provider.WorkBuddyAI: {Kind: provider.WorkBuddyAI, Upstream: workbuddyai.New()},
		},
		APIKey: "k", HardCooldown: time.Hour, SoftCooldown: time.Minute,
		ErrThreshold: 1, ErrCooldown: time.Minute,
	})
	wb := h.getRuntime(provider.WorkBuddy).Upstream.(*upstream.Client)
	wb.DevToken = stores["workbuddy"]
	wba := h.getRuntime(provider.WorkBuddyAI).Upstream.(*workbuddyai.Client)
	wba.DevToken = stores["workbuddyai"]
	return h, stores
}

func reqWithKey(t *testing.T, h *Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer k")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// TestDeviceTokenSetBothChannels 两渠道都能各自写入渠道级存储。
func TestDeviceTokenSetBothChannels(t *testing.T) {
	h, stores := newChannelTokenHandler(t)
	for ch, st := range stores {
		rec := reqWithKey(t, h, http.MethodPut, "/api/device/token", `{"channel":"`+ch+`","token":"v3:`+ch+`"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d body=%s", ch, rec.Code, rec.Body.String())
		}
		var out struct {
			Channel   string `json:"channel"`
			TTL       int    `json:"ttl"`
			ExpiresAt int64  `json:"expires_at"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.Channel != ch || out.TTL != 600 || out.ExpiresAt == 0 {
			t.Fatalf("%s: unexpected response %+v", ch, out)
		}
		if got, exp := st.Valid(); got != "v3:"+ch || exp != out.ExpiresAt {
			t.Fatalf("%s: store token = %q exp=%d", ch, got, exp)
		}
	}
}

// TestDeviceTokenStatusEndpoint GET 返回到期时刻；过期后归 0。
func TestDeviceTokenStatusEndpoint(t *testing.T) {
	h, stores := newChannelTokenHandler(t)
	exp := time.Now().Add(time.Minute).Unix()
	stores["workbuddy"].Set("v3:abc", exp)

	rec := reqWithKey(t, h, http.MethodGet, "/api/device/token?channel=workbuddy", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		Channel        string `json:"channel"`
		TokenExpiresAt int64  `json:"token_expires_at"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Channel != "workbuddy" || out.TokenExpiresAt != exp {
		t.Fatalf("unexpected status: %+v", out)
	}

	// 过期后归 0
	stores["workbuddy"].Set("v3:abc", time.Now().Add(-time.Second).Unix())
	rec = reqWithKey(t, h, http.MethodGet, "/api/device/token?channel=workbuddy", "")
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out.TokenExpiresAt != 0 {
		t.Fatalf("expired status = %d, want 0", out.TokenExpiresAt)
	}
}

// TestDeviceTokenUIDIgnoredAndValidation uid 字段被忽略（渠道级）；D3 校验仍生效。
func TestDeviceTokenUIDIgnoredAndValidation(t *testing.T) {
	h, stores := newChannelTokenHandler(t)
	// uid 旧字段带上也照收（渠道级忽略）
	rec := reqWithKey(t, h, http.MethodPut, "/api/device/token", `{"channel":"workbuddy","uid":"ghost","token":"v3:abc"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if got, _ := stores["workbuddy"].Valid(); got != "v3:abc" {
		t.Fatalf("token = %q", got)
	}
	// 非可见 ASCII
	rec = reqWithKey(t, h, http.MethodPut, "/api/device/token", `{"channel":"workbuddy","token":"a\tb"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("D3 violation status = %d", rec.Code)
	}
}

// TestDeviceTokenInvalidChannel 未知渠道 ⇒ 400。
func TestDeviceTokenInvalidChannel(t *testing.T) {
	h, _ := newChannelTokenHandler(t)
	if rec := reqWithKey(t, h, http.MethodPut, "/api/device/token", `{"channel":"traework","token":"v3:a"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d", rec.Code)
	}
	if rec := reqWithKey(t, h, http.MethodGet, "/api/device/token?channel=traework", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("status GET = %d", rec.Code)
	}
}

// TestDeviceTokenTTLDefaultAndCap ttl 缺省 600、上限 3600。
func TestDeviceTokenTTLDefaultAndCap(t *testing.T) {
	h, stores := newChannelTokenHandler(t)
	rec := reqWithKey(t, h, http.MethodPut, "/api/device/token", `{"channel":"workbuddy","token":"v3:a"}`)
	var out struct {
		ExpiresAt int64 `json:"expires_at"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if want := time.Now().Add(600 * time.Second).Unix(); out.ExpiresAt < want-2 || out.ExpiresAt > want+2 {
		t.Fatalf("default ttl expires_at = %d, want ~%d", out.ExpiresAt, want)
	}
	rec = reqWithKey(t, h, http.MethodPut, "/api/device/token", `{"channel":"workbuddy","token":"v3:a","ttl_seconds":99999}`)
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if want := time.Now().Add(3600 * time.Second).Unix(); out.ExpiresAt < want-2 || out.ExpiresAt > want+2 {
		t.Fatalf("capped ttl expires_at = %d, want ~%d", out.ExpiresAt, want)
	}
	_ = stores
}

// TestDeviceTokenRequiresAuth 无 API Key ⇒ 401。
func TestDeviceTokenRequiresAuth(t *testing.T) {
	h, _ := newChannelTokenHandler(t)
	req := httptest.NewRequest(http.MethodPut, "/api/device/token", strings.NewReader(`{"channel":"workbuddy","token":"v3:a"}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}
