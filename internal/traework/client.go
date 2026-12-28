package traework

import (
	"bufio"
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"wild-work/internal/auth"
	"wild-work/internal/idle"
	"wild-work/internal/provider"
)

var sessionDeadMarkers = []string{"login", "token 失效", "token invalid", "session", "unauthorized", "401"}

// Classify 按 HTTP 状态码 + body 判定错误类别。
// 状态码优先于 body 硬余额标记：429/401 的响应体也会携带业务码 1005
// （上游报错格式不受本端控制），先判 1005 会把限流/登录失效误判成硬余额、
// 触发 12h 硬冷却，且 401 会绕过自愈重登——对齐 qodercn/qodercom/qwenwork
// 的「状态码 → hard 标记」判定顺序。
func Classify(status int, body string) provider.ErrKind {
	lower := strings.ToLower(body)
	if status == http.StatusUnauthorized {
		for _, m := range sessionDeadMarkers {
			if strings.Contains(lower, strings.ToLower(m)) {
				return provider.ErrSessionDead
			}
		}
		return provider.ErrSessionDead
	}
	if status == http.StatusTooManyRequests {
		return provider.ErrSoftRate
	}
	// Trae 上游端点级前置拒绝（access_rejected [U002]/[U001]）：属前置风控查表，
	// 不消耗容量、不罚号、不轮换，走降级链换备胎（见 handler.fallbackWorthy）。
	if strings.Contains(lower, "access_rejected") {
		return provider.ErrEndpointRejected
	}
	if strings.Contains(body, `"code":1005`) || (strings.Contains(body, "1005") && strings.Contains(lower, "plan")) {
		return provider.ErrHardCredit
	}
	if status == http.StatusNotFound {
		return provider.ErrNotFound
	}
	if status >= 500 {
		return provider.ErrServer
	}
	if status >= 400 {
		return provider.ErrClient
	}
	return provider.ErrNone
}

// transportOf 返回该模型实际走的通道标签，同时决定分发。
//
// 决策（@胖虎 配置口径，config.json "trae" 段 + WILDWORK_TRAE_* env）：
//   1. V5Disable=true ⇒ 回退 agent-v3 create_agent_task；
//   2. model 在 AgentV3Models 名单内 ⇒ 留在 agent-v3 create_agent_task；
//   3. 其余 ⇒ 走 v5/generate。
//
// 日志标签与请求分发必须同源：早先分成 shouldUseV5（分发）与 transportLabel
// （日志）两个函数，二者等价但各自维护；一旦只改一处，日志就会指向另一条通道
// （V5Disable=true 时标签写 "legacy"，实际却是 agent-v3 create_agent_task），
// 验收按日志判通道会判错。现在合并为单一函数，日志与分发同源。
//
// 配置在进程启动时读一次（config.Load → applyEnv），回退需重启生效。
func (c *Client) transportOf(model string) string {
	if c.V5Disable {
		return "agent_v3"
	}
	if c.AgentV3Models != nil && c.AgentV3Models[model] {
		return "agent_v3"
	}
	return "v5"
}

// Client Trae SOLO 上游 HTTP 客户端。
type Client struct {
	HTTP       *http.Client
	StreamHTTP *http.Client
	AgentHost  string
	UgHost     string
	OAuthHost  string
	// PricingHost 定价接口基址；空则回落到 WorkHost。
	// 单列为字段是为了让测试可指向本地 mock。
	PricingHost       string
	ClientID          string
	CheckinRetryDelay time.Duration // 9074 限流后的重试等待；生产默认 8s
	// IdleTimeout 聊天 SSE 流中空闲超时（StreamHTTP 无总时长上限，靠本字段兜底
	// 「上游中途卡死」）。<=0 表示禁用（测试用）。
	IdleTimeout time.Duration

	// Function 对话/模型列表接口的 function 值（solo_work_lite / solo_agent）。
	Function string
	// PricingFunctions 定价接口 functions 查询参数（各渠道口径不同）。
	PricingFunctions string
	// PricingChannel 定价条目落库的渠道标签（traework / traecode）。
	PricingChannel string
	// PricingPrimary 渠道主 function，去重时优先（即对话真实扣费的那一组）。
	PricingPrimary string

	// V5Disable ⇒ 全渠道回退旧 SOLO llm_utils_chat（对齐 TRAE_V5_DISABLE=1）。
	// false ⇒ 走 /api/agent/v5/generate（Trae CN 3.4.44 官方客户端通道）。
	// 启动时从 config.Config.Trae 读取，进程内固定，回退需重启生效。
	V5Disable bool
	// AgentV3Models 名单内模型留在 agent-v3 create_agent_task，其余走 v5。
	// 一次只挪一两个模型，出问题只影响那一两个。
	AgentV3Models map[string]bool
	// V5Host 可覆盖 v5/generate 端点主机（测试用；空则用常量 V5Host）。
	V5Host string
}

func New() *Client {
	tr := &http.Transport{MaxIdleConns: 100, MaxIdleConnsPerHost: 20, IdleConnTimeout: 90 * time.Second, ResponseHeaderTimeout: 120 * time.Second}
	return &Client{HTTP: &http.Client{Timeout: 120 * time.Second, Transport: tr}, StreamHTTP: &http.Client{Transport: tr}, AgentHost: AgentHost, UgHost: UgHost, OAuthHost: OAuthHost, PricingHost: WorkHost, ClientID: ClientID, CheckinRetryDelay: 8 * time.Second, IdleTimeout: idle.DefaultTimeout, Function: Function, PricingFunctions: PricingFunctionsWork, PricingChannel: "traework", PricingPrimary: PricingPrimaryWork}
}

// NewTraeCode 返回 TraeCode（代码版）专用 Client：function=solo_agent。
//
// TraeCode 与 TraeWork 是**同一上游的不同 function**，账号体系相同，
// 因此二者共用一份凭证（调用方应共享同一个 pool，避免 refresh token 轮换冲突）；
// 差异只在 function 与定价分组口径。
func NewTraeCode() *Client {
	c := New()
	c.Function = FunctionCode
	c.PricingFunctions = PricingFunctionsCode
	c.PricingChannel = "traecode"
	c.PricingPrimary = PricingPrimaryCode
	return c
}

// pricingBase 定价接口基址（未显式设置时回落到 WorkHost）。
func (c *Client) pricingBase() string {
	if c.PricingHost != "" {
		return c.PricingHost
	}
	return WorkHost
}

func (c *Client) agentBase() string { return c.AgentHost }
func (c *Client) ugBase() string    { return c.UgHost }
func (c *Client) oauthBase() string { return c.OAuthHost }

// maxJSONBody doJSON 单次响应的读取上限。
//
// 上限的意义不是「够不够用」，而是给上游异常返回一个内存上界。目录接口
// （get_detail_param）在 solo_agent 下实测 1.28MB，而旧上限 1MB 会把 JSON
// 截成半截、解析失败后静默回退静态兜底表（面板只显示 16 个模型，issue #41）。
const maxJSONBody = 8 << 20

func (c *Client) doJSON(req *http.Request) (json.RawMessage, error) {
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	// 多读 1 字节用于判定是否被截断：读满 maxJSONBody+1 说明上游响应超限，
	// 此时显式报错——否则半截 JSON 会被 json.Unmarshal 误报成语法错误（issue #41）。
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxJSONBody+1))
	if resp.StatusCode >= 400 {
		kind := Classify(resp.StatusCode, string(raw))
		return nil, &provider.Error{Kind: kind, Status: resp.StatusCode, Msg: truncate(string(raw), 200)}
	}
	if len(raw) > maxJSONBody {
		return nil, fmt.Errorf("traework: response body exceeds %d bytes", maxJSONBody)
	}
	return raw, nil
}

