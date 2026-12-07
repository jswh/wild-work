// e2e_codearts_harness_test.go CodeArts 思考档位端到端（spec `.scratch/codearts-effort/spec.md`）
// 的整机装配：真 daemon（真 TCP 端口）+ 真 /api/* + 真 /v1/* + 假上游。
//
// 本层与既有测试的分工：
//
//	单元测试（internal/codearts/*_test.go）锁「单个函数按契约算对」——mapEffort 的六档映射、
//	  buildChatBody 的归一与剥参、modelInfos/mergeCatalog 的档位宣告。
//	scripts/ui-static-check.mjs 锁「面板渲染出的 DOM 该不该有你看到的那些标记」。
//	**本层**锁 user story 的另一半：一个真实客户端把请求打到真端口之后，
//	  ① 出站到上游的那具 body 到底长什么样（upstream wire value）；② 网关自己吐出的
//	  /v1/models 条目到底宣告了什么；③ 面板消费的那两个接口（/api/fees、/api/state）
//	  与 /v1/models 是否同源；④ 别名链路是否原样继承；⑤ 关掉思考的哨兵串是否被当 effort 发出去。
//
// 为什么必须打真端口（不是 httptest.NewRecorder 直调 handler）：user story 里的失败面大量
// 来自**中间件与装配**——hostGuard、imports/路由注册（gateway 只接管 Responses/Anthropic，
// Chat 由内层直接服务）、App 的热更新链（fbSyncer / efSyncer 推的是**另一份**内存副本）。
// 直调 handler 全部绕过它们，而那正是「单元测试保证不了的整体正确性」。
//
// 装配方式与 cmd/wild-work/main.go 同构：auth 文件 → pool → codearts.Client（Base 指到假
// 上游）→ server.Handler → （可选）gateway 兼容层 → App → App.StartServer()。
// 唯一的产品路径改写是**上游基址注入**：真实上游基址是包内常量，本层用 `Client.Base` 这个
// 既有测试口指到 httptest（产品代码零改动，见 e2e_codearts_contracts_test.go 的口径说明）。
package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wild-work/internal/auth"
	"wild-work/internal/codearts"
	"wild-work/internal/config"
	"wild-work/internal/custom"
	"wild-work/internal/gateway"
	"wild-work/internal/ledger"
	"wild-work/internal/pool"
	"wild-work/internal/provider"
	"wild-work/internal/scheduler"
	"wild-work/internal/server"
)

// caEnv 一台整机（App + server.Handler + 真端口 + 假上游）。
type caEnv struct {
	t    *testing.T
	app  *App
	base string
	srv  *server.Handler
	cli  *http.Client

	ca     *caFake
	custom *caCustomFake

	caPool  *pool.Pool
	authDir string
	logDir  string
}

type caOptions struct {
	// Fake 假上游（nil = 起一个）。
	Fake *caFake
	// Accounts 账号数（每个一枚假 AK/SK；UID 稳定为 ca-acct-1..N）。
	Accounts int
	// Fallbacks 降级链（含别名 Name）初始值（面板保存走 POST /api/config/model_fallback）。
	Fallbacks []config.ModelFallbackRule
	// ReasoningEfforts 思考强度注入映射初始值。
	ReasoningEfforts map[string]string
	// Custom 非 nil 时装配一个自定义渠道 `probe`（US-10 对照组）。
	Custom *caCustomFake
	// Compat 非 nil 时装配三接口兼容层（US-08 用 Responses 打档位）。
	Compat bool
}

