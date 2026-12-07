// e2e_codearts_outbound_test.go CodeArts 思考档位的**出站语义**（spec 的 US-01..US-03）。
//
// 本文件回答唯一一个问题：**客户端说了一个档位，上游到底收到什么**。
// 证据只能来自假上游记录的出站 body（网关响应体里看不出归一是否发生）。
//
// 判据纪律（AGENTS §0.1）：全部打本地 httptest 假上游，零真实上游请求、零生产账号。
// 证据层级（spec §4）：三档与 thinking 开关 = 实测（owner 2026-12-05，样本 glm-5.3-flash）；
// 映射值 = 本工具决定；「上游收到未知值会怎样」= 未实证且**不可达**——本文件用
// 「键必须不存在」而不是「值必须合法」来守这条不可达性。
//
// 模型面 / 面板 / 兼容层 / 热生效的 story 在 e2e_codearts_surface_test.go（同一套装配）。
package app

import (
	"strings"
	"testing"
)

// caEfforts 渠道级声明（spec §2.2）：上游线值只有这三档，顺序即展示序。
var caEfforts = []string{"low", "high", "max"}

// caChat 发一次流式对话（用户最常走的形态）。
func caChat(env *caEnv, model, extra string) (int, string) {
	env.t.Helper()
	body := `{"model":"` + model + `","stream":true` + extra + `,"messages":[{"role":"user","content":"hi"}]}`
	status, raw, _ := env.chat(body)
	return status, string(raw)
}

// caUpstreamEffort 取上游最后一次对话请求里的 reasoning_effort（exists=键是否存在）。
//
// 「键不存在」与「键为空串」是**两种不同结论**：前者 = 我们没发（走上游默认），后者 =
// 我们发了一个空值（上游可能当成未知档位）。mapEffort 的契约是「映射不出就整键丢弃」，
// 所以本函数刻意返回 (值, 是否存在) 两个量，让断言能区分它们。
func caUpstreamEffort(t *testing.T, env *caEnv) (any, bool) {
	t.Helper()
	body := env.ca.lastChatBody(t)
	v, has := body["reasoning_effort"]
	return v, has
}

// ---------------------------------------------------------------------------

// US-01 客户端传上游原生的三档，原样到达上游
// ---------------------------------------------------------------------------
func TestE2E_CAEffortStrongIdentityLevels(t *testing.T) {
	env := newCAEnv(t, caOptions{Accounts: 1})

	for _, level := range caEfforts {
		status, resp := caChat(env, "codearts/glm-5.3-flash", `,"reasoning_effort":"`+level+`"`)
		if status != 200 {
			t.Fatalf("%s: 对话 status=%d，want 200：%s", level, status, truncateForLog([]byte(resp)))
		}
		got, has := caUpstreamEffort(t, env)
		if !has || got != level {
			t.Errorf("%s: 上游 reasoning_effort = %v (exists=%v)，want 原样 %q", level, got, has, level)
		}
		// 用户侧收尾必须完整：恰好一个 [DONE]，且 model 回填成客户端请求的名字。
		if strings.Count(resp, "data: [DONE]") != 1 {
			t.Errorf("%s: 响应应恰好一个 [DONE]，实际 %d 个", level, strings.Count(resp, "data: [DONE]"))
		}
		if !strings.Contains(resp, "codearts/glm-5.3-flash") {
			t.Errorf("%s: 响应 model 未回填成客户端请求名", level)
		}
	}
}

// ---------------------------------------------------------------------------
// US-02 客户端用别的词汇（pi 的 minimal/xhigh、Claude Code 的 medium）也能落到三档之一
// ---------------------------------------------------------------------------
func TestE2E_CAEffortClientVocabularyMapped(t *testing.T) {
	env := newCAEnv(t, caOptions{Accounts: 1})

	cases := []struct{ client, wire string }{
		{"medium", "high"}, // 上游无 medium：升档，不丢档（与 lingxi 的 mapEffort 同款）
		{"minimal", "low"}, // 上游最低档就是 low
		{"xhigh", "max"},   // 上游最高档就是 max
		{"HIGH", "high"},   // 大小写宽松
		{" Max ", "max"},   // 首尾空白宽松（客户端偶尔带空格）
	}
	for _, tc := range cases {
		status, resp := caChat(env, "codearts/glm-5.3-flash", `,"reasoning_effort":"`+tc.client+`"`)
		if status != 200 {
			t.Fatalf("%q: status=%d，want 200：%s", tc.client, status, truncateForLog([]byte(resp)))
		}
		got, has := caUpstreamEffort(t, env)
		if !has || got != tc.wire {
			t.Errorf("客户端档位 %q：上游收到 %v (exists=%v)，want %q", tc.client, got, has, tc.wire)
		}
	}
}

// ---------------------------------------------------------------------------
// US-03 映射不出的档位整键消失（而不是发空串/发原值出去）
// ---------------------------------------------------------------------------
func TestE2E_CAEffortUnmappableDropped(t *testing.T) {
	env := newCAEnv(t, caOptions{Accounts: 1})

	// off/none：pi 的「关闭」语义由 thinking 对象表达，不是 effort 取值。
	// turbo / 空串 / 非字符串：客户端可能发任何东西，映射不出就必须不发。
	for _, tc := range []struct{ label, extra string }{
		{"off", `,"reasoning_effort":"off"`},
		{"none", `,"reasoning_effort":"none"`},
		{"未知值", `,"reasoning_effort":"turbo"`},
		{"空串", `,"reasoning_effort":""`},
		{"非字符串", `,"reasoning_effort":123`},
		{"null", `,"reasoning_effort":null`},
	} {
		status, resp := caChat(env, "codearts/glm-5.3-flash", tc.extra)
		if status != 200 {
			t.Fatalf("%s: status=%d，want 200：%s", tc.label, status, truncateForLog([]byte(resp)))
		}
		if v, has := caUpstreamEffort(t, env); has {
			t.Errorf("%s: 上游不该收到 reasoning_effort，实际 %#v（未知值永不达上游）", tc.label, v)
		}
	}

	// 反向护栏：一次都不传时也不能凭空冒出一个档位（不编造默认档，R49）。
	if v, has := caUpstreamEffortAfterPlain(env); has {
		t.Errorf("客户端未传档位时，上游不该收到 reasoning_effort，实际 %#v", v)
	}
}

// caUpstreamEffortAfterPlain 发一次不带任何档位字段的对话，再读上游 body。
func caUpstreamEffortAfterPlain(env *caEnv) (any, bool) {
	caChat(env, "codearts/glm-5.3-flash", "")
	body := env.ca.lastChatBody(env.t)
	v, has := body["reasoning_effort"]
	return v, has
}

// ---------------------------------------------------------------------------