func (c *Client) RefreshToken(a *auth.Auth) error {
	a.Lock()
	defer a.Unlock()
	oldRefresh := a.RefreshToken
	log.Printf("traework refresh start uid=%s", a.UID)
	if strings.TrimSpace(a.RefreshToken) == "" {
		err := fmt.Errorf("no refreshToken")
		log.Printf("traework refresh failed uid=%s err=%v", a.UID, err)
		return err
	}
	host := a.ApiHost
	if host == "" {
		host = c.oauthBase()
	}
	body := map[string]any{"ClientID": c.ClientID, "RefreshToken": a.RefreshToken, "ClientSecret": "-", "UserID": ""}
	raw, _ := json.Marshal(body)
	req, err := http.NewRequest(http.MethodPost, host+EpExchange, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	OAuthHeaders(req)
	data, err := c.doJSON(req)
	if err != nil {
		log.Printf("traework refresh failed uid=%s err=%v", a.UID, err)
		return err
	}
	var resp struct {
		Result struct {
			Token               string `json:"Token"`
			TokenExpireAt       int64  `json:"TokenExpireAt"`
			TokenExpireDuration int64  `json:"TokenExpireDuration"`
			RefreshToken        string `json:"RefreshToken"`
		} `json:"Result"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		err = fmt.Errorf("exchange parse: %w", err)
		log.Printf("traework refresh failed uid=%s err=%v", a.UID, err)
		return err
	}
	if resp.Result.Token == "" {
		err := fmt.Errorf("refresh_failed: no token in response — re-login required")
		log.Printf("traework refresh failed uid=%s err=%v", a.UID, err)
		return err
	}
	a.AccessToken = resp.Result.Token
	if resp.Result.RefreshToken != "" {
		a.RefreshToken = resp.Result.RefreshToken
	}
	if resp.Result.TokenExpireAt > 0 {
		a.ExpiresAt = normalizeExpiresAt(resp.Result.TokenExpireAt)
	} else if resp.Result.TokenExpireDuration > 0 {
		d := time.Duration(resp.Result.TokenExpireDuration)
		if resp.Result.TokenExpireDuration > 1e9 { // 上游通常是毫秒
			d *= time.Millisecond
		} else {
			d *= time.Second
		}
		a.ExpiresAt = time.Now().Add(d).Unix()
	}
	log.Printf("traework refresh success uid=%s refresh_rotated=%t expires_at=%d", a.UID, a.RefreshToken != oldRefresh, a.ExpiresAt)
	return nil
}

func normalizeExpiresAt(v int64) int64 {
	if v > 1e12 {
		return v / 1000
	}
	return v
}

// ChatStream 走 create_agent_task（agent-v3）官方客户端协议：加密体 + X-Helios/X-Medusa
// SDK 头，上游 agent SSE 由 xlateAgentStream 实时转译回 SOLO 事件流（返回给调用方的
// rc 已是 SOLO 口径，Stream/Aggregate 零感知）。旧 llm_utils_chat 明文端点自
// 2026-12-23 起被上游端点级封禁（403 access_rejected [U002]），见 agenttask.go 头注释。
//
// 通道分发（@胖虎 配置口径，config.json "trae" 段 + WILDWORK_TRAE_* env）：
//   v5_disable=false 且模型不在 agent_v3_models 名单内 ⇒ 走 v5/generate（ChatStreamV5）；
//   其余 ⇒ 走 agent-v3 create_agent_task（本函数原有逻辑）。
// 每个请求打一行 transport 日志，供 @胖虎 验收读取通道归属。
func (c *Client) ChatStream(a *auth.Auth, body []byte) (rc io.ReadCloser, status int, respBody []byte, err error) {
	var model string
	if obj, e := jsonExtractModel(body); e == nil {
		model = obj
	}
	transport := c.transportOf(model)
	log.Printf("traework transport=%s model=%s uid=%s", transport, model, a.UID)
	if transport == "v5" {
		return c.ChatStreamV5(a, body, model)
	}
	plain := BuildAgentTaskBody(body, c.Function, a.UID, a.JWT(), a.DeviceID, time.Now())
	if plain == nil {
		return nil, 0, nil, fmt.Errorf("traework: agent task body build failed (empty messages?)")
	}
	sealed, pin, at, serr := sealAgentBody(plain, time.Now())
	if serr != nil {
		return nil, 0, nil, serr
	}
	req, err := http.NewRequest(http.MethodPost, c.agentBase()+EpAgentTask, strings.NewReader(sealed))
	if err != nil {
		return nil, 0, nil, err
	}
	AgentTaskHeaders(req, a, pin, at)
	req, cancel := idle.WithCancel(req)
	hc := c.HTTP
	if c.StreamHTTP != nil {
		hc = c.StreamHTTP
	}
	resp, err := hc.Do(req)
	if err != nil {
		cancel()
		log.Printf("traework chat_stream uid=%s: transport error: %v", a.UID, err)
		return nil, 0, nil, err
	}
	if resp.StatusCode >= 400 {
		cancel()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		kind := Classify(resp.StatusCode, string(raw))
		log.Printf("traework chat_stream uid=%s: upstream %d %s body=%s", a.UID, resp.StatusCode, kind, truncate(string(raw), 200))
		return nil, resp.StatusCode, raw, nil
	}
	// 转译 goroutine：上游 agent SSE → SOLO SSE（pipe 给调用方）。
	declared := agentDeclaredTools(body)
	pr, pw := io.Pipe()
	go func() {
		xerr := xlateAgentStream(resp.Body, pw, declared)
		_ = resp.Body.Close()
		_ = pw.CloseWithError(xerr) // xerr==nil 时正常关管道
		cancel()
	}()
	// 成功分支：cancel 所有权交给 idle.Monitor（其 Close 会 cancel；静默超时也会 cancel）。
	return idle.Monitor(pr, c.IdleTimeout, cancel), resp.StatusCode, nil, nil
}

// agentDeclaredTools 从客户端原始 OpenAI 请求体抽已声明工具名集（剥 client_ 前缀与
// run_mcp 解包的判据）。
func agentDeclaredTools(src []byte) map[string]bool {
	var obj map[string]any
	if json.Unmarshal(src, &obj) != nil {
		return map[string]bool{}
	}
	list, _ := obj["tools"].([]any)
	out := map[string]bool{}
	for _, item := range list {
		t, ok := item.(map[string]any)
		if !ok {
			continue
		}
		fn, ok := t["function"].(map[string]any)
		if !ok {
			fn = t
		}
		if name, _ := fn["name"].(string); name != "" {
			out[name] = true
		}
	}
	return out
}

func (c *Client) FetchModels(a *auth.Auth) ([]provider.ModelInfo, error) {
	// traework 上游 llm_utils_chat 强制 stream=true（见 PrepareBody），
	// 所有模型均为流式模式；非流式请求由本地 Aggregate() 缓冲 SSE 后聚合。
	//
	// 双池合并：get_detail_param 的目录不保证按 function 过滤，而 chat 按
	// function 选池——只拉本渠道池会出现「列表里有、调用 4001」的错位。
	// 故两个池都拉一遍（先本渠道池、后另一池），按 config_name 先到先得
	// 去重，并把每个模型记入其实际归属池（PrepareBody 据此覆盖 function）。
	// 本渠道池失败照旧报错；另一池失败只记日志、用本渠道池结果继续。
	seen := make(map[string]bool, 64)
	out := make([]provider.ModelInfo, 0, 64)
	// 顺序固定：本渠道池先到先得（归属登记与去重都吃顺序），不能用 map 遍历。
	pools := []string{c.Function, otherFunction(c.Function)}
	for i, fn := range pools {
		primary := i == 0
		list, err := c.fetchModelsForPool(a, fn)
		if err != nil {
			if primary {
				return nil, err
			}
			log.Printf("traework models: %s 池拉取失败（继续用 %s 池结果）: %v", fn, c.Function, err)
			continue
		}
		for _, cfg := range list {
			name := strings.TrimSpace(cfg.ConfigName)
			if name == "" || seen[name] {
				continue
			}
			// 跳过自定义模型：部分模型上游不返回 is_custom_model，直接用前缀匹配兜底
			if cfg.DisplayConfig.IsCustomModel || strings.HasPrefix(name, "custom_model_") {
				log.Printf("traework skip custom model: %s", name)
				continue
			}
			// 跳过会员专享模型（owner 12-27 令）：套餐白名单不含 0 的模型免费账号调用必
			// 1005 权益不足（实测 glm-5.4），列入目录只会误导调用方。解析失败照旧放行。
			if ok, allowed := cfg.freeIdentityAllowedOf(); ok && !allowed {
				log.Printf("traework skip paid model: %s", name)
				continue
			}
			// 跳过内部/系统模型（owner 12-27 批准名单，见 internalModelBlacklist）。
			if internalModelBlacklist[name] {
				log.Printf("traework skip internal model: %s", name)
				continue
			}
			seen[name] = true
			recordModelFunc(name, fn)
			ctx, maxTok, images, fromAPI := cfg.metaOf()
			out = append(out, provider.ModelInfo{
				ID:             name,
				Name:           cfg.DisplayConfig.DisplayName,
				ContextWindow:  ctx,
				MaxTokens:      maxTok,
				SupportsImages: images,
				ContextFromAPI: fromAPI,
			})
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("models api returned empty list")
	}
	return out, nil
}

// fetchModelsForPool 拉取单个 function 池的模型配置（mode_type=nil 返回全部，
// 按 config_name 去重避免流式/非流式重复——池内去重，跨池去重在 FetchModels）。
func (c *Client) fetchModelsForPool(a *auth.Auth, function string) ([]poolEntry, error) {
	body := map[string]any{"function": function, "config_names": nil, "need_prompt": false, "current_config_info": nil, "poly_prompt": true, "mode_type": nil, "agent_type": nil}
	raw, _ := json.Marshal(body)
	req, err := http.NewRequest(http.MethodPost, c.agentBase()+EpModels, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	SOLOHeaders(req, a, false)
	data, err := c.doJSON(req)
	if err != nil {
		return nil, err
	}
	var resp struct {
		ConfigInfoList []poolEntry `json:"config_info_list"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, fmt.Errorf("models parse: %w", err)
	}
	return resp.ConfigInfoList, nil
}

// poolEntry 单池目录条目（get_detail_param）。
//
// 上游实测（2026-10-13，HTTP 200/1.35MB/71 条）下发的元数据远多于本工具此前的解析：
//   - context_window_tokens.dev / .max —— 上下文档位（两档；部分模型 max 缺省甚至 dev 缺省）
//   - display_config.multimodal         —— 图像输入能力
//   - model_detail_list[].max_tokens    —— 输出上限
//   - display_config.model_capability   —— reasoning_model / chat_model
//
// 此前只取 config_name + display_name，导致 traework/traecode 全部 118 个模型在
// /v1/models 上既无 context_length 也无 max_output_tokens、图片能力恒为 false。
// 与官方池「模型面绑死上游」的口径一致：这里只补元数据，不增删模型。
//
// 两个容量字段用 json.RawMessage 承接（同 qodercn.parseContextConfig 的手法）：它们
// 只是展示用元数据，若上游把形状从对象改成标量/数组，强类型结构会让**整张目录**
// 解析失败（fetchModelsForPool 报错 → 本渠道池整体拉不到）。形状突变时只丢元数据。
type poolEntry struct {
	ConfigName    string          `json:"config_name"`
	ContextWindow json.RawMessage `json:"context_window_tokens"` // 形状 {"dev":n,"max":n}
	// DisplayContactConfig 套餐/商业信息（上游是 JSON **字符串**），内含
	// access.data.identity_list —— 套餐身份白名单（实测 2026-12-27，78 条全带）：
	// 含 0 = 免费档身份可用；不含 0 = 会员专享，免费账号调用必 1005 权益不足
	//（实测 glm-5.4/kimi-k3.1-pro 系/minimax-m4-highspeed/qwen4-max 六个白名单不含 0）。
	// 解析失败一律放行：宁多勿错杀（同 qodercn.parseContextConfig 的容错口径）。
	DisplayContactConfig string `json:"display_contact_config"`
	DisplayConfig        struct {
		DisplayName   string `json:"display_name"`
		IsCustomModel bool   `json:"is_custom_model"` // 自定义模型（第三方代理）需额外授权
		Multimodal    bool   `json:"multimodal"`      // 图像输入能力（上游声明）
	} `json:"display_config"`
	ModelDetailList json.RawMessage `json:"model_detail_list"` // 形状 [{"max_tokens":n},...]
}

// freeIdentityAllowedOf 报告该条目的套餐白名单是否对免费档身份（identity 0）开放。
// ok=false：display_contact_config 缺失/非 JSON/形状突变 —— 不推断，调用方照旧放行；
// ok=true：allowed=白名单含 0（免费可用）。白名单为空数组视为不开放（上游把权限收走）。
func (e *poolEntry) freeIdentityAllowedOf() (ok, allowed bool) {
	if e.DisplayContactConfig == "" {
		return false, false
	}
	var c struct {
		Access struct {
			Data struct {
				IdentityList []int64 `json:"identity_list"`
			} `json:"data"`
		} `json:"access"`
	}
	if json.Unmarshal([]byte(e.DisplayContactConfig), &c) != nil {
		return false, false
	}
	id := c.Access.Data.IdentityList
	if id == nil {
		return false, false // access.data.identity_list 缺失：不推断，放行
	}
	if len(id) == 0 {
		return true, false // 显式空数组：上游把权限收走
	}
	for _, v := range id {
		if v == 0 {
			return true, true
		}
	}
	return true, false
}

// internalModelBlacklist 内部/系统模型黑名单（owner 12-27 批准名单）：会话标题/摘要、
// 输入优化、子代理、advisor 内部路由等 Trae 自用模型，对反代用户无意义且占目录。
// 上游无可用类别字段可自动判（model_capability 只有三类且内部混在其中、
// is_invisible_to_user 会误伤主力模型），只能静态维护；上游新增内部模型需手工补。
// 注意 *-auto 系（kimi-k3-auto 等）不在此列：真实模型，可能有直呼场景。
var internalModelBlacklist = map[string]bool{
	"summary": true, "title_generation": true, "input_optimization": true,
	"aquila": true, "sagitta": true,
	"browser_use_subagent": true, "computer_use_subagent": true,
	"explore_sub_agent_v2": true, "file_search_agent": true,
	"doubao-for-auto": true, "search_agent_qwen_fast": true, "search_agent_qwen_fast-0710": true,
	"glm-5.1_advisor": true, "glm-5.2_advisor_default": true, "glm-5.2_advisor_doubao": true,
	"Doubao_1_6": true, "seed-code-pro-0430": true, "step-5-preview": true,
}

// metaOf 把上游池条目的元数据折算为 ModelInfo 的容量/能力字段。
//
// 口径（对齐 provider.ModelInfo 的「不编造」原则）：
//  1. ContextWindow 取 max 档；max 为 0 时回落 dev；两者皆 0 则**不填**（保持未知，
//     消费方据 ContextFromAPI 判断来源，面板不把未知当确定值展示）。
//  2. MaxTokens 取 model_detail_list[0].max_tokens（上游每条模型组只有一组参数）；
//     为 0 则**不填**。
//  3. SupportsImages 直接取 display_config.multimodal —— 上游明确声明的布尔值，
//     与 workbuddyai 的 imageOK() 同源语义（已确认 true 才置 true）。
//  4. ContextFromAPI 仅在确实解析到上游容量字段时置 true。
//
// 两处 Unmarshal 失败（含字段缺失/为 null/形状突变）一律静默跳过：元数据是增量信息。
func (e *poolEntry) metaOf() (ctx, maxTok int64, images, fromAPI bool) {
	var cw struct {
		Dev int64 `json:"dev"` // 开发档（通常 200000）
		Max int64 `json:"max"` // 最大档（可能缺省为 0）
	}
	if json.Unmarshal(e.ContextWindow, &cw) == nil {
		ctx = cw.Max
		if ctx == 0 {
			ctx = cw.Dev
		}
	}
	var dl []struct {
		MaxTokens int64 `json:"max_tokens"`
	}
	if json.Unmarshal(e.ModelDetailList, &dl) == nil && len(dl) > 0 && dl[0].MaxTokens > 0 {
		maxTok = dl[0].MaxTokens
	}
	images = e.DisplayConfig.Multimodal
	fromAPI = ctx > 0 || maxTok > 0
	return
}

// FetchModelPricing 从 /api/remote/v1/models 拉取模型积分倍率。
// 按 config_name 去重，解析 features.consumption_rate.rate。
func (c *Client) FetchModelPricing(a *auth.Auth) ([]provider.ModelPricing, error) {
	url := c.pricingBase() + EpModelsPricing + "?functions=" + c.PricingFunctions + "&show_custom_model=true"
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Cloud-IDE-JWT "+a.AccessToken)
	req.Header.Set("X-Trae-Client-Type", "web")
	req.Header.Set("X-Trae-User-Timezone", "Asia/Shanghai")
	req.Header.Set("X-Preferenced-Language", "zh-cn")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Mozilla/5.0")
	req.Header.Set("Referer", "https://work.trae.cn/")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	// 8MB 上限（本地补丁 0005）：与 doJSON 同步放宽——模型定价列表随模型数膨胀，防同类截断。
	// 多读 1 字节判定超限：超限时显式报错，而非截成半截后由 json.Unmarshal 误报语法错误（对齐 doJSON）。
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxJSONBody+1))
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("trae pricing api status %d: %s", resp.StatusCode, truncate(string(raw), 120))
	}
	if len(raw) > maxJSONBody {
		return nil, fmt.Errorf("traework: pricing response body exceeds %d bytes", maxJSONBody)
	}
	var env struct {
		Code int `json:"code"`
		Data struct {
			List []struct {
				Function string `json:"function"`
				Models   []struct {
					Name        string `json:"name"`
					DisplayName string `json:"display_name"`
					Features    string `json:"features"` // JSON 字符串
				} `json:"models"`
			} `json:"list"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("trae pricing parse: %w", err)
	}
	if env.Code != 0 {
		return nil, fmt.Errorf("trae pricing api code=%d", env.Code)
	}
	// 去重：同一模型可能出现在多个 function 分组下，且**倍率未必一致**
	// （实测豆包 Seed-2.1-Pro：solo_agent=0.08 / _remote=0.8）。
	// 对话按主 function 计费，故主 function 的结果优先，非主 function 仅作兜底。
	byName := make(map[string]provider.ModelPricing)
	for _, fn := range env.Data.List {
		isPrimary := c.PricingPrimary != "" && fn.Function == c.PricingPrimary
		for _, m := range fn.Models {
			rate := parseTraeFeatures(m.Features)
			if rate <= 0 {
				continue
			}
			if _, seen := byName[m.Name]; !seen || isPrimary {
				byName[m.Name] = provider.ModelPricing{
					Model:   m.Name,
					Channel: c.PricingChannel,
					Rate:    rate,
				}
			}
		}
	}
	out := make([]provider.ModelPricing, 0, len(byName))
	for _, p := range byName {
		out = append(out, p)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("trae pricing api returned empty")
	}
	return out, nil
}

// parseTraeFeatures 解析 features JSON 字符串中的 consumption_rate.rate。
// 若有 discount 则优先取折扣价。
func parseTraeFeatures(features string) float64 {
	if features == "" {
		return 0
	}
	var f struct {
		ConsumptionRate struct {
			Enable bool `json:"enable"`
			Data   struct {
				Rate float64 `json:"rate"`
			} `json:"data"`
		} `json:"consumption_rate"`
		Discount struct {
			Enable bool `json:"enable"`
			Data   struct {
				ConsumptionRate float64 `json:"consumption_rate"`
			} `json:"data"`
		} `json:"discount"`
	}
	if err := json.Unmarshal([]byte(features), &f); err != nil {
		return 0
	}
	// 折扣价优先
	if f.Discount.Enable && f.Discount.Data.ConsumptionRate > 0 {
		return f.Discount.Data.ConsumptionRate
	}
	if f.ConsumptionRate.Enable && f.ConsumptionRate.Data.Rate > 0 {
		return f.ConsumptionRate.Data.Rate
	}
	return 0
}

func (c *Client) CheckinStatus(a *auth.Auth) (checkedIn bool, credits int64, enable bool, err error) {
	req, err := http.NewRequest(http.MethodPost, c.ugBase()+EpCheckinStatus, bytes.NewReader([]byte("{}")))
	if err != nil {
		return false, 0, false, err
	}
	UgHeaders(req, a)
	data, err := c.doJSON(req)
	if err != nil {
		log.Printf("traework checkin status failed uid=%s err=%v", a.UID, err)
		return false, 0, false, err
	}
	var resp struct {
		CheckedIn bool   `json:"checked_in"`
		Credits   int64  `json:"credits"`
		Enable    bool   `json:"enable"`
		Code      int    `json:"code"`
		Message   string `json:"message"`
		Msg       string `json:"msg"`
		Success   *bool  `json:"success"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		err = fmt.Errorf("checkin status parse: %w", err)
		log.Printf("traework checkin status failed uid=%s err=%v", a.UID, err)
		return false, 0, false, err
	}
	if resp.Code != 0 {
		err := fmt.Errorf("checkin status code=%d msg=%s", resp.Code, checkinResponseMessage(resp.Message, resp.Msg))
		log.Printf("traework checkin status failed uid=%s err=%v", a.UID, err)
		return false, 0, false, err
	}
	if resp.Success != nil && !*resp.Success {
		err := fmt.Errorf("checkin status failed: %s", checkinResponseMessage(resp.Message, resp.Msg))
		log.Printf("traework checkin status failed uid=%s err=%v", a.UID, err)
		return false, 0, false, err
	}
	log.Printf("traework checkin status uid=%s checked_in=%t credits=%d enable=%t", a.UID, resp.CheckedIn, resp.Credits, resp.Enable)
	return resp.CheckedIn, resp.Credits, resp.Enable, nil
}

