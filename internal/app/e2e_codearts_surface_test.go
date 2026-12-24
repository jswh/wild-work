// e2e_codearts_surface_test.go CodeArts 思考档位在**模型面与入口面**的 story
// （spec 的 US-04..US-16）：客户端从 /v1/models 能不能看出这个模型有哪三档、
// 面板看到的是不是同一份、别名是否继承、两条兼容入口是否也能把档位送到上游、
// 关闭思考是否走 thinking 对象、以及面板保存后**下一个请求**是否真的变了。
//
// 与 e2e_codearts_outbound_test.go 共用同一套装配（harness）与假上游（fake）；
// 出站档位归一本身在那里验，这里验的是「档位这件事在其它面上有没有掉」。
package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wild-work/internal/config"
)

// caSpecVersion spec D6「版本不 bump」的期望值。刻意写**字面量**而不是引用 `Version`
// 常量：用常量断言等于「自己和自己比」，永远绿也永远证明不了任何事。将来正常发版时
// 应同步改这里（连同 spec），否则本用例红是**正确**的——它在提醒你「spec 说这次不动版本」。
// 2026-12-16 合入上游 v2.15.3（merge upstream/master 22c490c）随版本基线更新：2.15.1 → 2.15.3。
// 2026-12-24 合入上游 v2.15.4（merge upstream/master 1afa528）随版本基线更新：2.15.3 → 2.15.4。
const caSpecVersion = "2.15.4"

// US-04 模型面：客户端从 /v1/models 就能看到「这个模型有 low/high/max 三档」
// ---------------------------------------------------------------------------
func TestE2E_CAModelSurfaceDeclaresEfforts(t *testing.T) {
	env := newCAEnv(t, caOptions{Accounts: 1})

	entry := env.modelByID("codearts/glm-5.3-flash")
	if entry == nil {
		t.Fatalf("/v1/models 没有 codearts/glm-5.3-flash；实际 %v", env.modelIDs())
	}
	if entry["supports_reasoning"] != true {
		t.Errorf("supports_reasoning = %v，want true（客户端据此才敢发 reasoning_effort）", entry["supports_reasoning"])
	}
	reasoning, _ := entry["reasoning"].(map[string]any)
	if reasoning == nil {
		t.Fatalf("缺少 reasoning 对象：%v", entry)
	}
	if got := caStrings(reasoning["supported_efforts"]); !caEqualStrings(got, caEfforts) {
		t.Errorf("supported_efforts = %v，want %v", got, caEfforts)
	}
	// R49 / spec Q9：上游没有声明默认档与「能否关闭思考」⇒ 这两项必须缺席，不能编造。
	for _, absent := range []string{"default_effort", "can_disable_thinking", "mandatory"} {
		if v, has := reasoning[absent]; has {
			t.Errorf("reasoning.%s 不应出现（上游未声明，R49），实际 %v", absent, v)
		}
	}
	// 客户端靠 supported_parameters 判断能否发这两个参数（R124）。
	params := caStrings(entry["supported_parameters"])
	if !caContains(params, "reasoning") || !caContains(params, "reasoning_effort") {
		t.Errorf("supported_parameters = %v，want 含 reasoning 与 reasoning_effort", params)
	}
	// 渠道级声明（spec §4）：16 条目**个个**都宣告三档，不做逐模型建表。
	for _, id := range env.modelIDs() {
		m := env.modelByID(id)
		r, _ := m["reasoning"].(map[string]any)
		if r == nil {
			t.Errorf("%s 未宣告思考档位（渠道级声明应覆盖全部模型）", id)
			continue
		}
		if got := caStrings(r["supported_efforts"]); !caEqualStrings(got, caEfforts) {
			t.Errorf("%s supported_efforts = %v，want %v", id, got, caEfforts)
		}
	}
}

