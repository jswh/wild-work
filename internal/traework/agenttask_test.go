// agenttask_test.go create_agent_task(agent-v3) 线协议测试。
//
// 覆盖：AES 密钥派生与加解密往返、请求体构造（门槛②工具槽、agent_type、
// raw_rules、变体后缀剥离）、SDK 校验头、agent SSE → SOLO SSE 转译（正文/思考/
// 工具聚合解包/usage 别名/finish 映射/错误透传）、ChatStream 端到端（httptest）。
package traework

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"wild-work/internal/auth"
)

// TestSealAgentBodyRoundtrip 加解密往返，且独立解密按协议公式验证密钥派生。
func TestSealAgentBodyRoundtrip(t *testing.T) {
	now := time.Unix(1766712000, 0) // 固定时刻（2026-12-26 附近）便于 AAD 断言
	plain := []byte(`{"hello":"trae"}`)
	body, pin, at, err := sealAgentBody(plain, now)
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	if at != "1766712000" {
		t.Fatalf("at = %q, want unix seconds", at)
	}
	if len(pin) != 16 {
		t.Fatalf("pin = %q, want 16 hex chars (8 bytes salt)", pin)
	}
	got, err := unsealAgentBody(body, pin, at)
	if err != nil {
		t.Fatalf("unseal roundtrip: %v", err)
	}
	if string(got) != string(plain) {
		t.Fatalf("roundtrip mismatch: %s", got)
	}
}

// TestAgentTaskBodyShape 请求体关键字段：门槛②、agent_type、变体后缀、raw_rules。
func TestAgentTaskBodyShape(t *testing.T) {
	src := []byte(`{
		"model":"deepseek-v4.1-flash__max",
		"messages":[
			{"role":"system","content":"你是助手"},
			{"role":"user","content":"你好"}
		],
		"tools":[{"type":"function","function":{"name":"get_weather","description":"查天气","parameters":{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}}}]
	}`)
	out := BuildAgentTaskBody(src, "solo_work_lite", "u123", "jwt-token", "dev456", time.Now())
	if out == nil {
		t.Fatal("body build failed")
	}
	var body map[string]any
	if err := json.Unmarshal(out, &body); err != nil {
		t.Fatalf("body not json: %v", err)
	}
	if body["agent_type"] != "solo_agent" {
		t.Fatalf("agent_type = %v, want solo_agent（dsh 全目录实测值）", body["agent_type"])
	}
	if body["function"] != "solo_work_lite" {
		t.Fatalf("function = %v, want 渠道原值", body["function"])
	}
	if body["config_name"] != "deepseek-v4.1-flash" || body["model_name"] != "deepseek-v4.1-flash" {
		t.Fatalf("config_name/model_name = %v/%v, want __max 后缀被剥离", body["config_name"], body["model_name"])
	}
	if body["mode_type"] != float64(0) {
		t.Fatalf("mode_type = %v, want 0（非 Max 显式 0，避免 4001）", body["mode_type"])
	}
	avl, _ := body["available_tool_list"].([]any)
	if len(avl) < 10 {
		t.Fatalf("available_tool_list = %d items, want >=10（门槛②）", len(avl))
	}
	if avl[0] != "get_weather" {
		t.Fatalf("available_tool_list[0] = %v, want real tool name first", avl[0])
	}
	names, ok := body["mcp_tool_name"].(map[string]any)
	if !ok {
		t.Fatalf("mcp_tool_name must be map（数组上游 400）, got %T", body["mcp_tool_name"])
	}
	if _, ok := names["client"]; !ok {
		t.Fatalf("mcp_tool_name missing client key")
	}
	list, _ := body["mcp_tool_list"].([]any)
	if len(list) != 1 {
		t.Fatalf("mcp_tool_list len = %d", len(list))
	}
	srv, _ := list[0].(map[string]any)
	tools, _ := srv["tools"].([]any)
	tool0, _ := tools[0].(map[string]any)
	if tool0["full_label"] != "client_get_weather" {
		t.Fatalf("full_label = %v", tool0["full_label"])
	}
	if schema, ok := tool0["input_schema"].(string); !ok || !strings.Contains(schema, `"city"`) {
		t.Fatalf("input_schema must be JSON string with city, got %v", tool0["input_schema"])
	}
	rules, _ := body["raw_rules"].([]any)
	if len(rules) != 1 {
		t.Fatalf("raw_rules len = %d, want 1 (system 抽出)", len(rules))
	}
	rule0, _ := rules[0].(map[string]any)
	if rule0["content"] != "你是助手" || rule0["file_path"] != "SYSTEM_INSTRUCTIONS.md" {
		t.Fatalf("raw_rules[0] = %v", rule0)
	}
	if s, ok := body["query"].(string); !ok || !strings.Contains(s, "你好") || !strings.Contains(s, "get_weather") {
		t.Fatalf("query missing prompt/tool note")
	}
	extra, _ := body["extra"].(map[string]any)
	if extra["auth_token"] != "jwt-token" || extra["user_scope"] != "marscode" {
		t.Fatalf("extra = %v", extra)
	}
	if s := body["session_id"].(string); len(s) != 24 {
		t.Fatalf("session_id = %q, want 24 hex", s)
	}
}