func (c *Client) CheckinClaim(a *auth.Auth) error {
	log.Printf("traework checkin claim start uid=%s", a.UID)
	for attempt := 0; attempt < 2; attempt++ {
		req, err := http.NewRequest(http.MethodPost, c.ugBase()+EpCheckinClaim, bytes.NewReader([]byte("{}")))
		if err != nil {
			log.Printf("traework checkin claim failed uid=%s err=%v", a.UID, err)
			return err
		}
		UgHeaders(req, a)
		data, err := c.doJSON(req)
		if err != nil {
			log.Printf("traework checkin claim failed uid=%s err=%v", a.UID, err)
			return err
		}
		code, msg, success, err := parseCheckinResponse(data)
		if err != nil {
			log.Printf("traework checkin claim failed uid=%s err=%v", a.UID, err)
			return err
		}
		if code == 9074 && attempt == 0 {
			delay := c.CheckinRetryDelay
			if delay > 0 {
				log.Printf("traework checkin claim rate-limited uid=%s code=9074 retry_after=%s", a.UID, delay)
				time.Sleep(delay)
			}
			continue
		}
		if code != 0 {
			err := fmt.Errorf("checkin claim code=%d msg=%s", code, msg)
			log.Printf("traework checkin claim failed uid=%s err=%v", a.UID, err)
			return err
		}
		if success != nil && !*success {
			err := fmt.Errorf("checkin claim failed: %s", msg)
			log.Printf("traework checkin claim failed uid=%s err=%v", a.UID, err)
			return err
		}
		log.Printf("traework checkin claim response uid=%s code=%d msg=%s", a.UID, code, msg)
		return nil // 9095 等业务无害响应交给后置 status 验证最终状态
	}
	return fmt.Errorf("checkin claim rate limited: code=9074")
}