// ---------------------------------------------------------------------------
// US-05 上游目录挂了也要宣告（静态兜底是同一条真相）
// ---------------------------------------------------------------------------
func TestE2E_CAModelSurfaceStaticFallback(t *testing.T) {
	fake := newCAFake(t)
	fake.setBuiltinStatus(500) // 目录接口故障 ⇒ 渠道回退静态表
	env := newCAEnv(t, caOptions{Accounts: 1, Fake: fake})

	// 静态表独有条目（不在假目录里）：它只能来自 staticCatalog。
	entry := env.modelByID("codearts/deepseek-v4-pro")
	if entry == nil {
		t.Fatalf("目录故障时应回退静态表并列出 deepseek-v4-pro；实际 %v", env.modelIDs())
	}
	reasoning, _ := entry["reasoning"].(map[string]any)
	if reasoning == nil {
		t.Fatalf("静态兜底条目缺少 reasoning 对象：%v", entry)
	}
	if got := caStrings(reasoning["supported_efforts"]); !caEqualStrings(got, caEfforts) {
		t.Errorf("静态兜底 supported_efforts = %v，want %v（只有动态表宣告最典型的漏网）", got, caEfforts)
	}
}

// ---------------------------------------------------------------------------
// US-06 面板看到的与客户端看到的是同一份（/api/fees ⇄ /v1/models 同源）
// ---------------------------------------------------------------------------
func TestE2E_CAPanelFeesMirrorModelSurface(t *testing.T) {
	env := newCAEnv(t, caOptions{Accounts: 1})

	rows := env.feesChannel("codearts")
	if len(rows) == 0 {
		t.Fatal("/api/fees 没有 codearts 渠道分组（面板看不到任何模型）")
	}
	row := env.feeRow("codearts", "glm-5.3-flash")
	if row == nil {
		t.Fatalf("/api/fees 缺 glm-5.3-flash 行；实际 %v", caModelNames(rows))
	}
	if got := caStrings(row["reasoning_efforts"]); !caEqualStrings(got, caEfforts) {
		t.Errorf("费率行 reasoning_efforts = %v，want %v（面板档位小字直接取它）", got, caEfforts)
	}
	// 默认档同样必须缺席（不编造）。
	if v, has := row["default_reasoning_effort"]; has && asString(v) != "" {
		t.Errorf("费率行不该有默认档（上游未声明），实际 %v", v)
	}
	// 每一行都要带档位：只补了一处（modelInfos 或 mergeCatalog）时这里是漏网点。
	for _, r := range rows {
		if got := caStrings(r["reasoning_efforts"]); !caEqualStrings(got, caEfforts) {
			t.Errorf("%s 费率行 reasoning_efforts = %v，want %v", asString(r["model"]), got, caEfforts)
		}
	}
}

// caModelNames 取费率行里的裸模型名（失败信息用）。
func caModelNames(rows []map[string]any) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, asString(r["model"]))
	}
	return out
}

// ---------------------------------------------------------------------------
// US-07 别名链路：线上常用的 developer/devops 与真实模型完全同能力
// ---------------------------------------------------------------------------
func TestE2E_CAAliasInheritsEfforts(t *testing.T) {
	rules := []config.ModelFallbackRule{
		{From: "codearts/glm-5.3-flash", To: []string{"codearts/deepseek-v4.1-flash"}, Name: "developer"},
		{From: "codearts/kimi-k3", To: []string{"codearts/glm-5.3"}, Name: "devops"},
	}
	env := newCAEnv(t, caOptions{Accounts: 1, Fallbacks: rules})

	// (a) 模型面：别名条目自带 alias 指向，且能力字段与主力逐字段一致。
	for _, tc := range []struct{ alias, target string }{
		{"developer", "codearts/glm-5.3-flash"},
		{"devops", "codearts/kimi-k3"},
	} {
		entry := env.modelByID(tc.alias)
		if entry == nil {
			t.Fatalf("/v1/models 缺别名 %q；实际 %v", tc.alias, env.modelIDs())
		}
		if got := asString(entry["alias"]); got != tc.target {
			t.Errorf("%s.alias = %q，want %q", tc.alias, got, tc.target)
		}
		reasoning, _ := entry["reasoning"].(map[string]any)
		if reasoning == nil {
			t.Fatalf("%s 未继承 reasoning 对象（客户端会因此不发档位）：%v", tc.alias, entry)
		}
		if got := caStrings(reasoning["supported_efforts"]); !caEqualStrings(got, caEfforts) {
			t.Errorf("%s supported_efforts = %v，want %v（别名不得另写一份能力）", tc.alias, got, caEfforts)
		}
		if entry["supports_reasoning"] != true {
			t.Errorf("%s supports_reasoning = %v，want true", tc.alias, entry["supports_reasoning"])
		}
	}

	// (b) 对话：打别名 + medium ⇒ 上游收到主力模型名 + 归一后的 high，
	// 并且用户能在日志里看到「别名解析到哪」。
	status, resp := caChat(env, "developer", `,"reasoning_effort":"medium"`)
	if status != 200 {
		t.Fatalf("别名对话 status=%d：%s", status, truncateForLog([]byte(resp)))
	}
	body := env.ca.lastChatBody(t)
	if got := asString(body["model"]); got != "glm-5.3-flash" {
		t.Errorf("上游 model = %q，want glm-5.3-flash（别名必须解析成主力）", got)
	}
	if got := asString(body["reasoning_effort"]); got != "high" {
		t.Errorf("别名 + medium ⇒ 上游 reasoning_effort = %q，want high", got)
	}
	if !caLogContains(t, env, "alias resolved: developer -> codearts/glm-5.3-flash") {
		t.Errorf("app.log 缺别名解析留痕（用户排障时靠它确认走的是哪条链）")
	}
}