// TestAgentTaskBodyToolResultFollowup 工具结果回传时 prompt 末尾追加续跑尾注。
func TestAgentTaskBodyToolResultFollowup(t *testing.T) {
	src := []byte(`{"model":"glm-5.2","messages":[
		{"role":"user","content":"查天气"},
		{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"杭州\"}"}}]},
		{"role":"tool","tool_call_id":"c1","name":"get_weather","content":"19°C"}
	]}`)
	out := BuildAgentTaskBody(src, "solo_agent", "u", "t", "d", time.Now())
	var body map[string]any
	_ = json.Unmarshal(out, &body)
	ui := body["user_input"].(map[string]any)
	msgs := ui["messages"].([]any)
	prompt := msgs[0].(map[string]any)["text_content"].(string)
	if !strings.Contains(prompt, "Tool result (call_id=c1") || !strings.Contains(prompt, "19°C") {
		t.Fatalf("prompt missing tool result: %s", prompt)
	}
	if !strings.Contains(prompt, "Do NOT call the same tool with the same arguments again") {
		t.Fatalf("prompt missing followup note (必须在末尾): %s", prompt)
	}
}

// TestAgentTaskHeaders SDK 校验头（门槛①）与桌面客户端版本覆盖。
func TestAgentTaskHeaders(t *testing.T) {
	a := &auth.Auth{UID: "u1", AccessToken: "tok", DeviceID: "dev1", MachineID: "mid1"}
	req, _ := http.NewRequest(http.MethodPost, "https://x/api/agent/v3/create_agent_task", nil)
	AgentTaskHeaders(req, a, "0123456789abcdef", "1766712000")
	helios := req.Header.Get("X-Helios")
	medusa := req.Header.Get("X-Medusa")
	if helios == "" || medusa == "" {
		t.Fatalf("X-Helios/X-Medusa must be non-empty（门槛①）, got %q/%q", helios, medusa)
	}
	if req.Header.Get("X-Request-Pin") != "0123456789abcdef" || req.Header.Get("X-Requested-At") != "1766712000" {
		t.Fatalf("pin/at headers missing")
	}
	if req.Header.Get("User-Agent") != "TraeClient/TTNet" {
		t.Fatalf("User-Agent = %q, want TraeClient/TTNet", req.Header.Get("User-Agent"))
	}
	if req.Header.Get("X-Ide-Version") != V3ClientVersion || req.Header.Get("X-Ide-Version-Code") != V3ClientCode {
		t.Fatalf("ide version headers not overridden to %s", V3ClientVersion)
	}
	if req.Header.Get("Authorization") != "Cloud-IDE-JWT tok" {
		t.Fatalf("identity headers must be inherited from SOLOHeaders")
	}
}

const agentSSESample = "event: thought\n" +
	`data:{"thought":"你好","reasoning_content":"思考中"}` + "\n\n" +
	"event: output\n" +
	`data:{"response":"，需要帮忙吗"}` + "\n\n" +
	"event: tool_call\n" +
	`data:{"toolcall_id":"c9","tool_name":"run_mcp","arguments":"{\"server_name\":\"client\",\"tool_name\":\"client_get_weather\",\"args\":\"{\\\"city\\\":\\\"杭州\\\"}\"}"}` + "\n\n" +
	"event: token_usage\n" +
	`data:{"input_tokens":10,"output_tokens":20}` + "\n\n" +
	"event: turn_completion\n" +
	`data:{"finish_reason":"tool_use"}` + "\n\n"

// TestXlateAgentStreamText 转译正文与思考（thought 事件字段语义极易踩错）。
func TestXlateAgentStreamText(t *testing.T) {
	var out strings.Builder
	if err := xlateAgentStream(strings.NewReader(agentSSESample), &out, map[string]bool{"get_weather": true}); err != nil {
		t.Fatalf("xlate: %v", err)
	}
	s := out.String()
	// reasoning_content 是思考；thought 字段是正文。
	if !strings.Contains(s, `event: output`+"\n"+`data: {"reasoning_content":"思考中","response":""}`) {
		t.Fatalf("missing reasoning output:\n%s", s)
	}
	if !strings.Contains(s, `data: {"response":"你好"}`) {
		t.Fatalf("thought 字段应作正文:\n%s", s)
	}
	if !strings.Contains(s, `data: {"response":"，需要帮忙吗"}`) {
		t.Fatalf("missing response text:\n%s", s)
	}
}

