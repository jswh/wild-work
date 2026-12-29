package workbuddyai

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"wild-work/internal/auth"
	"wild-work/internal/devtoken"
	"wild-work/internal/provider"
)

// testTokenStore 返回带一条长期有效渠道 token 的存储（测试用）。
func testTokenStore() *devtoken.Store {
	st := devtoken.NewStore("")
	_ = st.Set("v3:abc", time.Now().Add(time.Hour).Unix())
	return st
}

// TestChatStreamOnceExpiredTokenRefuses 过期/缺失 token 时不得发请求（渠道级不可用）。
//
// 背景：device token 有效期只有 5–10 分钟。过期值若照发，上游可能按
// 「无有效设备证明」处置（风险：账号 refresh token 被吊销、12153 需重登）。
func TestChatStreamOnceExpiredTokenRefuses(t *testing.T) {
	st := devtoken.NewStore("")
	_ = st.Set("v3:abc", time.Now().Add(-time.Minute).Unix())
	a := &auth.Auth{UID: "u1", AccessToken: "tok"}
	c := &Client{Base: "http://127.0.0.1:1", HTTP: http.DefaultClient, DevToken: st}
	_, _, _, err := c.chatStreamOnce(a, []byte("{}"), "c1", "t1")
	if err == nil {
		t.Fatal("expected error for expired device token")
	}
	var pe *provider.Error
	if !errors.As(err, &pe) || pe.Kind != provider.ErrChannelUnavailable {
		t.Fatalf("expected ErrChannelUnavailable, got %v", err)
	}
}

// TestChatStreamOnceMissingTokenRefuses 未接线 DevToken ⇒ 视为无 token，拒发。
func TestChatStreamOnceMissingTokenRefuses(t *testing.T) {
	a := &auth.Auth{UID: "u1", AccessToken: "tok"}
	c := &Client{Base: "http://127.0.0.1:1", HTTP: http.DefaultClient}
	_, _, _, err := c.chatStreamOnce(a, []byte("{}"), "c1", "t1")
	var pe *provider.Error
	if !errors.As(err, &pe) || pe.Kind != provider.ErrChannelUnavailable {
		t.Fatalf("expected ErrChannelUnavailable, got %v", err)
	}
}
