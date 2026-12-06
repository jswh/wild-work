package server

// 工单 25 回归（owner 2026-12-06 令）：loomy 渠道 502/503 重试耗尽 ⇒ 整条渠道停用 3 分钟。
//
// loomy 客户端在 ChatStream 内部按「固定隔 1s × 最多 5 次重试」消化瞬时 502/503；
// 能逃到 handler 的 502/503 必然是重试耗尽（loomy.ChatStream 契约不变量）。
// handler 此时应把该池全部账号软冷却 3 分钟：窗口内后续请求在挑号阶段即被跳过，
// 由入口降级链顶替（本文件的用例未配置备胎，故断言 503 no_healthy_account 且
// 上游零调用 —— 「期间请求不落到该渠道」）。非 loomy 渠道的 5xx 行为不变。

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"wild-work/internal/auth"
	"wild-work/internal/pool"
	"wild-work/internal/provider"
)

// newBreakerTestHandler 建一个双账号渠道（kind 可为 loomy 或 glm）+ 假上游。
func newBreakerTestHandler(t *testing.T, kind provider.Kind, up *kindedUpstream) (*Handler, *pool.Pool) {
	t.Helper()
	p := pool.New(t.TempDir() + "/state.json")
	p.Add(&auth.Auth{Kind: kind.String(), AccessToken: "at-A", ExpiresAt: 4102444800, UID: "brk-A"})
	p.Add(&auth.Auth{Kind: kind.String(), AccessToken: "at-B", ExpiresAt: 4102444800, UID: "brk-B"})
	// A 积分更高保证首挑确定性（pool.PickExcluding 遍历 map 顺序随机）
	p.SetCreditDetail("brk-A", 1000, 0, 0, time.Time{})
	p.SetCreditDetail("brk-B", 500, 0, 0, time.Time{})
	h := NewHandler(Config{
		Runtimes: map[provider.Kind]*Runtime{
			kind: {Kind: kind, Pool: p, Upstream: up,
				StaticModels: []provider.ModelInfo{{ID: "m"}}},
		},
		APIKey:       "",
		HardCooldown: time.Minute,
		SoftCooldown: time.Minute,
		ErrThreshold: 3,
		ErrCooldown:  time.Minute,
	})
	return h, p
}

func breakerRequest(model string) *http.Request {
	return httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"`+model+`","messages":[{"role":"user","content":"hi"}],"stream":false}`))
}

// TestLoomyBreakerOpensOn502Exhaustion 判据 1：loomy 渠道收到 502（= 客户端内重试已耗尽）
// ⇒ 全池账号冷却 ≈3 分钟，本次请求仍透传上游原文（502）。
func TestLoomyBreakerOpensOn502Exhaustion(t *testing.T) {
	up := &kindedUpstream{
		status: http.StatusBadGateway,
		kind:   provider.ErrServer,
		body:   `{"message":"bad gateway"}`,
	}
	h, p := newBreakerTestHandler(t, provider.Loomy, up)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, breakerRequest("loomy/m"))

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("状态码 = %d, want 502（耗尽请求本身仍透传上游原文）\n响应: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "bad gateway") {
		t.Fatalf("应透传上游原文，实际: %s", rec.Body.String())
	}
	// 全池账号都被熔断冷却
	for _, st := range p.List() {
		if !st.Cooling {
			t.Fatalf("账号 %s 未进入冷却", st.UID)
		}
		until := time.Until(st.Until)
		if until <= 2*time.Minute || until > 3*time.Minute+time.Second {
			t.Fatalf("账号 %s 冷却剩余 %v, want ≈3 分钟", st.UID, until.Round(time.Second))
		}
		if !strings.Contains(st.Reason, "熔断") {
			t.Fatalf("账号 %s 冷却原因 = %q, want 含「熔断」", st.UID, st.Reason)
		}
	}
}

// TestLoomyBreakerWindowSkipsChannel 判据 2：熔断窗口内的后续请求不落到 loomy
// （上游零调用），未配置备胎时给 503 no_healthy_account。
func TestLoomyBreakerWindowSkipsChannel(t *testing.T) {
	up := &kindedUpstream{
		status: http.StatusBadGateway,
		kind:   provider.ErrServer,
		body:   `{"message":"bad gateway"}`,
	}
	h, _ := newBreakerTestHandler(t, provider.Loomy, up)

	// 第一次请求：触发熔断
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, breakerRequest("loomy/m"))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("第一次请求状态码 = %d, want 502\n响应: %s", rec.Code, rec.Body.String())
	}
	up.mu.Lock()
	callsAfterFirst := len(up.calls)
	up.mu.Unlock()

	// 窗口内的第二次请求：挑号阶段即被跳过
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, breakerRequest("loomy/m"))
	if rec2.Code != http.StatusServiceUnavailable {
		t.Fatalf("窗口内请求状态码 = %d, want 503 no_healthy_account\n响应: %s", rec2.Code, rec2.Body.String())
	}
	if !strings.Contains(rec2.Body.String(), "no_healthy_account") {
		t.Fatalf("应为 no_healthy_account 错误码，实际: %s", rec2.Body.String())
	}
	up.mu.Lock()
	defer up.mu.Unlock()
	if len(up.calls) != callsAfterFirst {
		t.Fatalf("窗口内上游被调用了 %d 次, want 0（请求不得落到已停用渠道）", len(up.calls)-callsAfterFirst)
	}
}

// TestLoomyBreakerDoesNotTouchOtherChannels 判据 3：其他渠道的 502 行为不变
// （ErrServer 不冷却不换号直接透传），熔断只属于 loomy。
func TestLoomyBreakerDoesNotTouchOtherChannels(t *testing.T) {
	up := &kindedUpstream{
		status: http.StatusBadGateway,
		kind:   provider.ErrServer,
		body:   `{"message":"bad gateway"}`,
	}
	h, p := newBreakerTestHandler(t, provider.GLM, up)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, breakerRequest("glm/m"))

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("状态码 = %d, want 502", rec.Code)
	}
	for _, st := range p.List() {
		if st.Cooling {
			t.Fatalf("非 loomy 渠道账号 %s 不得被熔断冷却", st.UID)
		}
	}
}