func (c *Client) DailyCheckin(a *auth.Auth) error {
	log.Printf("traework checkin start uid=%s", a.UID)
	checked, _, enable, err := c.CheckinStatus(a)
	if err != nil {
		return err
	}
	if checked {
		log.Printf("traework checkin already uid=%s", a.UID)
		return fmt.Errorf("已签到")
	}
	if !enable {
		err := fmt.Errorf("checkin disabled")
		log.Printf("traework checkin rejected uid=%s err=%v", a.UID, err)
		return err
	}
	if err := c.CheckinClaim(a); err != nil {
		return err
	}
	checked, _, _, err = c.CheckinStatus(a)
	if err != nil {
		return fmt.Errorf("checkin verification: %w", err)
	}
	if !checked {
		err := fmt.Errorf("checkin verification failed: checked_in=false")
		log.Printf("traework checkin failed uid=%s err=%v", a.UID, err)
		return err
	}
	log.Printf("traework checkin verified uid=%s", a.UID)
	return nil
}

func parseCheckinResponse(data []byte) (code int, msg string, success *bool, err error) {
	var resp struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Msg     string `json:"msg"`
		Success *bool  `json:"success"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return 0, "", nil, fmt.Errorf("checkin response parse: %w", err)
	}
	return resp.Code, checkinResponseMessage(resp.Message, resp.Msg), resp.Success, nil
}

func checkinResponseMessage(message, msg string) string {
	if strings.TrimSpace(message) != "" {
		return strings.TrimSpace(message)
	}
	return strings.TrimSpace(msg)
}

// UserResource 查询账号当前可花费积分余额（= UserEntUsage 的可消耗口径，仅 ep=0 池）。
func (c *Client) UserResource(a *auth.Auth) (remain int64, err error) { return c.UserEntUsage(a) }

// UserEntUsage 查询可消耗余额（pool 路由依据）。
// 内部走 fetchEntUsage：只累加 available_endpoint==0 的包，ep=1 官方客户端专用池不计入。
func (c *Client) UserEntUsage(a *auth.Auth) (remain int64, err error) {
	// 网页版 web_user_ent_usage：require_usage=true 返回每个包的 usage.credits_amount（实际用量）。
	_, remain, err = c.fetchEntUsage(a)
	return remain, err
}

// entPackage 上游权益包条目（UserEntUsage / UserResourceDetail 共用结构）。
type entPackage struct {
	EntitlementBaseInfo struct {
		// AvailableEndpoint 可用端点：0=通用池，1=官方客户端专用池。
		// 2026-09-23 起上游不再下发 ep=1（专用池也标成 0），该字段仅作历史兜底。
		AvailableEndpoint int `json:"available_endpoint"`
		// ProductID 商品 ID：209=200 档每日签到（官方客户端专用，本工具扣不到），
		// 208=150 档每日签到（通用）、221=每月登录（通用）。这是当前唯一能区分
		// 「专用/通用」的稳定判据（2026-09-23 三账号实测：209 的 used 恒为 0）。
		ProductID int `json:"product_id"`
		Quota     struct {
			CreditsLimit float64 `json:"credits_limit"`
		} `json:"quota"`
		// EntitlementID 条目唯一标识（如 "340864129538"/"checkin_20260817_..."），ledger 差分对账用。
		EntitlementID string `json:"entitlement_id"`
		PackageName   string `json:"package_name"`
		PackageType   string `json:"package_type"`
	} `json:"entitlement_base_info"`
	DisplayDesc string `json:"display_desc"`
	GroupName   string `json:"group_name"`
	GroupType   int    `json:"group_type"`
	// ExpireTime 到期 Unix 秒；上游对无到期条目下发 0。
	ExpireTime int64 `json:"expire_time"`
	Usage      struct {
		CreditsAmount float64 `json:"credits_amount"`
	} `json:"usage"`
}

// usable 判定该包是否属于本工具可消耗的额度池。
//
// 判据（2026-09-26 更新，issue #44）：只有 available_endpoint==1（上游显式声明的
// 专用端点池）不可用，其余一律可消耗。
//
// 历史沿革：
//   - 2026-09-18：专用池下发 ep=1，判据 = ep==0；
//   - 2026-09-23（f6f41a4）：上游不再下发 ep=1，改判 pid==209；
//   - 2026-09-26（issue #44）：pid==209 判据被证伪——pid=209 是「200 档每日签到」，
//     上游已把它升级为通用积分。本仓自有日志铁证：2026-09-23 15:20–16:10 该账号
//     连发 99 次对话，期间 remain（208/221 池）纹丝不动停在 3086，而「不可用」小计
//     从 2200 降到 1846（-354，正是那 99 次对话的消耗量）——
//     即**扣费实际就发生在这个被判为不可用的池上**。把它排除只会让
//     pool 按虚低的余额选号、面板把真实可用的积分标成「不可用」。
//     故撤回 pid==209 判据，仅保留 ep==1 作历史兜底（上游若重新显式声明则仍尊重）。
func (p entPackage) usable() bool {
	return p.EntitlementBaseInfo.AvailableEndpoint != 1
}

// fetchEntUsage 调用上游积分接口，返回全部条目 + 可消耗余额（仅 usable() 判定为可用的包）。
// 不可消耗余额由调用方对条目按 Usable 标记汇总（provider.Summarize），本函数不重复算。
//
// 可用性判据见 entPackage.usable：仅 available_endpoint==1 不可用（issue #44）。
// 早期实现用 group_type!=1 判定，会把「用户福利」等误计入；后改为
// available_endpoint==0，2026-09-23 起该字段也失效（专用池被标成 0），
// 一度改用 product_id==209，2026-09-26 证伪后撤回（详见 usable 注释）。
func (c *Client) fetchEntUsage(a *auth.Auth) ([]entPackage, int64, error) {
	req, err := http.NewRequest(http.MethodPost, c.ugBase()+EpEntUsage, bytes.NewReader([]byte(`{"require_usage":true}`)))
	if err != nil {
		return nil, 0, err
	}
	UgHeaders(req, a)
	data, err := c.doJSON(req)
	if err != nil {
		return nil, 0, err
	}
	var resp struct {
		UserEntitlementPackList []entPackage `json:"user_entitlement_pack_list"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, 0, fmt.Errorf("ent usage parse: %w", err)
	}
	var usable int64
	for _, p := range resp.UserEntitlementPackList {
		if p.usable() {
			usable += packRemain(p)
		}
	}
	return resp.UserEntitlementPackList, usable, nil
}

