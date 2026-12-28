package traework

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestV5ParseTextInvokes 覆盖 v5 文本协议工具调用的解析。
//
// 背景：v5 上游在 deferred-tool 模式下不回原生 tool_call，而把工具调用写成
// 文本 <invoke name="..."><parameter name="...">...</parameter></invoke>。
// 网关须把它还原成客户端认的原生 tool_call（且工具名要剥掉挂载前缀
// mcp_codex_，客户端只认自己声明的裸名）。
func TestV5ParseTextInvokes(t *testing.T) {
	cases := []struct {
		name       string
		text       string
		wantCalls  int
		wantName   string
		wantArgs   string
		wantRemain string
	}{
		{
			name:      "单个调用",
			text:      `<invoke name="mcp_codex_get_weather"><parameter name="city">北京</parameter></invoke>`,
			wantCalls: 1,
			wantName:  "get_weather",
			wantArgs:  `{"city":"北京"}`,
		},
		{
			name: "调用前的正文必须保留",
			text: "我先查一下天气。\n" +
				`<invoke name="mcp_codex_get_weather"><parameter name="city">北京</parameter></invoke>`,
			wantCalls:  1,
			wantName:   "get_weather",
			wantArgs:   `{"city":"北京"}`,
			wantRemain: "我先查一下天气。\n",
		},
		{
			name: "调用后的尾巴必须保留",
			text: `<invoke name="mcp_codex_get_weather"><parameter name="city">北京</parameter></invoke>` +
				"\n稍等。",
			wantCalls:  1,
			wantName:   "get_weather",
			wantArgs:   `{"city":"北京"}`,
			wantRemain: "\n稍等。",
		},
		{
			name: "多个参数",
			text: `<invoke name="mcp_codex_search"><parameter name="q">猫</parameter>` +
				`<parameter name="limit">5</parameter></invoke>`,
			wantCalls: 1,
			wantName:  "search",
			wantArgs:  `{"limit":"5","q":"猫"}`,
		},
		{
			name:       "无 invoke 块则原样返回正文",
			text:       "今天天气不错。",
			wantCalls:  0,
			wantRemain: "今天天气不错。",
		},
		{
			name:      "工具名无前缀时原样保留",
			text:      `<invoke name="plain_tool"><parameter name="x">1</parameter></invoke>`,
			wantCalls: 1,
			wantName:  "plain_tool",
			wantArgs:  `{"x":"1"}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls, remain := v5ParseTextInvokes(tc.text)
			if len(calls) != tc.wantCalls {
				t.Fatalf("calls = %d, want %d（calls=%v）", len(calls), tc.wantCalls, calls)
			}
			if tc.wantCalls > 0 {
				c0 := calls[0].(map[string]any)
				fn := c0["function"].(map[string]any)
				if fn["name"] != tc.wantName {
					t.Errorf("name = %v, want %v", fn["name"], tc.wantName)
				}
				gotArgs, _ := fn["arguments"].(string)
				// 参数 JSON 的键序不定，比较时按结构比。
				var got, want map[string]any
				if err := json.Unmarshal([]byte(gotArgs), &got); err != nil {
					t.Fatalf("arguments 不是合法 JSON: %q", gotArgs)
				}
				if err := json.Unmarshal([]byte(tc.wantArgs), &want); err != nil {
					t.Fatalf("want 不是合法 JSON: %q", tc.wantArgs)
				}
				if len(got) != len(want) {
					t.Fatalf("args = %v, want %v", got, want)
				}
				for k, v := range want {
					if got[k] != v {
						t.Errorf("args[%q] = %v, want %v", k, got[k], v)
					}
				}
			}
			if tc.wantRemain != "" && !strings.Contains(remain, strings.TrimSpace(tc.wantRemain)) {
				t.Errorf("remain = %q, want 含 %q", remain, tc.wantRemain)
			}
		})
	}
}