// ---------------------------------------------------------------------------
// US-08 走 OpenAI Responses / Anthropic 两条兼容入口时，档位同样到达上游
// ---------------------------------------------------------------------------
func TestE2E_CACompatEntriesForwardEffort(t *testing.T) {
	env := newCAEnv(t, caOptions{Accounts: 1, Compat: true})

	// (a) Responses：reasoning.effort（新版形状）→ 上游 reasoning_effort，且 reasoning 对象不转发。
	status, raw, _ := env.rawPOST("/v1/responses",
		`{"model":"codearts/glm-5.3-flash","stream":false,"reasoning":{"effort":"low"},"input":"hi"}`)
	if status != 200 {
		t.Fatalf("/v1/responses status=%d：%s", status, truncateForLog(raw))
	}
	body := env.ca.lastChatBody(t)
	if got := asString(body["reasoning_effort"]); got != "low" {
		t.Errorf("Responses 入口：上游 reasoning_effort = %q，want low", got)
	}
	if _, has := body["reasoning"]; has {
		t.Error("上游不该收到 reasoning 对象（已折叠成 reasoning_effort，重复语义）")
	}

	// (b) Responses 的旧形状 reasoning_effort 也要认（客户端版本不一）。
	status, raw, _ = env.rawPOST("/v1/responses",
		`{"model":"codearts/glm-5.3-flash","stream":false,"reasoning_effort":"max","input":"hi"}`)
	if status != 200 {
		t.Fatalf("/v1/responses(旧形状) status=%d：%s", status, truncateForLog(raw))
	}
	if got := asString(env.ca.lastChatBody(t)["reasoning_effort"]); got != "max" {
		t.Errorf("Responses 旧形状：上游 reasoning_effort = %q，want max", got)
	}

	// (c) Anthropic Messages：thinking.enabled 由兼容层折成 effort=medium ⇒ 上游 high
	// （Anthropic 协议本身没有 effort 字段，这一档是兼容层给的兜底档位）。
	status, raw, _ = env.rawPOST("/v1/messages",
		`{"model":"codearts/glm-5.3-flash","max_tokens":64,"thinking":{"type":"enabled"},`+
			`"messages":[{"role":"user","content":"hi"}]}`)
	if status != 200 {
		t.Fatalf("/v1/messages status=%d：%s", status, truncateForLog(raw))
	}
	body = env.ca.lastChatBody(t)
	if got := asString(body["reasoning_effort"]); got != "high" {
		t.Errorf("Anthropic thinking.enabled ⇒ 上游 reasoning_effort = %q，want high（medium 升档）", got)
	}
	if thinking, _ := body["thinking"].(map[string]any); thinking == nil {
		t.Errorf("Anthropic thinking 对象应原样透传给渠道（渠道自己决定怎么用），实际 %#v", body["thinking"])
	}
}