// packRemain 单个权益包的剩余额度（limit - used，负值钳 0）。
func packRemain(p entPackage) int64 {
	limit := int64(p.EntitlementBaseInfo.Quota.CreditsLimit)
	used := int64(p.Usage.CreditsAmount)
	if remain := limit - used; remain > 0 {
		return remain
	}
	return 0
}

// UserResourceDetail 查询 TraeWork 积分明细（每个套餐条目）。
// 返回的 remain 为可消耗余额（pool 路由依据），items 包含全部条目。
// 每个条目带 expire_at（到期日）与 usable（是否属于本工具可消耗的 ep=0 池）。
func (c *Client) UserResourceDetail(a *auth.Auth) (int64, []provider.ResourceItem, error) {
	packs, usable, err := c.fetchEntUsage(a)
	if err != nil {
		return 0, nil, err
	}
	items := make([]provider.ResourceItem, 0, len(packs))
	for _, p := range packs {
		// 零额度条目（如免费的 0 限额包）不展示：既无信息量，又会把列表搅得很长。
		if p.EntitlementBaseInfo.Quota.CreditsLimit <= 0 {
			continue
		}
		name := p.GroupName
		if name == "" {
			name = p.DisplayDesc
		}
		if name == "" {
			name = p.EntitlementBaseInfo.PackageName
		}
		if name == "" {
			name = p.EntitlementBaseInfo.PackageType
		}
		if name == "" {
			name = fmt.Sprintf("套餐 (group_type=%d)", p.GroupType)
		}
		items = append(items, provider.ResourceItem{
			Name:     name,
			Total:    int64(p.EntitlementBaseInfo.Quota.CreditsLimit),
			Used:     int64(p.Usage.CreditsAmount),
			Remain:   packRemain(p),
			ExpireAt: unixDate(p.ExpireTime),
			// entitlement_id 是上游稳定标识，供 ledger 差分对账（过期/消耗归因）
			Key:    p.EntitlementBaseInfo.EntitlementID,
			Usable: p.usable(),
		})
	}
	return usable, items, nil
}

// unixDate 把上游 Unix 秒转为 UTC+8 的 YYYY-MM-DD；0/负值（上游未下发到期时间）返回空串。
// unixDate 把 Unix 秒转为 **RFC3339 精确时刻**（UTC+8）；sec<=0（上游表示无到期）返回空串。
//
// 历史：旧实现返回 "YYYY-MM-DD"，丢了时分秒。traework 的每日签到 expire_time
// 实测是次日 "00:00:0x"（零点后几秒），而每月登录积分是 "23:59:59"——两种都有。
// 截断成日期后两者长得一样，面板无法区分「今晚就死」和「明晚才死」
// （2026-10-19 实测）。现在保留完整时刻供剩余时长分桶。
//
// 注：ledger 伪键用 entitlement_id（真 ID，不含日期），故本改动零抖动。
func unixDate(sec int64) string {
	if sec <= 0 {
		return ""
	}
	return time.Unix(sec, 0).In(softRateResetLoc).Format(time.RFC3339)
}

