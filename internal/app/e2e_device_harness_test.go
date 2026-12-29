// e2e_device_harness_test.go workbuddy 设备指纹（spec `device-fingerprint-spec.md`）
// 的 ww 侧整机装配：真 server.Handler（真路由 + withAuth）+ 真 TCP 端口 + 真渠道客户端
// （CN `internal/upstream`、Intl `internal/workbuddyai`，上游基址注入到假上游 httptest）
// + 落盘的真 auth 文件与指纹文件。
//
// 与既有测试的分工：
//
//	deviceprofile / server 单测锁「单个函数 / 单个 handler 按契约算对」；
//	**本层**锁「跨组件装配后用户视角的行为」：
//	  ① 客户端用户（带 Bearer api_key）经真 HTTP 拿 targets：两渠道变体常量、惰性生成、
//	     落盘位置独立于 auth、重登（整文件重写 auth）后画像不变；
//	  ② 客户端回推 token：渠道化落盘 + 热生效 → **下一次对话出站**真的带上了它；
//	  ③ CN/Intl 缺 token / token 过期 → 不 502、不罚号，交降级链换备胎；
//	  ④ 上游 12153 → 账号标「需重登」且 targets 透出（不 Disable）。
//
// 为什么这里不用完整 App（对照 codearts-effort 的 App 整机）：device 这两个端点与出站
// 注入没有任何 App 级 syncer / gateway 装配面，唯一装配点是 server.NewHandler 的路由与
// Runtime 装配；真 App 还会起十个渠道调度器，本特性与之无关。故装配到 Handler + 真端口
// 即覆盖全部相关面（真路由、真鉴权、真客户端出站），且**绝不打公网**：两条渠道所有
// 上游基址都指向假上游，凭据是假 token，无调度器参与。
package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wild-work/internal/auth"
	"wild-work/internal/config"
	"wild-work/internal/pool"
	"wild-work/internal/provider"
	"wild-work/internal/server"
	"wild-work/internal/upstream"
	"wild-work/internal/workbuddyai"
)

// dfAccountSpec 描述要向某个渠道池里放一个账号（落盘 auth 文件 + 可带 Extra）。
type dfAccountSpec struct {
	UID      string
	Nickname string
	Domain   string
	Extra    map[string]string
	// ExpiresAt 0 表示「远期」（NeedsRefresh 恒假，不会触发 refresh 出站）。
	ExpiresAt int64
}

type dfEnvOptions struct {
	APIKey    string
	CN        []dfAccountSpec
	Intl      []dfAccountSpec
	Fallbacks []config.ModelFallbackRule
	CNFake    *dfFake
	IntlFake  *dfFake
	// ProfilesDir 可复用（重登场景下二次装配指向同一个目录）。
	ProfilesDir string
	StateFile   string
}

// dfEnv 一台「ww 整机」：Handler + 真端口 + 两条渠道（各一个假上游）。
type dfEnv struct {
	t       *testing.T
	dir     string
	authDir string
	profDir string
	apiKey  string

	cnFake   *dfFake
	intlFake *dfFake
	cnPool   *pool.Pool
	intlPool *pool.Pool
	cnUp     *upstream.Client
	intlUp   *workbuddyai.Client
	handler  *server.Handler
	srv      *httptest.Server
	base     string
	cli      *http.Client
}

