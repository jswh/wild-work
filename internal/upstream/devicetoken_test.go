package upstream

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"wild-work/internal/auth"
	"wild-work/internal/provider"
)

func expStr(t time.Time) string { return strconv.FormatInt(t.Unix(), 10) }

// TestDeviceTokenOfExpiry 过期 token 必须按「缺 token」处理（返回空）。
func TestDeviceTokenOfExpiry(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name  string
		extra map[string]string
		want  string
	}{
		{"无 token", map[string]string{}, ""},
		{"有 token 无过期信息", map[string]string{ExtraDeviceToken: "v3:abc"}, "v3:abc"},
		{"未过期", map[string]string{ExtraDeviceToken: "v3:abc", ExtraDeviceTokenExpiresAt: expStr(now.Add(5 * time.Minute))}, "v3:abc"},
		{"已过期", map[string]string{ExtraDeviceToken: "v3:abc", ExtraDeviceTokenExpiresAt: expStr(now.Add(-time.Minute))}, ""},
		{"过期时间脏数据", map[string]string{ExtraDeviceToken: "v3:abc", ExtraDeviceTokenExpiresAt: "not-a-number"}, "v3:abc"},
	}
	for _, c := range cases {
		a := &auth.Auth{UID: "u1", Extra: c.extra}
		if got := deviceTokenOf(a); got != c.want {
			t.Fatalf("%s: deviceTokenOf = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestChatStreamRequiresDeviceToken 缺 token 时不发请求，返回 ErrChannelUnavailable。
func TestChatStreamRequiresDeviceToken(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := &Client{ChatBaseCN: srv.URL, HTTP: srv.Client(), IdleTimeout: 0}
	a := &auth.Auth{UID: "u1", AccessToken: "tok"}

	rc, _, _, err := c.ChatStream(a, []byte("{}"))
	if rc != nil {
		rc.Close()
	}
	assertChannelUnavailable(t, err)
	if got := atomic.LoadInt32(&hits); got != 0 {
		t.Fatalf("request must not be sent without device token; hits=%d", got)
	}
}

// TestChatStreamExpiredTokenRefuses 过期 token 不得发请求（渠道级不可用）。
func TestChatStreamExpiredTokenRefuses(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := &Client{ChatBaseCN: srv.URL, HTTP: srv.Client(), IdleTimeout: 0}
	a := &auth.Auth{UID: "u1", AccessToken: "tok", Extra: map[string]string{
		ExtraDeviceToken:          "v3:abc",
		ExtraDeviceTokenExpiresAt: expStr(time.Now().Add(-time.Minute)),
	}}

	rc, _, _, err := c.ChatStream(a, []byte("{}"))
	if rc != nil {
		rc.Close()
	}
	assertChannelUnavailable(t, err)
	if got := atomic.LoadInt32(&hits); got != 0 {
		t.Fatalf("request must not be sent with expired token; hits=%d", got)
	}
}

// TestChatStreamGateDisabledAllowsTokenless 急停开关：DeviceTokenGateDisabled 时缺
// token 也照发（不带 X-Device-Token 头，回退闸门前的旧行为）。
func TestChatStreamGateDisabledAllowsTokenless(t *testing.T) {
	hdrCh := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hdrCh <- r.Header.Get("X-Device-Token")
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	c := &Client{ChatBaseCN: srv.URL, HTTP: srv.Client(), IdleTimeout: 0, DeviceTokenGateDisabled: true}
	a := &auth.Auth{UID: "u1", AccessToken: "tok"}

	rc, _, _, err := c.ChatStream(a, []byte("{}"))
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	if rc != nil {
		rc.Close()
	}
	if got := <-hdrCh; got != "" {
		t.Fatalf("tokenless chat must not carry X-Device-Token; got %q", got)
	}
}

// TestRefreshHeadersCarriesDeviceToken refresh 请求按调用方传入携带 X-Device-Token。
func TestRefreshHeadersCarriesDeviceToken(t *testing.T) {
	req, _ := http.NewRequest(http.MethodPost, "https://chat.example/v2/plugin/auth/token/refresh", nil)
	RefreshHeaders(req, &auth.Auth{Kind: "workbuddy", RefreshToken: "rt", UID: "u1"}, "v3:abc")
	if got := req.Header.Get("X-Device-Token"); got != "v3:abc" {
		t.Fatalf("refresh must carry X-Device-Token; got %q", got)
	}

	req2, _ := http.NewRequest(http.MethodPost, "https://chat.example/v2/plugin/auth/token/refresh", nil)
	RefreshHeaders(req2, &auth.Auth{Kind: "workbuddy", RefreshToken: "rt", UID: "u1"}, "")
	if got := req2.Header.Get("X-Device-Token"); got != "" {
		t.Fatalf("refresh without token must not carry header; got %q", got)
	}
}

// TestChatStreamSendsDeviceToken 有有效 token 时请求携带 X-Device-Token。
func TestChatStreamSendsDeviceToken(t *testing.T) {
	hdrCh := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hdrCh <- r.Header.Get("X-Device-Token")
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	c := &Client{ChatBaseCN: srv.URL, HTTP: srv.Client(), IdleTimeout: 0}
	a := &auth.Auth{UID: "u1", AccessToken: "tok", Extra: map[string]string{
		ExtraDeviceToken:          "v3:abc",
		ExtraDeviceTokenExpiresAt: expStr(time.Now().Add(5 * time.Minute)),
	}}

	rc, status, _, err := c.ChatStream(a, []byte("{}"))
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	if rc != nil {
		rc.Close()
	}
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	if got := <-hdrCh; got != "v3:abc" {
		t.Fatalf("X-Device-Token = %q, want v3:abc", got)
	}
}

// TestChatStream12153ClassifiedSessionDead 端到端：12153 上游响应经 ChatStream 后仍归登录态失效。
func TestChatStream12153ClassifiedSessionDead(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":12153,"msg":"Offline user session not found"}`))
	}))
	defer srv.Close()

	c := &Client{ChatBaseCN: srv.URL, HTTP: srv.Client(), IdleTimeout: 0}
	a := &auth.Auth{UID: "u1", AccessToken: "tok", Extra: map[string]string{ExtraDeviceToken: "v3:abc"}}
	rc, status, respBody, err := c.ChatStream(a, []byte("{}"))
	if rc != nil {
		rc.Close()
	}
	if err != nil {
		t.Fatalf("ChatStream transport error: %v", err)
	}
	if status != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", status)
	}
	if got := Classify(status, string(respBody)); got != ErrSessionDead {
		t.Fatalf("Classify = %v, want ErrSessionDead", got)
	}
}