func (c *Client) GetUserInfo(a *auth.Auth) (uid, nickname, enterpriseID string, err error) {
	host := a.ApiHost
	if host == "" {
		host = c.oauthBase()
	}
	body := map[string]any{"ReqSource": "IDE", "IDEVersion": IdeVersion}
	raw, _ := json.Marshal(body)
	req, err := http.NewRequest(http.MethodPost, host+EpUserInfo, bytes.NewReader(raw))
	if err != nil {
		return "", "", "", err
	}
	OAuthHeaders(req)
	req.Header.Set("X-Cloudide-Token", a.JWT())
	data, err := c.doJSON(req)
	if err != nil {
		return "", "", "", err
	}
	var resp struct {
		Result struct {
			UserID       string `json:"UserID"`
			ScreenName   string `json:"ScreenName"`
			EnterpriseID string `json:"EnterpriseID"`
		} `json:"Result"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return "", "", "", fmt.Errorf("userinfo parse: %w", err)
	}
	return resp.Result.UserID, resp.Result.ScreenName, resp.Result.EnterpriseID, nil
}

func (c *Client) Classify(status int, body string) provider.ErrKind { return Classify(status, body) }
func (c *Client) Stream(w http.ResponseWriter, r io.Reader, model string) (map[string]any, error) {
	return StreamWithModel(w, r, model)
}
func (c *Client) Aggregate(r io.Reader, model string) (map[string]any, error) {
	return AggregateWithModel(r, model)
}

func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return s[:n]
	}
	return s
}

// jsonExtractModel 从 OpenAI 请求体中提取 model 字段；失败返回空串。
func jsonExtractModel(body []byte) (string, error) {
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		return "", err
	}
	if m, ok := obj["model"].(string); ok {
		return m, nil
	}
	return "", nil
}

// v5RenderVariables 把 v5 请求的 render_context.variables 组装成 JSON 字符串。
// 字段与 v5bridge.mjs 的 beijingClock + 变量注入对齐（CN 时区墙钟）。
func v5RenderVariables(uid, model, prompt string, now time.Time) string {
	cn := now.In(time.FixedZone("UTC+8", 8*60*60))
	weekdays := [...]string{"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"}
	date := cn.Format("2006-01-02")
	stamp := fmt.Sprintf("%s %02d:%02d:%02d, %s", cn.Format("20060102"), cn.Hour(), cn.Minute(), cn.Second(), weekdays[cn.Weekday()])
	vars := map[string]any{
		"agent_name": "Agent", "agent_type": "solo_agent", "is_solo_mode": true,
		"is_in_chat_mode": false, "is_in_plan_v2": true, "finish_tool_name": "finish",
		"response_can_be_text": true, "native_function_call": true, "is_auto_mode": false,
		"powered_by": model, "date": date, "current_time": stamp, "user_timezone": "Asia/Shanghai",
		"workspace_folder": "", "workspace_folders": "", "workspace_rule": "", "global_rule": "",
		"left_turns": nil, "enable_multi_agent_reader": false, "sub_agents": nil,
		"parent_agent_instruction": nil, "user_auto_run_prompt": nil,
		"custom_agent_prompt": nil, "system_type": "Windows", "locale": "zh-cn",
		"language_settings": "zh-cn", "environment_context": "", "os_version": "Windows 11 Pro",
		"available_commands": nil, "actived_environments": "", "supported_environments": "",
		"init_env_enabled": "true", "has_terminal_info": true, "max_terminals_count": 5,
		"available_terminals_count": 0,
		"available_terminals": "<available_terminal>\nNo available terminals. Running command will automatically create a new terminal.\n</available_terminal>",
		"terminal_shell_type": "powershell7+", "memory_info": nil, "project_chat_memory_folder": "",
		"chat_memory_folder": "", "project_id_for_chat_memory": "", "enable_chat_memory_with_history": false,
		"enable_todo_list": true, "empty_todo_list": true, "current_filename": "", "brand": "Trae",
		"hash_workspace": false, "hash_code": 0, "hash_file": 0, "hash_folder": 0, "is_command": false,
		"identifier": "", "is_inline_chat": false, "badge_clickable": true, "workspace_path": "",
		"file_path": nil, "is_workspace_folder_changed": false, "is_worktree": false, "home_dir": "",
		"unique_user_id": uid, "workspace_id": "", "user_data_dir": "", "skills_dir": nil,
		"vm_session_base_dir": nil, "work_dir": nil, "upload_dir": nil, "design_libraries_dir": nil,
		"enable_terminal_tool": nil, "enable_plan_mode": nil, "language": "",
		"raw_input": prompt, "input": prompt, "doc_type": "", "sandbox_mode_enabled": "true",
		"sandbox_filesystem_config": "", "sandbox_network_config": nil, "ralph_loop_context": nil,
		"is_scheduled_task": nil,
	}
	return mustJSON(vars)
}

// v5BuildBody 把 OpenAI chat 请求体改写为 v5/generate 未加密请求体（调用方随后 sealAgentBody 加密）。
//
// 参考 magpie v5bridge.mjs v5Request（trae2api-hub#50 / plugins#3031）：
//   - turn: {user_message_id, conversation_id, agent_run_id}
//   - run_context.agent: {model_name, config_name, agent_type, agent_id, function, ...}
//   - input.user_message: {messages: [{type:text, text_content: prompt}]}
//   - history_id_list: []
//   - options.reasoning_effort_level: light/high/extra_high
//   - capabilities: available_tool_list, mcp_tool_names, mcp_tools（MCP  deferred tools）
//
// 简化版：暂不处理多轮续跑（context_id/history_id_list 由上游下发，本实现不做跟 round 复用）；
// 工具调用按 v5 的 MCP deferred tools 协议声明，模型按 ToolSearch→DeferExecuteTool 两步调用，
// 由 v5SseXlate 在流内解析并回折为 SOLO tool_calls。
func v5BuildBody(src []byte, model string, tools []agentOfferedTool, effort string, now time.Time) []byte {
	var obj map[string]any
	if err := json.Unmarshal(src, &obj); err != nil || obj == nil {
		return nil
	}
	// 复用 agenttask 的管线：tool_choice 归一、$ref 内联、schema 规范化。
	normalizeToolChoice(obj)
	breakToolSchemaCycles(obj)
	normalizeTools(obj)

	prompt, system, _ := flattenAgentMessages(obj)
	if prompt == "" && system == "" {
		return nil
	}
	if system != "" {
		prompt = strings.TrimSpace(prompt + "\n\n[System]\n" + system)
	}

	// reasoning_effort 映射：v5 用 light/high/extra_high。
	effortLevel := "high"
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "low", "light", "minimal":
		effortLevel = "light"
	case "medium", "high", "default":
		effortLevel = "high"
	case "max", "xhigh", "extra_high":
		effortLevel = "extra_high"
	}

	// 推断努力程度：从客户端请求体的 reasoning_effort 字段读取。
	if re, ok := obj["reasoning_effort"]; ok {
		if reStr, ok := re.(string); ok && reStr != "" {
			effortLevel = effortLevelOf(reStr)
		}
	}

	now = now.UTC() // v5 时间戳用秒级，AAD 与 X-Requested-At 一致

	turnID := randHex(12)
	runID := "arun_" + randHex(10)

	// tools 声明为 MCP deferred tools。
	//
	// ⚠️ mcp_tools 的**形状**必须是 server 包装：{"server_name":..,"server_label":..,
	// "defer_loading":bool,"tools":[...]}。先前把工具条目直接铺在 mcp_tools 数组里
	// （无 server 包装），上游一律 400 {"code":4001,"message":"invalid request"}
	// ——2026-12-28 真机二分定位：同账号同密文，仅把 mcp_tools 换成 server 包装
	// 即从 4001 变 200；「整段去掉 capabilities」也是 200，说明是形状非法而非
	// 字段缺失（缺字段上游宽容，错形状上游拒绝）。
	//
	// available_tool_list 放**带前缀的完整标签**（mcp_codex_<tool>），
	// mcp_tool_names 放**裸工具名**（codex 服务器下的短名）——与社区
	// build_mcp_capabilities 的 bijective 映射一致：上游按完整标签挂载工具、
	// 按裸名在流里回指。
	clientToolNames := []string{}
	mcpToolDefs := []map[string]any{}
	availableToolList := []string{}
	for _, t := range tools {
		clientToolNames = append(clientToolNames, t.name)
		fullLabel := v5MCPPrefix + v5SafeToolName(t.name)
		mcpToolDefs = append(mcpToolDefs, map[string]any{
			"name":        v5SafeToolName(t.name),
			"label":       v5SafeToolName(t.name),
			"full_label":  fullLabel,
			"description": t.description,
			"input_schema": t.schema,
		})
		availableToolList = append(availableToolList, fullLabel)
	}
	mcpTools := []map[string]any{}
	if len(mcpToolDefs) > 0 {
		mcpTools = []map[string]any{
			{
				"server_name":   v5MCPServerName,
				"server_label":  v5MCPServerName,
				"defer_loading": false,
				"tools":         mcpToolDefs,
			},
		}
	}
	if len(tools) == 0 {
		availableToolList = []string{}
		clientToolNames = []string{}
		mcpTools = []map[string]any{}
	}

	body := map[string]any{
		"turn": map[string]any{
			"user_message_id": turnID,
			"conversation_id": strings.ReplaceAll(randHex(32), "-", ""),
			"agent_run_id":    runID,
		},
		"run_context": map[string]any{
			"agent": map[string]any{
				"model_name":      model,
				"config_name":     model,
				"agent_type":      "solo_agent",
				"agent_id":        "solo_agent",
				"function":        "solo_agent",
				"agent_name":      "Agent",
				"config_source":   1,
				"provider":        "",
				"is_custom_model": false,
			},
			"base_render_context": map[string]any{
				"render_context": map[string]any{
					"variables": v5RenderVariables("", model, prompt, now),
				},
			},
			"capabilities": map[string]any{
				"available_tool_list": availableToolList,
				"mcp_tool_names":      map[string]any{v5MCPServerName: clientToolNames},
				"mcp_tools":           mcpTools,
			},
		},
		"input": map[string]any{
			"user_message": map[string]any{
				"messages": []any{
					map[string]any{"type": "text", "text_content": prompt},
				},
				"skill_list_changed": false,
				"materials": map[string]any{
					"chat_memory_context": map[string]any{
						"user_profile":       nil,
						"project_memory":     nil,
						"recent_topics":      []any{},
					},
					"session_initial_items": nil,
				},
			},
		},
		"history_id_list": []any{},
		"options": map[string]any{
			"reasoning_effort_level": effortLevel,
		},
	}
	return mustJSON2bytes(body)
}

// v5SafeToolName 把客户端工具名规范成 MCP 工具可用标识（非字母数字下划线→下划线，
// 长度上限 48；超长时尾部接 6 位 sha1 摘要避免截断碰撞）。
// 与社区 _sanitize_tool_name 同口径。
func v5SafeToolName(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	s := strings.Trim(b.String(), "_")
	if s == "" {
		s = "tool"
	}
	if len(s) > 48 {
		sum := sha1.Sum([]byte(name))
		s = s[:41] + "_" + hex.EncodeToString(sum[:])[:6]
	}
	return s
}

// effortLevelOf 把客户端 reasoning_effort 值映射为 v5 等级。
func effortLevelOf(effort string) string {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "low", "light", "minimal":
		return "light"
	case "medium", "high", "default":
		return "high"
	case "max", "xhigh", "extra_high":
		return "extra_high"
	}
	return "high"
}

// aUIDPlaceholder 临时占位：v5RenderVariables 需要 uid，这里先用固定值，
// 后续从 auth.Auth 传入。此处保留以避免未引用错误，ChatStreamV5 内会替换。
func aUIDPlaceholder() string { return "" }

// ChatStreamV5 走 /api/agent/v5/generate（Trae CN 3.4.44 官方客户端通道，v5/generate）。
// 请求体与 agent-v3 相同的 AES-256-GCM 加密（sealAgentBody），头部不带 X-Helios/X-Medusa，
// 只带版本头（3.4.44 / 20261222）。上游 SSE 事件由 v5SseXlate 转译回 SOLO 事件流。
func (c *Client) ChatStreamV5(a *auth.Auth, body []byte, model string) (rc io.ReadCloser, status int, respBody []byte, err error) {
	// 从客户端请求体抽 tools 与 reasoning_effort。
	var obj map[string]any
	if json.Unmarshal(body, &obj) != nil || obj == nil {
		return nil, 0, nil, fmt.Errorf("traework v5: invalid request body")
	}
	tools := agentOfferedTools(obj)
	effort := ""
	if re, ok := obj["reasoning_effort"]; ok {
		if reStr, ok := re.(string); ok {
			effort = reStr
		}
	}
	if model == "" {
		if m, ok := obj["model"].(string); ok {
			model = strings.TrimSpace(m)
			model = strings.Split(model, "__")[0]
		}
	}
	if model == "" {
		model = DefaultConfigName
	}

	plain := v5BuildBody(body, model, tools, effort, time.Now())
	if plain == nil {
		return nil, 0, nil, fmt.Errorf("traework v5: body build failed (empty messages?)")
	}
	sealed, pin, at, serr := sealAgentBody(plain, time.Now())
	if serr != nil {
		return nil, 0, nil, serr
	}
	v5Host := c.V5Host
	if v5Host == "" {
		v5Host = V5Host
	}
	req, err := http.NewRequest(http.MethodPost, v5Host+EpV5Generate, strings.NewReader(sealed))
	if err != nil {
		return nil, 0, nil, err
	}
	V5Headers(req, a, pin, at)
	req, cancel := idle.WithCancel(req)
	hc := c.HTTP
	if c.StreamHTTP != nil {
		hc = c.StreamHTTP
	}
	resp, err := hc.Do(req)
	if err != nil {
		cancel()
		log.Printf("traework v5 uid=%s: transport error: %v", a.UID, err)
		return nil, 0, nil, err
	}
	if resp.StatusCode >= 400 {
		cancel()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		kind := Classify(resp.StatusCode, string(raw))
		log.Printf("traework v5 uid=%s: upstream %d %s body=%s", a.UID, resp.StatusCode, kind, truncate(string(raw), 200))
		return nil, resp.StatusCode, raw, nil
	}
	// 转译 goroutine：上游 v5 SSE → SOLO SSE。
	declared := agentDeclaredTools(body)
	pr, pw := io.Pipe()
	go func() {
		xerr := v5SseXlate(resp.Body, pw, declared)
		_ = resp.Body.Close()
		_ = pw.CloseWithError(xerr)
		cancel()
	}()
	return idle.Monitor(pr, c.IdleTimeout, cancel), resp.StatusCode, nil, nil
}

// V5Headers 给 v5/generate 请求加头：官方桌面客户端 3.4.x 头，不带 X-Helios/X-Medusa。
func V5Headers(req *http.Request, a *auth.Auth, pin, at string) {
	SOLOHeaders(req, a, true)
	trace := randHex(16)
	span := randHex(8)
	req.Header.Set("User-Agent", "TraeClient/TTNet")
	req.Header.Set("App-Version", V5ClientVersion)
	req.Header.Set("X-App-Version", V5ClientVersion)
	req.Header.Set("X-Ide-Version", V5ClientVersion)
	req.Header.Set("X-Ide-Version-Code", V5ClientCode)
	req.Header.Set("X-App-Version-Code", V5ClientCode)
	req.Header.Set("X-Ide-Version-Type", "stable")
	req.Header.Set("X-Plugin-Channel", "stable_cn")
	req.Header.Set("Package-Type", "stable_cn")
	req.Header.Set("X-Device-Type", "windows")
	req.Header.Set("X-Device-Cpu", "Intel")
	req.Header.Set("X-OS-Version", "Windows 11 Pro")
	req.Header.Set("X-Device-Brand", "All%20Series")
	req.Header.Set("X-User-Region", "CN")
	req.Header.Set("X-Harness", "1")
	req.Header.Set("X-Bridge-Transport", "aha")
	req.Header.Set("X-Agent-Host-Type", "0")
	req.Header.Set("X-Lgw-Req-Sdk-Type", "3")
	req.Header.Set("X-Custom-Trace-Id", trace)
	req.Header.Set("Traceparent", fmt.Sprintf("00-%s-%s-01", trace, span))
	// X-Trae-Request-ID 是 v5/generate 的**必填头**：缺它上游一律回
	// 400 {"code":4001,"message":"invalid request"}（2026-12-28 真机二分定位：
	// 同账号同体同密文，仅删此头即从 200 变 4001；其余头逐一叠加/删除均无此效应）。
	// 与 X-Custom-Trace-Id 不是一回事：后者是我们自己的链路追踪 id。
	req.Header.Set("X-Trae-Request-ID", fmt.Sprintf("%d", time.Now().UnixNano()))
	req.Header.Set("X-Request-Pin", pin)
	req.Header.Set("X-Requested-At", at)
	req.Header.Set("X-Requested-At-Ms", fmt.Sprintf("%d", time.Now().UnixMilli()))
}

// v5SseXlate 把上游 v5/generate SSE 转译为 SOLO SSE（output/token_usage/done/error）。
//
// 上游事件（magpie v5bridge.mjs v5Events）：
//   context_config   data:{"context_id":..}          —— 续跑会话标识（本实现不复用，只记）
//   output_text_delta  data:{"delta":"<正文增量>"}
//   reasoning_delta    data:{"delta":"<思考增量>"}
//   tool_call_delta    data:{"tool_call_id":..,"tool_name":..,"arguments_delta":<片段>}
//   token_usage        data:{...平铺 token 计数}
//   request_completion data:{"status":"completed","finish_reason":"stop|tool_calls|length",..}
//   error              data:{"code":..,"message":".."}
//
// 转译产物为既有 SOLO 事件（output/token_usage/done/error），下游
// StreamWithModel/AggregateWithModel 零感知。
//
// v5ToolCall v5 流内工具调用的聚合状态（参考 agenttask_sse.go agentToolCall）。
type v5ToolCall struct {
	id     string
	name   string
	pieces []string // arguments 片段
}

func v5SseXlate(r io.Reader, w io.Writer, declared map[string]bool) error {
	calls := map[string]*v5ToolCall{}
	order := []string{}
	usage := map[string]any{}
	finish := "stop"
	sawText := false
	done := false
	var textBuf strings.Builder

	br := bufio.NewReaderSize(r, 64*1024)
	bw := bufio.NewWriterSize(w, 16*1024)
	var (
		event string
		data  strings.Builder
	)
	flushFrame := func() error {
		if event == "" && data.Len() == 0 {
			return nil
		}
		evName := strings.TrimSpace(event)
		line := strings.TrimSpace(data.String())
		event, data = "", strings.Builder{}
		if evName == "" && line == "" {
			return nil
		}
		ev, err := v5OnFrame(evName, line, &calls, &order, &usage, &finish, &sawText, &done, &textBuf)
		if err != nil {
			return err
		}
		if ev != "" {
			if _, err = bw.WriteString(ev); err != nil {
				return err
			}
			return bw.Flush()
		}
		return nil
	}
	for {
		line, err := br.ReadString('\n')
		if e := v5ConsumeLine(strings.TrimRight(line, "\r\n"), &event, &data); e != nil {
			return e
		}
		if strings.TrimSpace(line) == "" {
			if e := flushFrame(); e != nil {
				return e
			}
		}
		if err == io.EOF {
			if e := flushFrame(); e != nil {
				return e
			}
			if !done {
				ev, _ := v5EmitEnd(&calls, &order, &usage, &finish, &done, &textBuf)
				if ev != "" {
					if _, e := bw.WriteString(ev); e != nil {
						return e
					}
					return bw.Flush()
				}
			}
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func v5ConsumeLine(line string, event *string, data *strings.Builder) error {
	switch {
	case strings.HasPrefix(line, "event:"):
		*event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
	case strings.HasPrefix(line, "data:"):
		data.WriteString(strings.TrimPrefix(line, "data:"))
	case strings.HasPrefix(line, "id:"), strings.HasPrefix(line, ":"), line == "":
	}
	return nil
}

func v5OnFrame(event, dataLine string,
	calls *map[string]*v5ToolCall,
	order *[]string, usage *map[string]any, finish *string, sawText *bool, done *bool, textBuf *strings.Builder) (string, error) {
	var d map[string]any
	if dataLine != "" {
		if err := json.Unmarshal([]byte(dataLine), &d); err != nil {
			return "", nil
		}
	}
	if event == "" {
		if name, ok := d["event"].(string); ok {
			event = name
		}
	}
	switch event {
	case "error":
		code := agentNum(d, "code")
		msg, _ := d["message"].(string)
		if msg == "" {
			msg, _ = d["msg"].(string)
		}
		return soloEvent("error", map[string]any{"code": code, "message": msg}), nil
	case "context_config":
		// 续跑会话标识，本实现不复用，忽略。
		return "", nil
	case "output_text_delta":
		if delta, ok := d["delta"].(string); ok && delta != "" {
			*sawText = true
			textBuf.WriteString(delta)
		}
		return "", nil
	case "reasoning_delta":
		if delta, ok := d["delta"].(string); ok && delta != "" {
			return soloEvent("output", map[string]any{"reasoning_content": delta, "response": ""}), nil
		}
		return "", nil
	case "tool_call_delta":
		id := agentStr(d, "tool_call_id", "id", "index")
		name := agentStr(d, "tool_name", "name")
		delta := ""
		if ad, ok := d["arguments_delta"].(string); ok {
			delta = ad
		}
		key := id
		if key == "" {
			key = "name:" + name
		}
		c, ok := (*calls)[key]
		if !ok {
			c = &v5ToolCall{id: id, name: name}
			(*calls)[key] = c
			*order = append(*order, key)
		}
		if name != "" {
			c.name = name
		}
		if delta != "" {
			c.pieces = append(c.pieces, delta)
		}
		return "", nil
	case "token_usage":
		if u := normalizeAgentUsage(d); u != nil {
			*usage = u
		}
		return "", nil
	case "request_completion":
		*done = true
		if f, ok := d["finish_reason"].(string); ok && f != "" {
			*finish = agentFinishReason(f)
		} else if s, ok := d["status"].(string); ok && s == "completed" {
			*finish = "stop"
		}
		return v5EmitEnd(calls, order, usage, finish, done, textBuf)
	}
	return "", nil
}

func v5EmitEnd(
	calls *map[string]*v5ToolCall,
	order *[]string, usage *map[string]any, finish *string, done *bool, textBuf *strings.Builder) (string, error) {
	var sb strings.Builder
	var toolCalls []any
	for _, key := range *order {
		c := (*calls)[key]
		name, args := v5UnwrapCall(c)
		if name == "" {
			continue
		}
		toolCalls = append(toolCalls, map[string]any{
			"id":    c.id,
			"type":  "function",
			"function": map[string]any{
				"name":      name,
				"arguments": args,
			},
		})
	}

	// 文本协议解析：v5 上游在 deferred-tool 模式下不回原生 tool_call，
	// 而是把工具调用写成文本 <invoke name="..."><parameter name="...">...</parameter></invoke>。
	// 这里把文本缓冲区中的 <invoke> 块解析成原生 tool_calls，以便客户端执行。
	text := ""
	if textBuf != nil {
		text = textBuf.String()
	}
	textCalls, leftover := v5ParseTextInvokes(text)
	if len(textCalls) > 0 {
		toolCalls = append(toolCalls, textCalls...)
		*finish = "tool_calls"
	}
	// 先输出非 invoke 的文本（如果有）
	if strings.TrimSpace(leftover) != "" {
		sb.WriteString(soloEvent("output", map[string]any{"response": leftover}))
	}
	if len(toolCalls) > 0 {
		sb.WriteString(soloEvent("output", map[string]any{"response": "", "tool_calls": toolCalls}))
	}
	if *usage != nil {
		sb.WriteString(soloEvent("token_usage", *usage))
	}
	sb.WriteString(soloEvent("done", map[string]any{"finish_reason": *finish}))
	return sb.String(), nil
}

// v5ParseTextInvokes 从文本中解析 <invoke name="...">...</invoke> 块，
// 返回 tool_calls 列表和剩余非-invoke 文本（**包括** invoke 块之前的正文）。
func v5ParseTextInvokes(text string) ([]any, string) {
	var calls []any
	remaining := text
	var plain strings.Builder
	// 匹配 <invoke name="...">...</invoke>
	for {
		start := strings.Index(remaining, "<invoke")
		if start < 0 {
			break
		}
		// 找 </invoke>
		end := strings.Index(remaining[start:], "</invoke>")
		if end < 0 {
			break
		}
		end += start + len("</invoke>")
		block := remaining[start:end]
		// ⚠️ invoke 块**之前**的正文必须保留（模型常先说一句再调工具）；
		// 原实现直接 remaining = remaining[end:] 会把前面的正文整段丢掉。
		plain.WriteString(remaining[:start])
		remaining = remaining[end:]

		// 解析 name 属性
		name := ""
		if idx := strings.Index(block, "name="); idx >= 0 {
			rest := block[idx+5:]
			// 支持 name="..." 或 name='...'
			if len(rest) > 0 && (rest[0] == '"') {
				quote := rest[0]
				endQ := strings.IndexByte(rest[1:], quote)
				if endQ >= 0 {
					name = rest[1 : 1+endQ]
				}
			}
		}
		if name == "" {
			continue
		}

		// 解析 <parameter name="...">value</parameter>
		args := map[string]any{}
		paramStart := 0
		for {
			pidx := strings.Index(block[paramStart:], "<parameter")
			if pidx < 0 {
				break
			}
			pidx += paramStart
			// 找 name 属性
			pname := ""
			if nidx := strings.Index(block[pidx:], "name="); nidx >= 0 {
				nidx += pidx + 5
				if nidx < len(block) && (block[nidx] == '"') {
					quote := block[nidx]
					endQ := strings.IndexByte(block[nidx+1:], quote)
					if endQ >= 0 {
						pname = block[nidx+1 : nidx+1+endQ]
					}
				}
			}
			// 找 </parameter>
			pend := strings.Index(block[pidx:], "</parameter>")
			if pend < 0 {
				break
			}
			pend += pidx
			// 提取 value
			valStart := strings.Index(block[pidx:], ">")
			if valStart >= 0 {
				valStart += pidx + 1
				val := strings.TrimSpace(block[valStart:pend])
				if pname != "" {
					args[pname] = val
				}
			}
			paramStart = pend + len("</parameter>")
		}

		argsJSON, _ := json.Marshal(args)
		// 还原客户端工具名：上游文本协议里写的是挂载时的完整标签
		// （mcp_codex_<name>），客户端只认自己声明的裸名，不剥前缀就是“未知工具”。
		// 与原生 tool_call 路径（v5UnwrapCall）的剥前缀口径保持一致。
		callName := name
		if strings.HasPrefix(callName, v5MCPPrefix) {
			callName = strings.TrimPrefix(callName, v5MCPPrefix)
		}
		calls = append(calls, map[string]any{
			"id":    fmt.Sprintf("v5-text-%d", len(calls)),
			"type":  "function",
			"function": map[string]any{
				"name":      callName,
				"arguments": string(argsJSON),
			},
		})
	}

	// 非-invoke 文本 = invoke 块之前的正文 + 最后一块之后的尾巴
	plain.WriteString(remaining)
	return calls, plain.String()
}

func v5UnwrapCall(c *v5ToolCall) (string, string) {
	name := c.name
	argsStr := strings.TrimSpace(strings.Join(c.pieces, ""))
	var argsObj map[string]any
	if argsStr != "" {
		if json.Unmarshal([]byte(argsStr), &argsObj) != nil {
			argsObj = nil
		}
	}
	if name == "DeferExecuteTool" && argsObj != nil {
		tn := agentStr(argsObj, "toolName", "tool_name", "name")
		if tn != "" {
			name = tn
		}
		switch a := argsObj["params"].(type) {
		case string:
			var m map[string]any
			if json.Unmarshal([]byte(a), &m) == nil {
				argsObj = m
			}
		case map[string]any:
			argsObj = a
		case nil:
			argsObj = map[string]any{}
		}
	}
	// 还原客户端工具名：上游按挂载时的完整标签回指（mcp_codex_<name>），
	// 客户端只认自己声明的裸名，不还原就是“未知工具”。
	if strings.HasPrefix(name, v5MCPPrefix) {
		name = strings.TrimPrefix(name, v5MCPPrefix)
	}
	if name == "" {
		return "", ""
	}
	if argsObj != nil {
		return name, string(mustJSON2bytes(argsObj))
	}
	return name, ""
}