func dfNewEnv(t *testing.T, opt dfEnvOptions) *dfEnv {
	t.Helper()
	dir := t.TempDir()
	authDir := filepath.Join(dir, "auths")
	if err := os.MkdirAll(authDir, 0o700); err != nil {
		t.Fatalf("建 auths 目录失败: %v", err)
	}
	profDir := opt.ProfilesDir
	if profDir == "" {
		profDir = filepath.Join(dir, "data")
	}
	stateFile := opt.StateFile
	if stateFile == "" {
		stateFile = filepath.Join(dir, "state.json")
	}
	apiKey := opt.APIKey
	if apiKey == "" {
		apiKey = "df-e2e-key"
	}
	cnFake := opt.CNFake
	if cnFake == nil {
		cnFake = dfNewFake(t)
	}
	intlFake := opt.IntlFake
	if intlFake == nil {
		intlFake = dfNewFake(t)
	}

	env := &dfEnv{
		t: t, dir: dir, authDir: authDir, profDir: profDir, apiKey: apiKey,
		cnFake: cnFake, intlFake: intlFake,
	}

	// 渠道客户端：所有上游基址都注入到假上游（零公网请求）。
	cnUp := upstream.New()
	cnUp.ChatBaseCN = cnFake.URL()
	cnUp.BillingBaseCN = cnFake.URL()
	cnUp.ChatBaseGlobal = cnFake.URL()
	cnUp.BillingBaseGlob = cnFake.URL()
	env.cnUp = cnUp

	intlUp := workbuddyai.New()
	intlUp.Base = intlFake.URL()
	env.intlUp = intlUp

	env.cnPool = pool.New(filepath.Join(dir, "state-workbuddy.json"))
	for _, spec := range opt.CN {
		env.cnPool.Add(dfSeedAccount(t, authDir, provider.WorkBuddy.String(), spec))
	}
	env.intlPool = pool.New(filepath.Join(dir, "state-workbuddyai.json"))
	for _, spec := range opt.Intl {
		env.intlPool.Add(dfSeedAccount(t, authDir, provider.WorkBuddyAI.String(), spec))
	}

	env.handler = server.NewHandler(server.Config{
		Runtimes: map[provider.Kind]*server.Runtime{
			provider.WorkBuddy: {
				Kind: provider.WorkBuddy, Pool: env.cnPool, Upstream: cnUp,
				StaticModels: server.WorkBuddyStaticModels(),
			},
			provider.WorkBuddyAI: {
				Kind: provider.WorkBuddyAI, Pool: env.intlPool, Upstream: intlUp,
				StaticModels: workbuddyai.StaticModels(),
			},
		},
		APIKey:            apiKey,
		DeviceProfilesDir: profDir,
		ModelFallbacks:    opt.Fallbacks,
		HardCooldown:      time.Hour,
		SoftCooldown:      time.Minute,
		ErrThreshold:      3,
		ErrCooldown:       time.Minute,
		// 与 main.go 同构的降级/鉴权口径。
		MaxRequestBody:    128 << 20,
		StickyMaxRequests: 50,
	})
	env.srv = httptest.NewServer(env.handler)
	t.Cleanup(env.srv.Close)
	env.base = env.srv.URL
	env.cli = &http.Client{Timeout: 15 * time.Second}
	return env
}

// dfSeedAccount 落一枚真实 auth 文件（走 auth.SaveAtomic）并返回带 FilePath 的 Auth。
func dfSeedAccount(t *testing.T, authDir, kind string, spec dfAccountSpec) *auth.Auth {
	t.Helper()
	exp := spec.ExpiresAt
	if exp == 0 {
		exp = time.Now().Add(30 * 24 * time.Hour).Unix()
	}
	domain := spec.Domain
	if domain == "" {
		if kind == provider.WorkBuddyAI.String() {
			domain = "www.workbuddy.ai"
		} else {
			domain = "www.codebuddy.cn"
		}
	}
	fp := filepath.Join(authDir, fmt.Sprintf("%s-%s.json", kind, spec.UID))
	a := &auth.Auth{
		Kind:         kind,
		UID:          spec.UID,
		Nickname:     spec.Nickname,
		AccessToken:  "access-" + spec.UID,
		RefreshToken: "refresh-" + spec.UID,
		ExpiresAt:    exp,
		Domain:       domain,
		Extra:        dfCloneExtra(spec.Extra),
		FilePath:     fp,
	}
	if err := a.SaveAtomic(); err != nil {
		t.Fatalf("写 auth 文件失败 %s: %v", fp, err)
	}
	return a
}