// ---------------------------------------------------------------------------
// US-09 「关闭思考」走 thinking 对象，不是靠 effort 取值
// ---------------------------------------------------------------------------
func TestE2E_CAThinkingDisabledNotSentAsEffort(t *testing.T) {
	env := newCAEnv(t, caOptions{Accounts: 1})

	status, resp := caChat(env, "codearts/glm-5.3-flash", `,"thinking":{"type":"disabled"}`)
	if status != 200 {
		t.Fatalf("status=%d：%s", status, truncateForLog([]byte(resp)))
	}
	body := env.ca.lastChatBody(t)
	thinking, _ := body["thinking"].(map[string]any)
	if thinking == nil {
		t.Fatalf("上游必须收到 thinking 对象（关闭思考的唯一通路），实际 body=%v", body)
	}
	if got := asString(thinking["type"]); got != "disabled" {
		t.Errorf("thinking.type = %q，want disabled", got)
	}
	// 关键：哨兵串/关闭语义**绝不**能被当成 effort 发出去（pi 插件的 off 映射是
	// "disabled" 哨兵串，只用于让 pi 发 thinking，不会被当档位）。
	if v, has := body["reasoning_effort"]; has {
		t.Errorf("关闭思考时不该同时发 reasoning_effort，实际 %#v", v)
	}
}

// ---------------------------------------------------------------------------
// US-10 「思考档位归一」是 codearts 私有的：其它渠道收到的档位原样不动
// ---------------------------------------------------------------------------
func TestE2E_CAOtherChannelsUntouched(t *testing.T) {
	custom := newCACustomFake(t)
	env := newCAEnv(t, caOptions{Accounts: 1, Custom: custom})

	status, raw, _ := env.chat(`{"model":"probe/probe-model","stream":false,"reasoning_effort":"medium",` +
		`"messages":[{"role":"user","content":"hi"}]}`)
	if status != 200 {
		t.Fatalf("自定义渠道对话 status=%d：%s", status, truncateForLog(raw))
	}
	if got := custom.count(); got != 1 {
		t.Fatalf("自定义渠道假上游收到 %d 次请求，want 1", got)
	}
	body := custom.lastBody(t)
	if got := asString(body["reasoning_effort"]); got != "medium" {
		t.Errorf("自定义渠道上游 reasoning_effort = %q，want 原样 medium（映射只属于 codearts）", got)
	}
	// codearts 假上游一次都不该被这条请求碰到。
	if n := len(env.ca.chats()); n != 0 {
		t.Errorf("自定义渠道请求不该打到 codearts 上游，实际 %d 次", n)
	}
}

// ---------------------------------------------------------------------------
// US-11 版本号不因本特性而 bump（spec D6）
// ---------------------------------------------------------------------------
func TestE2E_CAVersionNotBumped(t *testing.T) {
	env := newCAEnv(t, caOptions{Accounts: 1})

	resp, raw := env.get("/api/state")
	if resp.StatusCode != 200 {
		t.Fatalf("/api/state = %d：%s", resp.StatusCode, truncateForLog(raw))
	}
	st := jsonMap(t, raw)
	if got := asString(st["version"]); got != caSpecVersion {
		t.Errorf("面板版本 = %q，want %q（spec D6：本特性不 bump 版本；若本轮之后确实发了新版，请连同 spec 一起更新本断言）", got, caSpecVersion)
	}
}

// ---------------------------------------------------------------------------
// US-12 面板「思考强度」注入与客户端显式档位互不覆盖
// ---------------------------------------------------------------------------
func TestE2E_CAPanelEffortInjectionCoexists(t *testing.T) {
	// 面板配置：该模型默认 max（用户在设置里填的「出站注入」默认档）。
	env := newCAEnv(t, caOptions{
		Accounts:         1,
		ReasoningEfforts: map[string]string{"codearts/glm-5.3-flash": "max"},
	})

	// (a) 客户端没说话 ⇒ 面板配置的档位被注入，且照常归一后到达上游。
	status, resp := caChat(env, "codearts/glm-5.3-flash", "")
	if status != 200 {
		t.Fatalf("status=%d：%s", status, truncateForLog([]byte(resp)))
	}
	if got, has := caUpstreamEffort(t, env); !has || got != "max" {
		t.Errorf("未传档位时应注入面板配置的 max，上游实际 %v (exists=%v)", got, has)
	}

	// (b) 客户端显式传了 ⇒ 一律不覆盖（连"看起来更好"的映射也不做）。
	for _, client := range []string{"low", "medium"} {
		status, resp := caChat(env, "codearts/glm-5.3-flash", `,"reasoning_effort":"`+client+`"`)
		if status != 200 {
			t.Fatalf("%s: status=%d：%s", client, status, truncateForLog([]byte(resp)))
		}
		want := client
		if client == "medium" {
			want = "high"
		}
		if got, has := caUpstreamEffort(t, env); !has || got != want {
			t.Errorf("客户端显式 %q 被面板注入覆盖了？上游收到 %v (exists=%v)，want %q", client, got, has, want)
		}
	}
}