// TestChatHeadersInjectsDeviceToken 校验 ChatHeaders 按 token 有无设置头。
func TestChatHeadersInjectsDeviceToken(t *testing.T) {
	withTok := &auth.Auth{UID: "u1", AccessToken: "tok", Extra: map[string]string{ExtraDeviceToken: "v3:xyz"}}
	req, _ := http.NewRequest(http.MethodPost, "http://example/", nil)
	ChatHeaders(req, withTok, "", "")
	if got := req.Header.Get("X-Device-Token"); got != "v3:xyz" {
		t.Fatalf("X-Device-Token = %q, want v3:xyz", got)
	}

	noTok := &auth.Auth{UID: "u1", AccessToken: "tok"}
	req2, _ := http.NewRequest(http.MethodPost, "http://example/", nil)
	ChatHeaders(req2, noTok, "", "")
	if got := req2.Header.Get("X-Device-Token"); got != "" {
		t.Fatalf("X-Device-Token should be absent, got %q", got)
	}
}

// TestClassify12153SessionDead 回归：12153 仍归 ErrSessionDead。
func TestClassify12153SessionDead(t *testing.T) {
	cases := []struct {
		status int
		body   string
	}{
		{http.StatusUnauthorized, `{"code":12153,"msg":"Offline user session not found"}`},
		{http.StatusBadRequest, `{"code":12153,"msg":"Offline user session not found"}`},
		{http.StatusInternalServerError, `12153 session dead`},
	}
	for _, c := range cases {
		if got := Classify(c.status, c.body); got != ErrSessionDead {
			t.Fatalf("Classify(%d, %q) = %v, want ErrSessionDead", c.status, c.body, got)
		}
	}
}

func assertChannelUnavailable(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var pe *provider.Error
	if !errors.As(err, &pe) || pe.Kind != provider.ErrChannelUnavailable {
		t.Fatalf("expected ErrChannelUnavailable, got %v", err)
	}
}
