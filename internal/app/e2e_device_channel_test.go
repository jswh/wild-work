// e2e_device_channel_test.go 渠道级设备令牌（owner 12-30 令）的 ww 侧整机线：
// 真 server.Handler（真路由 + withAuth）+ 真 TCP 端口
// → 真渠道客户端（CN `internal/upstream` / Intl `internal/workbuddyai`，基址注入假上游）
// → 假上游 httptest 记录出站请求（X-Device-Token 只有出站侧能取证）。
//
// 覆盖面：
//   US1 渠道级推送（PUT /api/device/token，无 uid）→ 落该渠道 DevToken 存储
//   US2 chat 出站带 X-Device-Token（CN 与 Intl 同口径）
//   US3 缺/过期 token → 渠道级不可用（降级链口径，不罚号）
//   US4 D3 形态校验（单行可见 ASCII + ≤128KiB）与拒绝不落盘
//   US5 旧 /settings/device-token 端点同写 workbuddyai 渠道存储（调用方无感）
//   US6 GET /api/device/token 状态查询（客户端续签判据）
//
// 不打真上游：两条渠道所有上游基址都指向假上游，凭据是假 token（AGENTS §0.1）。
package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wild-work/internal/auth"
	"wild-work/internal/devtoken"
	"wild-work/internal/pool"
	"wild-work/internal/provider"
	"wild-work/internal/server"
	"wild-work/internal/upstream"
	"wild-work/internal/workbuddyai"
)

// dchFake 假上游：记录 chat 出站路径与 X-Device-Token。
type dchFake struct {
	srv  *httptest.Server
	mu   sync.Mutex
	seen map[string][]string // path → X-Device-Token 值（可为空串）
}

func newDchFake(t *testing.T) *dchFake {
	t.Helper()
	f := &dchFake{seen: map[string][]string{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.seen[r.URL.Path] = append(f.seen[r.URL.Path], r.Header.Get("X-Device-Token"))
		f.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *dchFake) tokensFor(path string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.seen[path]...)
}

// dchEnv 一台按渠道装配的真 handler + 渠道级 DevToken 存储句柄。
type dchEnv struct {
	t          *testing.T
	handler    *server.Handler
	base       string
	apiKey     string
	cnStore    *devtoken.Store
	intlStore  *devtoken.Store
	cnClient   *upstream.Client
	intlClient *workbuddyai.Client
	cnPool     *pool.Pool
	fake       *dchFake
}

func newDchEnv(t *testing.T) *dchEnv {
	t.Helper()
	fake := newDchFake(t)
	dir := t.TempDir()

	// CN 账号：基址注入假上游（chat 请求会打到 fake）。
	cnUp := upstream.New()
	cnUp.ChatBaseCN = fake.srv.URL
	cnUp.BillingBaseCN = fake.srv.URL
	cnUp.DevToken = devtoken.NewStore(filepath.Join(dir, "device-token-workbuddy.json"))
	cnPool := pool.New(filepath.Join(dir, "state-workbuddy.json"))
	addDchAccount(t, cnPool, dir, "workbuddy", "cn-1")

	// Intl 账号：workbuddyai 客户端只有 Base 一个基址。
	intlUp := workbuddyai.New()
	intlUp.Base = fake.srv.URL
	intlUp.DevToken = devtoken.NewStore(filepath.Join(dir, "device-token-workbuddyai.json"))
	intlPool := pool.New(filepath.Join(dir, "state-workbuddyai.json"))
	addDchAccount(t, intlPool, dir, "workbuddyai", "ai-1")

	const apiKey = "test-key"
	env := &dchEnv{
		t: t, apiKey: apiKey, fake: fake,
		cnStore: cnUp.DevToken, intlStore: intlUp.DevToken,
		cnClient: cnUp, intlClient: intlUp, cnPool: cnPool,
	}
	env.handler = server.NewHandler(server.Config{
		Runtimes: map[provider.Kind]*server.Runtime{
			provider.WorkBuddy:   {Kind: provider.WorkBuddy, Pool: cnPool, Upstream: cnUp, StaticModels: server.WorkBuddyStaticModels()},
			provider.WorkBuddyAI: {Kind: provider.WorkBuddyAI, Pool: intlPool, Upstream: intlUp, StaticModels: workbuddyai.StaticModels()},
		},
		APIKey:            apiKey,
		HardCooldown:      time.Hour,
		SoftCooldown:      time.Minute,
		ErrThreshold:      3,
		ErrCooldown:       time.Minute,
		MaxRequestBody:    128 << 20,
		StickyMaxRequests: 50,
	})
	srv := httptest.NewServer(env.handler)
	t.Cleanup(srv.Close)
	env.base = srv.URL
	return env
}

func addDchAccount(t *testing.T, p *pool.Pool, dir, channel, uid string) {
	t.Helper()
	a := &auth.Auth{
		Kind: channel, UID: uid, Nickname: "n-" + uid,
		AccessToken: "at-" + uid, RefreshToken: "rt-" + uid,
		ExpiresAt: time.Now().Add(time.Hour).Unix(),
		Extra:     map[string]string{},
	}
	if channel == "workbuddyai" {
		a.Domain = "www.workbuddy.ai"
	}
	p.Add(a)
}

// putToken 用渠道级端点推 token。
func (e *dchEnv) putToken(channel, body string) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/api/device/token", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+e.apiKey)
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return rec
}

