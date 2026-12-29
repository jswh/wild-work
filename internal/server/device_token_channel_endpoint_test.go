package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"wild-work/internal/provider"
)

func putChannelToken(t *testing.T, h *Handler, body string, withAuth bool) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/api/device/token", strings.NewReader(body))
	if withAuth {
		req.Header.Set("Authorization", "Bearer k")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

type tokenResp struct {
	Updated   int   `json:"updated"`
	TTL       int   `json:"ttl"`
	ExpiresAt int64 `json:"expires_at"`
}

// TestDeviceTokenSetBothChannels 合法请求写两渠道各自账号 + 落盘 + 热生效。
func TestDeviceTokenSetBothChannels(t *testing.T) {
	h, _ := newDeviceTargetsHandler(t)
	rec := putChannelToken(t, h, `{"channel":"workbuddy","uid":"u1","token":"v3:abc","ttl_seconds":600}`, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out tokenResp
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Updated != 1 || out.TTL != 600 || out.ExpiresAt == 0 {
		t.Fatalf("unexpected response: %+v", out)
	}
	// 热生效 + 落盘
	acct := h.getRuntime(provider.WorkBuddy).Pool.AuthByUID("u1")
	if got := acct.ExtraSnapshot("device_token")["device_token"]; got != "v3:abc" {
		t.Fatalf("in-memory token = %q", got)
	}
	raw, err := os.ReadFile(acct.FilePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "v3:abc") || !strings.Contains(string(raw), "device_token_expires_at") {
		t.Fatalf("token not persisted: %s", raw)
	}
	// Intl 渠道同理
	if rec := putChannelToken(t, h, `{"channel":"workbuddyai","uid":"u2","token":"v3:intl"}`, true); rec.Code != http.StatusOK {
		t.Fatalf("intl status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := h.getRuntime(provider.WorkBuddyAI).Pool.AuthByUID("u2").ExtraSnapshot("device_token")["device_token"]; got != "v3:intl" {
		t.Fatalf("intl in-memory token = %q", got)
	}
}

// TestDeviceTokenInvalidChannel 非法 channel ⇒ 400。
func TestDeviceTokenInvalidChannel(t *testing.T) {
	h, _ := newDeviceTargetsHandler(t)
	if rec := putChannelToken(t, h, `{"channel":"bogus","uid":"u1","token":"v3:abc"}`, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("status=%d, want 400", rec.Code)
	}
	if got := h.getRuntime(provider.WorkBuddy).Pool.AuthByUID("u1").ExtraSnapshot("device_token")["device_token"]; got != "" {
		t.Fatalf("invalid channel persisted a token: %q", got)
	}
}

// TestDeviceTokenUIDNotInChannel uid 存在但不属于该渠道 / 不存在 ⇒ 400。
func TestDeviceTokenUIDNotInChannel(t *testing.T) {
	h, _ := newDeviceTargetsHandler(t)
	// u2 属于 workbuddyai，用 workbuddy 发 ⇒ 400
	if rec := putChannelToken(t, h, `{"channel":"workbuddy","uid":"u2","token":"v3:abc"}`, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("cross-channel uid status=%d, want 400", rec.Code)
	}
	if rec := putChannelToken(t, h, `{"channel":"workbuddy","uid":"nope","token":"v3:abc"}`, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown uid status=%d, want 400", rec.Code)
	}
	if got := h.getRuntime(provider.WorkBuddy).Pool.AuthByUID("u1").ExtraSnapshot("device_token")["device_token"]; got != "" {
		t.Fatalf("cross-channel reject persisted a token: %q", got)
	}
}

// TestDeviceTokenFormValidation D3：空格/换行/超长/空被拒；非 v3: 前缀照收。
func TestDeviceTokenFormValidation(t *testing.T) {
	h, _ := newDeviceTargetsHandler(t)
	bad := []struct{ name, body string }{
		{"space", `{"channel":"workbuddy","uid":"u1","token":"v3:ab c"}`},
		{"newline", "{\"channel\":\"workbuddy\",\"uid\":\"u1\",\"token\":\"v3:ab\\nc\"}"},
		{"tab", "{\"channel\":\"workbuddy\",\"uid\":\"u1\",\"token\":\"v3:ab\\tc\"}"},
		{"del", "{\"channel\":\"workbuddy\",\"uid\":\"u1\",\"token\":\"v3:ab\u007fc\"}"},
		{"nonascii", `{"channel":"workbuddy","uid":"u1","token":"v3:abé"}`},
		{"empty", `{"channel":"workbuddy","uid":"u1","token":""}`},
	}
	for _, c := range bad {
		if rec := putChannelToken(t, h, c.body, true); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status=%d, want 400", c.name, rec.Code)
		}
	}
	// 超长（131073 字节）
	long := strings.Repeat("a", 131073)
	if rec := putChannelToken(t, h, `{"channel":"workbuddy","uid":"u1","token":"`+long+`"}`, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("too long status=%d, want 400", rec.Code)
	}
	// 恰好 131072 字节应接受（上限含）。
	exact := strings.Repeat("a", 131072)
	if rec := putChannelToken(t, h, `{"channel":"workbuddy","uid":"u1","token":"`+exact+`"}`, true); rec.Code != http.StatusOK {
		t.Fatalf("exactly-max status=%d, want 200", rec.Code)
	}
	// 非 v3: 前缀仍可入（字符+长度决定收放）
	if rec := putChannelToken(t, h, `{"channel":"workbuddy","uid":"u1","token":"plain-token-123"}`, true); rec.Code != http.StatusOK {
		t.Fatalf("non-v3 status=%d, want 200", rec.Code)
	}
}

// TestDeviceTokenRejectDoesNotPersist 被拒请求不落盘（用干净账号断言）。
func TestDeviceTokenRejectDoesNotPersist(t *testing.T) {
	h, _ := newDeviceTargetsHandler(t)
	// u1 初始无 token
	if rec := putChannelToken(t, h, `{"channel":"workbuddy","uid":"u1","token":"bad token"}`, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("status=%d, want 400", rec.Code)
	}
	acct := h.getRuntime(provider.WorkBuddy).Pool.AuthByUID("u1")
	if got := acct.ExtraSnapshot("device_token")["device_token"]; got != "" {
		t.Fatalf("rejected token persisted: %q", got)
	}
}

// TestDeviceTokenTTLDefaultAndCap ttl 缺省 600、超长夹到 3600。
func TestDeviceTokenTTLDefaultAndCap(t *testing.T) {
	h, _ := newDeviceTargetsHandler(t)
	rec := putChannelToken(t, h, `{"channel":"workbuddy","uid":"u1","token":"v3:a"}`, true)
	var out tokenResp
	json.Unmarshal(rec.Body.Bytes(), &out)
	if out.TTL != 600 {
		t.Fatalf("default ttl=%d, want 600", out.TTL)
	}
	rec = putChannelToken(t, h, `{"channel":"workbuddy","uid":"u1","token":"v3:a","ttl_seconds":99999}`, true)
	json.Unmarshal(rec.Body.Bytes(), &out)
	if out.TTL != 3600 {
		t.Fatalf("capped ttl=%d, want 3600", out.TTL)
	}
}

// TestDeviceTokenRequiresAuth 无 API Key ⇒ 401。
func TestDeviceTokenRequiresAuth(t *testing.T) {
	h, _ := newDeviceTargetsHandler(t)
	if rec := putChannelToken(t, h, `{"channel":"workbuddy","uid":"u1","token":"v3:a"}`, false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d, want 401", rec.Code)
	}
}

// TestLegacyDeviceTokenEndpointUnchanged 旧端点仍只作用 Intl 且不做 D3 校验（内部空格也收）。
func TestLegacyDeviceTokenEndpointUnchanged(t *testing.T) {
	h, _ := newDeviceTargetsHandler(t)
	// 旧端点无 channel：作用 WorkBuddyAI 全账号；token 含空格也接受（向后兼容）。
	req := httptest.NewRequest(http.MethodPut, "/settings/device-token", strings.NewReader(`{"token":"legacy tok","ttl_seconds":600}`))
	req.Header.Set("Authorization", "Bearer k")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("legacy status=%d body=%s", rec.Code, rec.Body.String())
	}
	// 旧端点应写入 Intl 账号（u2）。
	if got := h.getRuntime(provider.WorkBuddyAI).Pool.AuthByUID("u2").ExtraSnapshot("device_token")["device_token"]; got != "legacy tok" {
		t.Fatalf("legacy endpoint did not write Intl account: %q", got)
	}
	// 旧端点只动 Intl：workbuddy u1 不应被写入。
	if got := h.getRuntime(provider.WorkBuddy).Pool.AuthByUID("u1").ExtraSnapshot("device_token")["device_token"]; got != "" {
		t.Fatalf("legacy endpoint touched CN account: %q", got)
	}
}