// ---------------------------------------------------------------------------
// US-13 档位特性不影响流本身的完整性（用户能看到正常回答）
// ---------------------------------------------------------------------------
func TestE2E_CAStreamIntegrityWithEffort(t *testing.T) {
	fake := newCAFake(t)
	fake.chatContent = "思考档位测试正文"
	env := newCAEnv(t, caOptions{Accounts: 2, Fake: fake})

	status, resp := caChat(env, "codearts/glm-5.3-flash", `,"reasoning_effort":"high"`)
	if status != 200 {
		t.Fatalf("status=%d：%s", status, truncateForLog([]byte(resp)))
	}
	text, models := sseDeltas([]byte(resp))
	if !strings.Contains(text, "思考档位测试正文") {
		t.Errorf("正文没到客户端：%q", text)
	}
	if len(models) != 1 || !models["codearts/glm-5.3-flash"] {
		t.Errorf("流里的 model 应只有客户端请求名，实际 %v", models)
	}
	if strings.Contains(resp, "data:[DONE]") {
		t.Error("上游的 `data:[DONE]` 必须归一成 `data: [DONE]`（否则通用解析器认不出来）")
	}
	// 会话坑位必须还回去（R145）：对话结束后对该会话发一次 idle 心跳。
	// 不还的话第二个请求起就会撞「并发会话数已达上限」。
	if n := fake.heartbeatCount(); n != 1 {
		t.Errorf("对话结束后应发 1 次 idle 心跳，实际 %d 次", n)
	}

	// 第二个请求（换号/同号均可）：证明坑位确实被释放、流式链路可复用。
	status, resp2 := caChat(env, "codearts/glm-5.3-flash", `,"reasoning_effort":"low"`)
	if status != 200 {
		t.Fatalf("第二次对话 status=%d：%s", status, truncateForLog([]byte(resp2)))
	}
	if got := fake.heartbeatCount(); got != 2 {
		t.Errorf("两次对话应各发一次心跳，实际 %d 次", got)
	}
}

// ---------------------------------------------------------------------------
// US-14 非流式聚合同样吃到档位（客户端把 stream 关掉时行为一致）
// ---------------------------------------------------------------------------
func TestE2E_CAEffortOnNonStream(t *testing.T) {
	env := newCAEnv(t, caOptions{Accounts: 1})

	status, raw := func() (int, []byte) {
		s, b, _ := env.chat(`{"model":"codearts/glm-5.3-flash","stream":false,"reasoning_effort":"xhigh",` +
			`"messages":[{"role":"user","content":"hi"}]}`)
		return s, b
	}()
	if status != 200 {
		t.Fatalf("非流式 status=%d：%s", status, truncateForLog(raw))
	}
	resp := jsonMap(t, raw)
	if got := asString(resp["model"]); got != "codearts/glm-5.3-flash" {
		t.Errorf("非流式响应 model = %q，want 客户端请求名", got)
	}
	choices := caSlice(resp["choices"])
	if len(choices) != 1 {
		t.Fatalf("非流式响应应有 1 个 choice，实际 %d：%s", len(choices), truncateForLog(raw))
	}
	if got := asString(env.ca.lastChatBody(t)["reasoning_effort"]); got != "max" {
		t.Errorf("非流式路径：上游 reasoning_effort = %q，want max（xhigh 升档）", got)
	}
}

// ---------------------------------------------------------------------------
// 小工具
// ---------------------------------------------------------------------------

func caContains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// caLogContains 断言 data/app.log 里出现过某行片段（用户/排障者能看到的证据面）。
func caLogContains(t *testing.T, env *caEnv, want string) bool {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(env.logDir, "app.log"))
	if err != nil {
		t.Fatalf("读 app.log 失败: %v", err)
	}
	return strings.Contains(string(raw), want)
}