// newCAEnv 按 main.go 的同构顺序装配。
func newCAEnv(t *testing.T, opt caOptions) *caEnv {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Default()
	cfg.StateFile = filepath.Join(dir, "state.json")
	cfg.AuthDir = filepath.Join(dir, "auths")
	cfg.AdminPass = "" // 环回 + 无密码 = 默认部署形态（R4），面板免鉴权
	cfg.Listen = config.Listen{Host: "127.0.0.1", Port: freePort(t)}
	cfg.ModelFallback = opt.Fallbacks
	cfg.ReasoningEfforts = opt.ReasoningEfforts

	fake := opt.Fake
	if fake == nil {
		fake = newCAFake(t)
	}
	env := &caEnv{t: t, ca: fake, custom: opt.Custom,
		authDir: cfg.AuthDir, logDir: filepath.Dir(cfg.StateFile)}

	// 流水记录器：与 App / scheduler 共用同一实例（main.go 同构）。
	lg, err := ledger.New(filepath.Join(dir, "ledger"))
	if err != nil {
		t.Fatalf("建流水记录器失败: %v", err)
	}

	appRts := map[provider.Kind]*Runtime{}
	srvRts := map[provider.Kind]*server.Runtime{}

	// ---- CodeArts：凭据文件 → pool → 渠道客户端（Base 指假上游） ----
	env.caPool = pool.New(filepath.Join(dir, "state-codearts.json"))
	if opt.Accounts > 0 {
		if err := os.MkdirAll(cfg.AuthDir, 0o700); err != nil {
			t.Fatalf("建凭据目录失败: %v", err)
		}
		for i := 1; i <= opt.Accounts; i++ {
			aa := caSeedAuth(t, cfg.AuthDir, i)
			env.caPool.Add(aa)
		}
	}
	caUp := codearts.New()
	caUp.Base = fake.URL()            // 唯一的上游注入点
	caUp.BenefitBase = fake.URL()     // benefit 目录同一台（本层不验它，但绝不指向公网）
	caUp.STSURL = fake.URL() + "/sts" // 续期也不许打公网
	caUp.UnusableFile = filepath.Join(dir, "models-codearts.json")

	// 调度器：与 main.go 同构地挂上，但**两个时刻表都是显式空切片** ⇒ 本层不会自己发起
	// 任何定时请求（R39：传 nil 会被补成默认 9:00/21:00，那正是「测试偷偷打上游」的形态）。
	caSch := scheduler.New(scheduler.Config{
		Pool: env.caPool, Upstream: caUp, Name: "codearts",
		CheckinMinutes: []int{}, KeepaliveHours: []int{}, Ledger: lg,
	})

	appRts[provider.CodeArts] = &Runtime{Kind: provider.CodeArts, Pool: env.caPool, Upstream: caUp, Scheduler: caSch}
	srvRts[provider.CodeArts] = &server.Runtime{
		Kind: provider.CodeArts, Pool: env.caPool, Upstream: caUp,
		StaticModels: codearts.StaticModels(),
		ModelFilter:  caUp.FilterUnusable, // 与 main.go 同构（R143 的出口过滤）
	}

	// ---- 可选：自定义渠道（US-10 对照组：档位归一必须只发生在本渠道） ----
	if opt.Custom != nil {
		cc := custom.ChannelConfig{
			Name:    "probe",
			BaseURL: opt.Custom.URL() + "/v1",
			APIKey:  "probe-key",
			Models:  []custom.ModelConfig{{ID: "probe-model"}},
		}
		cuUp := custom.New(cc)
		cuPool := pool.New(filepath.Join(dir, "state-custom-probe.json"))
		cuAuth := &auth.Auth{Kind: "probe", UID: "custom-probe", Nickname: "probe (自定义)",
			AccessToken: "probe-key", ExpiresAt: 4102444800}
		cuPool.Add(cuAuth)
		appRts[provider.Kind("probe")] = &Runtime{Kind: provider.Kind("probe"), Pool: cuPool, Upstream: cuUp, Custom: true}
		srvRts[provider.Kind("probe")] = &server.Runtime{
			Kind: provider.Kind("probe"), Pool: cuPool, Upstream: cuUp,
			StaticModels: cuUp.StaticModels(), SingleAccount: true,
		}
	}

	a, err := New(Options{ConfigPath: filepath.Join(dir, "config.json"), Config: cfg, Runtimes: appRts, Ledger: lg})
	if err != nil {
		t.Fatalf("App.New: %v", err)
	}
	env.app = a
	t.Cleanup(a.Stop)

	h := server.NewHandler(server.Config{
		Runtimes:          srvRts,
		Ledger:            lg,
		Stats:             a.Stats(),
		AttachAPI:         a.HandleAPI,
		SoftCooldown:      time.Minute,
		ErrThreshold:      3,
		ErrCooldown:       time.Minute,
		MaxRequestBody:    128 << 20,
		StickyMaxRequests: 50,
		ModelFallbacks:    opt.Fallbacks, // 与 main.go 同构：启动即带别名表（R129）
		ReasoningEfforts:  opt.ReasoningEfforts,
	})
	env.srv = h
	a.SetHandler(h)
	root := http.Handler(h)
	if opt.Compat {
		// 与 main.go 同构：Responses/Anthropic 由兼容层接管，其余（含 /v1/chat/completions）落内层。
		gw := gateway.New(gateway.Config{
			Inner:  h,
			Router: gateway.Router{Channels: gateway.SortChannels([]string{"codearts", "probe"})},
		})
		mux := http.NewServeMux()
		gw.Routes(mux)
		mux.Handle("/", h)
		root = mux
		// 热更新链与 main.go 同构（R129：两处都要推）。
		a.SetModelFallbackSyncer(func(rules []config.ModelFallbackRule) {
			h.SetModelFallbacks(rules)
			gw.SetAliases(config.AliasIndex(rules))
		})
	} else {
		a.SetModelFallbackSyncer(h.SetModelFallbacks)
	}
	// 思考强度注入的热更新链：与 main.go 同构，**无条件**接上——
	// 面板保存后必须推到内层 handler，否则「面板显示已保存、实际请求还是旧档位」。
	// 这条链是否真的通了只能用出站 body 验（见 TestE2E_CAPanelEffortHotApplies）。
	a.SetReasoningEffortsSyncer(h.SetReasoningEfforts)
	a.SetRootHandler(root)
	if err := a.StartServer(); err != nil {
		t.Fatalf("StartServer: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	a.StartStatsFeeders(ctx)

	env.base = "http://" + cfg.Listen.Addr()
	env.cli = &http.Client{Timeout: 30 * time.Second}
	env.waitReady()
	return env
}

// caSeedAuth 落一枚与面板登录**逐字同形**的 codearts 凭据文件。
//
// 形态来自 codearts.WriteAuthFile（嵌套 auth 段 + Extra 三件套）。刻意走 auth.SaveAtomic
// 而不是手写 JSON：落盘格式的唯一真源是 auth 包，本层若自己拼一份，改格式时它会静默过期。
func caSeedAuth(t *testing.T, dir string, i int) *auth.Auth {
	t.Helper()
	uid := fmt.Sprintf("ca-acct-%d", i)
	aa := &auth.Auth{
		Kind:         "codearts",
		UID:          uid,
		Nickname:     fmt.Sprintf("E2E 账号 %d", i),
		AccessToken:  fmt.Sprintf("AKFAKE%04d", i), // AccessToken 承载 AK（见 codearts/account.go 文件头）
		RefreshToken: "",
		// 远期：NeedsRefresh 恒假 ⇒ 每个对话请求都不会去打 STS。
		ExpiresAt: time.Now().Add(30 * 24 * time.Hour).Unix(),
		Domain:    "codearts.huaweicloud.com",
		ApiHost:   "http://127.0.0.1:0/model-only", // 不参与出站基址（Client.Base 才是），仅保持形状
		Extra: map[string]string{
			codearts.ExtraAccessKeyID:     fmt.Sprintf("AKFAKE%04d", i),
			codearts.ExtraSecretAccessKey: fmt.Sprintf("SKFAKE%04dSECRET", i),
			codearts.ExtraSecurityToken:   fmt.Sprintf("TOKENFAKE%04d", i),
			codearts.ExtraMaaSType:        codearts.MaaSTypeBenefit,
		},
		FilePath: filepath.Join(dir, "codearts-"+uid+".json"),
	}
	if err := aa.SaveAtomic(); err != nil {
		t.Fatalf("写入 codearts 凭据失败: %v", err)
	}
	return aa
}

// waitReady 等首个请求成功（StartServer 异步起 goroutine）。
func (e *caEnv) waitReady() {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := e.cli.Get(e.base + "/healthz")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.t.Fatalf("服务未在 5s 内就绪（%s）", e.base)
}

// ---------------------------------------------------------------------------
// HTTP 辅助（本层与 modelscope 那套 e2e 共用同一批断言小工具，这里只补通道侧入口）
// ---------------------------------------------------------------------------

// chat 发一次 POST /v1/chat/completions。
func (e *caEnv) chat(body string) (int, []byte, http.Header) {
	e.t.Helper()
	return e.rawPOST("/v1/chat/completions", body)
}

// get 发一次 GET。
func (e *caEnv) get(path string) (*http.Response, []byte) {
	e.t.Helper()
	req, err := http.NewRequest(http.MethodGet, e.base+path, nil)
	if err != nil {
		e.t.Fatalf("构造请求失败: %v", err)
	}
	return e.doReq(req)
}

// rawPOST 发一次任意 JSON POST（/v1/responses 等）。
func (e *caEnv) rawPOST(path, body string) (int, []byte, http.Header) {
	e.t.Helper()
	req, err := http.NewRequest(http.MethodPost, e.base+path, strings.NewReader(body))
	if err != nil {
		e.t.Fatalf("构造请求失败: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, raw := e.doReq(req)
	return resp.StatusCode, raw, resp.Header
}

func (e *caEnv) doReq(req *http.Request) (*http.Response, []byte) {
	e.t.Helper()
	resp, err := e.cli.Do(req)
	if err != nil {
		e.t.Fatalf("%s %s 失败: %v", req.Method, req.URL.Path, err)
	}
	defer resp.Body.Close()
	// 一次性读完整个响应（含 SSE）：本层要断言「流里到底有哪些帧」
	// （DONE 数量、正文字面、model 回填），所以必须先收全再交给 sseDeltas 切片。
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatalf("读响应体失败（%s）：%v", req.URL.Path, err)
	}
	return resp, raw
}

// models 取 /v1/models 的 data 数组。
func (e *caEnv) models() []map[string]any {
	e.t.Helper()
	resp, raw := e.get("/v1/models")
	if resp.StatusCode != http.StatusOK {
		e.t.Fatalf("/v1/models = %d：%s", resp.StatusCode, truncateForLog(raw))
	}
	m := jsonMap(e.t, raw)
	data, _ := m["data"].([]any)
	out := make([]map[string]any, 0, len(data))
	for _, it := range data {
		if mm, ok := it.(map[string]any); ok {
			out = append(out, mm)
		}
	}
	return out
}

// modelByID 在 /v1/models 里按 id 取条目（无则 nil）。
func (e *caEnv) modelByID(id string) map[string]any {
	e.t.Helper()
	for _, m := range e.models() {
		if asString(m["id"]) == id {
			return m
		}
	}
	return nil
}

// modelIDs /v1/models 的 id 列表。
func (e *caEnv) modelIDs() []string {
	e.t.Helper()
	out := make([]string, 0, 32)
	for _, m := range e.models() {
		out = append(out, asString(m["id"]))
	}
	return out
}

// feesChannel 取 /api/fees 里某渠道分组的模型行（无则该渠道为 nil）。
func (e *caEnv) feesChannel(name string) []map[string]any {
	e.t.Helper()
	resp, raw := e.get("/api/fees")
	if resp.StatusCode != http.StatusOK {
		e.t.Fatalf("/api/fees = %d：%s", resp.StatusCode, truncateForLog(raw))
	}
	m := jsonMap(e.t, raw)
	chs, _ := m["channels"].([]any)
	for _, it := range chs {
		ch, ok := it.(map[string]any)
		if !ok || asString(ch["channel"]) != name {
			continue
		}
		rows, _ := ch["models"].([]any)
		out := make([]map[string]any, 0, len(rows))
		for _, r := range rows {
			if rm, ok := r.(map[string]any); ok {
				out = append(out, rm)
			}
		}
		return out
	}
	return nil
}

// feeRow 在 /api/fees 某渠道分组里按**裸模型名**取一行。
func (e *caEnv) feeRow(channel, model string) map[string]any {
	e.t.Helper()
	for _, r := range e.feesChannel(channel) {
		if asString(r["model"]) == model {
			return r
		}
	}
	return nil
}

// saveFallback 走面板保存降级链的**真实入口**（POST /api/config/model_fallback）：
// 这条链会经 fbSyncer 推到内层 handler 的别名表（R129 的接线缺口就在这里）。
func (e *caEnv) saveFallback(rules []config.ModelFallbackRule) (int, []byte) {
	e.t.Helper()
	payload, err := json.Marshal(map[string]any{"rules": rules})
	if err != nil {
		e.t.Fatalf("序列化降级链失败: %v", err)
	}
	status, raw, _ := e.rawPOST("/api/config/model_fallback", string(payload))
	return status, raw
}

// caMustJSON 解析 JSON（失败即 Fatal，附原文摘要）。
func caMustJSON(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("不是合法 JSON: %v\n原文: %s", err, truncateForLog(raw))
	}
	return m
}

// caSlice 把任意 JSON 数组值转成 []any（缺字段返回 nil）。
func caSlice(v any) []any {
	s, _ := v.([]any)
	return s
}

// caStrings 把 JSON 数组值转成字符串切片（非字符串元素忽略）。
func caStrings(v any) []string {
	items := caSlice(v)
	if len(items) == 0 {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		if s, ok := it.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// caEqualStrings 逐位比较两个字符串切片（顺序有意义：档位是「展示序」）。
func caEqualStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}