// chat 对渠道发起一次最小 chat 请求，返回状态码。
func (e *dchEnv) chat(model string) int {
	e.t.Helper()
	body := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}],"stream":true}`, model)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+e.apiKey)
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return rec.Code
}

// TestE2E_DeviceChannelTokenEndToEnd 渠道级 token 推送 → chat 出站带 token（CN+Intl）。
func TestE2E_DeviceChannelTokenEndToEnd(t *testing.T) {
	env := newDchEnv(t)

	// 未推 token：两渠道 chat 都渠道级不可用（503，走降级链口径）。
	if code := env.chat("workbuddy/hy4flash"); code != http.StatusServiceUnavailable {
		t.Fatalf("CN no-token chat = %d, want 503", code)
	}
	if code := env.chat("workbuddyai/glm-5"); code != http.StatusServiceUnavailable {
		t.Fatalf("Intl no-token chat = %d, want 503", code)
	}

	// 推渠道级 token：无 uid 字段。
	rec := env.putToken("workbuddy", `{"channel":"workbuddy","token":"v3:cn-real","ttl_seconds":600}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("CN push = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = env.putToken("workbuddyai", `{"channel":"workbuddyai","token":"v3:intl-real"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("Intl push = %d body=%s", rec.Code, rec.Body.String())
	}

	// chat 出站携带渠道 token。
	if code := env.chat("workbuddy/hy4flash"); code != http.StatusOK {
		t.Fatalf("CN chat = %d", code)
	}
	if code := env.chat("workbuddyai/glm-5"); code != http.StatusOK {
		t.Fatalf("Intl chat = %d", code)
	}
	// CN 与 Intl 共用一台 fake（同路径），取第一条 CN 会话的 token 断言；
	// 两条渠道都应带各自渠道 token。
	toks := env.fake.tokensFor("/v2/chat/completions")
	if len(toks) != 2 || toks[0] != "v3:cn-real" || toks[1] != "v3:intl-real" {
		t.Fatalf("outbound tokens = %v, want [v3:cn-real v3:intl-real]", toks)
	}
}

// TestE2E_DeviceChannelStatusAndLegacyEndpoint 状态查询 + 旧端点同写渠道存储。
func TestE2E_DeviceChannelStatusAndLegacyEndpoint(t *testing.T) {
	env := newDchEnv(t)

	// 旧全局端点：写 workbuddyai 渠道存储。
	req := httptest.NewRequest(http.MethodPut, "/settings/device-token", strings.NewReader(`{"token":"v3:intl-legacy"}`))
	req.Header.Set("Authorization", "Bearer "+env.apiKey)
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("legacy push = %d body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		Channel   string `json:"channel"`
		ExpiresAt int64  `json:"expires_at"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out.Channel != "workbuddyai" || out.ExpiresAt == 0 {
		t.Fatalf("legacy response = %+v", out)
	}
	if got, exp := env.intlStore.Valid(); got != "v3:intl-legacy" || exp != out.ExpiresAt {
		t.Fatalf("intl store = %q exp=%d", got, exp)
	}

	// 状态查询：workbuddy 无 token ⇒ 0；workbuddyai 有 ⇒ >0。
	for ch, want := range map[string]int64{"workbuddy": 0, "workbuddyai": out.ExpiresAt} {
		req := httptest.NewRequest(http.MethodGet, "/api/device/token?channel="+ch, nil)
		req.Header.Set("Authorization", "Bearer "+env.apiKey)
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d", ch, rec.Code)
		}
		var st struct {
			Channel        string `json:"channel"`
			TokenExpiresAt int64  `json:"token_expires_at"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &st)
		if st.Channel != ch || st.TokenExpiresAt != want {
			t.Fatalf("%s status = %+v", ch, st)
		}
	}
}

// TestE2E_DeviceChannelD3Rejected 形态违规 token ⇒ 400 且不落盘。
func TestE2E_DeviceChannelD3Rejected(t *testing.T) {
	env := newDchEnv(t)
	rec := env.putToken("workbuddy", `{"channel":"workbuddy","token":"bad token with spaces"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if got, _ := env.cnStore.Valid(); got != "" {
		t.Fatalf("rejected token must not persist, got %q", got)
	}
}