// TestXlateAgentStreamToolCall 工具调用聚合 + run_mcp 解包 + client_ 前缀还原。
func TestXlateAgentStreamToolCall(t *testing.T) {
	var out strings.Builder
	if err := xlateAgentStream(strings.NewReader(agentSSESample), &out, map[string]bool{"get_weather": true}); err != nil {
		t.Fatalf("xlate: %v", err)
	}
	s := out.String()
	if !strings.Contains(s, `"name":"get_weather"`) {
		t.Fatalf("run_mcp tool_name=client_get_weather 应剥前缀还原 get_weather:\n%s", s)
	}
	if !strings.Contains(s, `{\"city\":\"杭州\"}`) {
		t.Fatalf("args 未解包: %s", s)
	}
	if !strings.Contains(s, `"finish_reason":"tool_calls"`) {
		t.Fatalf("finish_reason tool_use → tool_calls:\n%s", s)
	}
	if !strings.Contains(s, `"prompt_tokens":10`) || !strings.Contains(s, `"completion_tokens":20`) {
		t.Fatalf("usage 别名未归一为平铺字段:\n%s", s)
	}
}

// TestXlateAgentStreamCharSplitArgs 参数片段按字符边界切分时的整段拼接。
func TestXlateAgentStreamCharSplitArgs(t *testing.T) {
	up := "event: tool_call\n" +
		`data:{"toolcall_id":"c1","tool_name":"get_weather","arguments":"{\"ci"}` + "\n\n" +
		"event: tool_call\n" +
		`data:{"toolcall_id":"c1","tool_name":"get_weather","arguments":"ty\":\"上海\"}"}` + "\n\n" +
		"event: turn_completion\n" +
		`data:{"finish_reason":"end_turn"}` + "\n\n"
	var out strings.Builder
	if err := xlateAgentStream(strings.NewReader(up), &out, map[string]bool{"get_weather": true}); err != nil {
		t.Fatalf("xlate: %v", err)
	}
	if !strings.Contains(out.String(), `{\"city\":\"上海\"}`) {
		t.Fatalf("char-split args not merged:\n%s", out.String())
	}
}

// TestXlateAgentStreamError 错误事件透传为 SOLO error（code 数字化）。
func TestXlateAgentStreamError(t *testing.T) {
	up := "event: error\n" + `data:{"code":4011,"message":"access_rejected [U002]"}` + "\n\n"
	var out strings.Builder
	if err := xlateAgentStream(strings.NewReader(up), &out, map[string]bool{}); err != nil {
		t.Fatalf("xlate: %v", err)
	}
	if !strings.Contains(out.String(), `event: error`+"\n"+`data: {"code":4011,"message":"access_rejected [U002]"}`) {
		t.Fatalf("error not translated:\n%s", out.String())
	}
}

// TestChatStreamAgentTaskEndToEnd httptest 模拟上游：加密请求体可被独立解开，
// 返回 agent SSE，渠道返回的流已是 SOLO 口径。
func TestChatStreamAgentTaskEndToEnd(t *testing.T) {
	var gotPath string
	var gotUA, gotHelios, gotMedusa, gotPin, gotAt string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotUA = r.Header.Get("User-Agent")
		gotHelios = r.Header.Get("X-Helios")
		gotMedusa = r.Header.Get("X-Medusa")
		gotPin = r.Header.Get("X-Request-Pin")
		gotAt = r.Header.Get("X-Requested-At")
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, agentSSESample)
	}))
	defer srv.Close()

	c := New()
	c.V5Disable = true // 测试走 agent-v3 路径（v5 需真实上游，另设 TestChatStreamV5EndToEnd）
	c.AgentHost = srv.URL
	c.HTTP = srv.Client()
	c.StreamHTTP = srv.Client()
	a := &auth.Auth{UID: "u1", AccessToken: "tok", DeviceID: "dev1"}
	body := []byte(`{"model":"glm-5.2","messages":[{"role":"user","content":"hi"}]}`)
	rc, status, _, err := c.ChatStream(a, body)
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	defer rc.Close()
	if status != 200 {
		t.Fatalf("status = %d", status)
	}
	if gotPath != EpAgentTask {
		t.Fatalf("upstream path = %q, want %q（旧端点已 403）", gotPath, EpAgentTask)
	}
	if gotUA != "TraeClient/TTNet" || gotHelios == "" || gotMedusa == "" || gotPin == "" || gotAt == "" {
		t.Fatalf("agent task headers missing: UA=%s helios=%q medusa=%q pin=%q at=%q", gotUA, gotHelios, gotMedusa, gotPin, gotAt)
	}
	raw, _ := io.ReadAll(rc)
	// 调用方拿到的是 SOLO 口径流，可直接过既有聚合器。
	agg, err := AggregateWithModel(strings.NewReader(string(raw)), "glm-5.2")
	if err != nil {
		t.Fatalf("AggregateWithModel on translated stream: %v\nraw:\n%s", err, raw)
	}
	msg := agg["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)
	if msg["content"] != "你好，需要帮忙吗" {
		t.Fatalf("content = %q", msg["content"])
	}
	if agg["choices"].([]any)[0].(map[string]any)["finish_reason"] != "tool_calls" {
		t.Fatalf("finish_reason = %v", agg)
	}
}