func dfCloneExtra(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// ---- HTTP 小工具（真 HTTP，走 Bearer 鉴权）----

func (e *dfEnv) do(method, path, auth string, body []byte) (int, []byte, http.Header) {
	e.t.Helper()
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, e.base+path, rdr)
	if err != nil {
		e.t.Fatalf("构造请求 %s %s 失败: %v", method, path, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := e.cli.Do(req)
	if err != nil {
		e.t.Fatalf("%s %s 失败: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatalf("读响应失败 %s %s: %v", method, path, err)
	}
	return resp.StatusCode, raw, resp.Header
}

func (e *dfEnv) bearer() string { return "Bearer " + e.apiKey }

func (e *dfEnv) getTargets(query string, withAuth bool) (int, dfTargetsResp) {
	e.t.Helper()
	auth := ""
	if withAuth {
		auth = e.bearer()
	}
	code, raw, _ := e.do(http.MethodGet, "/api/device/targets"+query, auth, nil)
	var resp dfTargetsResp
	if code == http.StatusOK {
		if err := json.Unmarshal(raw, &resp); err != nil {
			e.t.Fatalf("解码 targets 失败: %v body=%s", err, raw)
		}
	}
	return code, resp
}

func (e *dfEnv) putToken(body string, withAuth bool) (int, []byte) {
	e.t.Helper()
	auth := ""
	if withAuth {
		auth = e.bearer()
	}
	code, raw, _ := e.do(http.MethodPut, "/api/device/token", auth, []byte(body))
	return code, raw
}

// chat 发一次非流式对话并返回 (status, body, headers)。
func (e *dfEnv) chat(model string) (int, []byte, http.Header) {
	e.t.Helper()
	body := fmt.Sprintf(`{"model":%q,"stream":false,"messages":[{"role":"user","content":"hi"}]}`, model)
	return e.do(http.MethodPost, "/v1/chat/completions", e.bearer(), []byte(body))
}

// dfTargetsResp 是 GET /api/device/targets 的响应形状（与 §7.3 逐字对应）。
type dfTargetsResp struct {
	Targets []dfTargetView `json:"targets"`
}

type dfTargetView struct {
	Channel           string            `json:"channel"`
	UID               string            `json:"uid"`
	Nickname          string            `json:"nickname"`
	Variant           string            `json:"variant"`
	ChannelID         int               `json:"channel_id"`
	Product           string            `json:"product"`
	Version           string            `json:"version"`
	TMFURL            string            `json:"tmf_url"`
	Profile           map[string]string `json:"profile"`
	TokenExpiresAt    int64             `json:"token_expires_at"`
	SessionDead       bool              `json:"session_dead"`
	SessionDeadReason string            `json:"session_dead_reason"`
}

func dfTargetByUID(resp dfTargetsResp) map[string]dfTargetView {
	m := map[string]dfTargetView{}
	for _, tg := range resp.Targets {
		m[tg.UID] = tg
	}
	return m
}

// dfReadAuthFile 读取并解析磁盘上的 auth 文件（验证落盘持久化的用户视角）。
func dfReadAuthFile(t *testing.T, fp string) *auth.Auth {
	t.Helper()
	raw, err := os.ReadFile(fp)
	if err != nil {
		t.Fatalf("读 auth 文件 %s 失败: %v", fp, err)
	}
	a, err := auth.Parse(raw)
	if err != nil {
		t.Fatalf("解析 auth 文件 %s 失败: %v", fp, err)
	}
	a.FilePath = fp
	a.Kind = filepath.Base(fp)
	return a
}

// dfProfileIdentity 抽出「设备身份」字段（除易变字段 "16" 外的全部 19 个键）。
func dfProfileIdentity(p map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range p {
		if k == "16" {
			continue
		}
		out[k] = v
	}
	return out
}