// ---------------------------------------------------------------------------
// US-15 出站 model 必须是上游注册的原样 id（R176）——档位与 model 同一具 body 发出，
// model 写错时「档位生效」这件事就无从谈起（上游根本不认这个请求）。
// ---------------------------------------------------------------------------
func TestE2E_CAUpstreamModelRewriteWithEffort(t *testing.T) {
	env := newCAEnv(t, caOptions{Accounts: 1})

	// 假目录下发的是 `deepseek-v4.1-flash-1017`（带日期后缀），客户端用的是归一化裸名。
	// 静态兜底表里也记着这条映射 ⇒ 即便目录拉不到，出站也要回写原样 id。
	status, resp := caChat(env, "codearts/deepseek-v4.1-flash", `,"reasoning_effort":"high"`)
	if status != 200 {
		t.Fatalf("status=%d：%s", status, truncateForLog([]byte(resp)))
	}
	body := env.ca.lastChatBody(t)
	if got := asString(body["model"]); got != "deepseek-v4.1-flash-1017" {
		t.Errorf("上游 model = %q，want deepseek-v4.1-flash-1017（归一化 id 出站必须回写原样，R176）", got)
	}
	// 响应对客户端仍回填**客户端请求的那个名字**（上游 id 不外泄）。
	if !strings.Contains(resp, "codearts/deepseek-v4.1-flash") {
		t.Error("响应 model 应回填客户端请求名（归一化 id），不是上游原样 id")
	}
	if got := asString(body["reasoning_effort"]); got != "high" {
		t.Errorf("同一具 body 上的 reasoning_effort = %q，want high", got)
	}
}

// ---------------------------------------------------------------------------
// US-16 面板保存「思考强度」后热生效（不重启）：efSyncer 必须把新表推给内层 handler
// ---------------------------------------------------------------------------
// 为什么这条必须在 go 层：面板套件只能看到「配置落盘 + /api/state 回显」，而
// /api/state 读的就是配置 —— 热更新断线（efSyncer 没推）在那一层**完全不可见**。
// 唯一能证明「已经生效」的证据是**下一个请求的出站 body**。
func TestE2E_CAPanelEffortHotApplies(t *testing.T) {
	env := newCAEnv(t, caOptions{Accounts: 1})

	// 初始：没配置 ⇒ 客户端不传档位时上游收不到 reasoning_effort。
	if _, has := caPlainEffort(t, env); has {
		t.Fatal("未配置时上游不该收到 reasoning_effort（基线）")
	}

	// 面板保存（真 HTTP 入口）→ App.SetReasoningEfforts → efSyncer → handler.SetReasoningEfforts。
	save := func(efforts map[string]string) {
		t.Helper()
		payload, err := json.Marshal(map[string]any{"efforts": efforts})
		if err != nil {
			t.Fatalf("序列化失败: %v", err)
		}
		status, raw, _ := env.rawPOST("/api/config/reasoning_efforts", string(payload))
		if status != 200 {
			t.Fatalf("保存思考强度 status=%d：%s", status, truncateForLog(raw))
		}
	}
	save(map[string]string{"codearts/glm-5.3-flash": "max"})
	if got, has := caPlainEffort(t, env); !has || got != "max" {
		t.Errorf("保存后下一个请求应注入 max（热生效），上游实际 %v (exists=%v)", got, has)
	}

	// 改值再验一次（避免「首帧缓存」式的假通过），随后清空验证注入器随之关闭。
	save(map[string]string{"codearts/glm-5.3-flash": "low"})
	if got, has := caPlainEffort(t, env); !has || got != "low" {
		t.Errorf("改值后应立即按 low 注入，上游实际 %v (exists=%v)", got, has)
	}
	save(map[string]string{})
	if v, has := caPlainEffort(t, env); has {
		t.Errorf("清空映射后不该再注入，上游实际 %#v", v)
	}
}

// caPlainEffort 发一次**不带**任何档位字段的对话，返回上游收到的 reasoning_effort。
// 「客户端没说话」正是面板注入该出手的唯一场景。
func caPlainEffort(t *testing.T, env *caEnv) (any, bool) {
	t.Helper()
	status, resp := caChat(env, "codearts/glm-5.3-flash", "")
	if status != 200 {
		t.Fatalf("status=%d：%s", status, truncateForLog([]byte(resp)))
	}
	body := env.ca.lastChatBody(t)
	v, has := body["reasoning_effort"]
	return v, has
}
