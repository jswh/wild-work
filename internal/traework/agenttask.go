// agenttask.go Trae 官方桌面客户端 create_agent_task(agent-v3) 线协议。
//
// 背景（2026-12-23 起）：Trae CN 对第三方反代走的 llm_utils_chat 明文端点做了端点级
// 封禁（HTTP 403 access_rejected [U002]，掉号/掉额度均不是），官方客户端走的
// create_agent_task 不受影响。恢复方案（社区方案，参考 dsh-providers-hub
// docs/agent-notes/trae-agent-task.md 与 magpie-community/plugins，均为 MIT）：
//
//	POST {agentHost}/api/agent/v3/create_agent_task
//	body：AES-256-GCM 加密（base64(nonce||ciphertext||tag)，AAD=秒级时间戳）
//	门槛①：请求头必须同时带 X-Helios 与 X-Medusa（2026-12-26 起，任意非空值）；
//	门槛②：available_tool_list ≥ 10 项（traework2api 实测，dsh 未复现；保守满足）。
//	session_id：上游按 session_id 计无状态轮次上限（3 轮后 4000105）。本实现每请求
//	随机新 session_id + 新 conversation_id，单请求单轮次，天然不会撞上限（dsh 用
//	稳定会话所以要做轮换记账；我们无会话概念，随机化即免疫，见 #298）。
//
// 本文件负责加密与请求体构造；SSE 转译见 agenttask_sse.go。
package traework

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	// EpAgentTask 官方桌面客户端 agent 任务端点（agent-v3 协议）。
	EpAgentTask = "/api/agent/v3/create_agent_task"

	// V3ClientVersion / V3ClientCode 官方桌面客户端版本（3.4.x agent 协议来源版本）。
	V3ClientVersion = "3.4.38"
	V3ClientCode    = "20261124"

	// agentToolSlots 门槛②要求的 available_tool_list 最低项数。
	agentToolSlots = 10
)

// baseKeyMaskedB64 客户端 AES-256-GCM 基础密钥（32B）：逐字节 XOR 掩码后 base64
// 存储，运行时还原。掩码只防随手复制，不是安全边界（客户端必须能还原同一把钥匙）。
const baseKeyMaskedB64 = "aqWnNjsQ2faX20BFHGG9AYrIBU4IUnNrnFKlqksq2NM="

func revealBaseKey() []byte {
	raw, err := base64.StdEncoding.DecodeString(baseKeyMaskedB64)
	if err != nil {
		return nil
	}
	for i := range raw {
		raw[i] ^= byte((i*37 + 11) & 0xff)
	}
	return raw
}

// sealAgentBody 加密请求体：实际密钥 = 根密钥前 8 字节与 8 字节随机 salt 逐字节 XOR
// + 根密钥后 24 字节；12 字节随机 nonce；AAD = 秒级时间戳（与 X-Requested-At 一致）。
// 返回 base64(nonce||ct||tag)、X-Request-Pin（salt hex）与 X-Requested-At。
func sealAgentBody(plain []byte, now time.Time) (body, pin, at string, err error) {
	ts := now.Unix()
	at = strconv.FormatInt(ts, 10)
	salt := make([]byte, 8)
	nonce := make([]byte, 12)
	if _, err = rand.Read(salt); err != nil {
		return
	}
	if _, err = rand.Read(nonce); err != nil {
		return
	}
	key := revealBaseKey()
	if len(key) != 32 {
		err = fmt.Errorf("trae agent task: base key length %d != 32", len(key))
		return
	}
	for i := 0; i < 8; i++ {
		key[i] ^= salt[i]
	}
	block, cerr := aes.NewCipher(key)
	if cerr != nil {
		err = cerr
		return
	}
	gcm, cerr := cipher.NewGCM(block)
	if cerr != nil {
		err = cerr
		return
	}
	ct := gcm.Seal(nil, nonce, plain, []byte(at))
	out := make([]byte, 0, len(nonce)+len(ct))
	out = append(out, nonce...)
	out = append(out, ct...)
	body = base64.StdEncoding.EncodeToString(out)
	pin = hex.EncodeToString(salt)
	return
}

// unsealAgentBody sealAgentBody 的逆运算（测试与自检用）。
func unsealAgentBody(body, pin, at string) ([]byte, error) {
	salt, err := hex.DecodeString(pin)
	if err != nil || len(salt) != 8 {
		return nil, fmt.Errorf("invalid pin length")
	}
	key := revealBaseKey()
	for i := 0; i < 8; i++ {
		key[i] ^= salt[i]
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	raw, err := base64.StdEncoding.DecodeString(body)
	if err != nil {
		return nil, err
	}
	if len(raw) < 12+16 {
		return nil, fmt.Errorf("sealed body too short")
	}
	// Go 的 GCM.Open 要求 ciphertext 参数带末尾 authTag（Seal 返回 ct||tag），不能切分。
	return gcm.Open(nil, raw[:12], raw[12:], []byte(at))
}

const (
	toolNoteTail = "Available tools: %s.\nOnly these can be run in this conversation. Call one through run_mcp, with server_name \"client\" and tool_name exactly as written here. A call to any other name fails, even if an earlier turn made one."

	// toolResultFollowupNote 工具结果回传后的续跑提示（放 prompt 最末尾）。实测把工具
	// 结果以文本放历史中段时，模型会原参数重调同一工具；尾注放到最后一段后修复。
	toolResultFollowupNote = "[System] The tool result(s) above are the completed results of the tool calls made for this turn. Do NOT call the same tool with the same arguments again. If you now have enough information to answer the user, reply directly in plain text. Only call a tool if a DIFFERENT tool or new information is still required to complete the user's request."

	// imagePlaceholder 图片占位：create_agent_task 的图片必须先上传对象存储换 image_id，
	// 本实现暂未实现上传链路，一律以占位文字拍平（旧通道被 403 全拒，占位优于无响应）。
	imagePlaceholder = "[历史图片（本通道暂不支持图片输入）]"
)

// agentOfferedTool 报给上游的工具声明（input_schema 已 JSON 字符串化）。
type agentOfferedTool struct {
	name        string
	description string
	schema      string
}

// flattenAgentMessages 把多轮 OpenAI 消息拍平为单段会话 prompt；system 单独抽出
// （放 raw_rules）。返回 prompt、system 与是否存在工具结果（决定是否追加续跑尾注）。
func flattenAgentMessages(obj map[string]any) (prompt, system string, hasToolResult bool) {
	msgs, _ := obj["messages"].([]any)
	// call_id → 工具名（role:tool 消息可能只带 tool_call_id）。
	names := map[string]string{}
	for _, mi := range msgs {
		m, ok := mi.(map[string]any)
		if !ok {
			continue
		}
		tcs, _ := m["tool_calls"].([]any)
		for _, tci := range tcs {
			tc, ok := tci.(map[string]any)
			if !ok {
				continue
			}
			fn, _ := tc["function"].(map[string]any)
			id, _ := tc["id"].(string)
			name, _ := fn["name"].(string)
			if id != "" && name != "" {
				names[id] = name
			}
		}
	}
	var blocks, sys []string
	for _, mi := range msgs {
		m, ok := mi.(map[string]any)
		if !ok {
			continue
		}
		role, _ := m["role"].(string)
		role = strings.ToLower(role)
		text := agentContentText(m["content"])
		switch role {
		case "system", "developer":
			if text != "" {
				sys = append(sys, text)
			}
		case "user":
			blocks = append(blocks, "User: "+text)
		case "assistant":
			out := "Assistant:"
			if text != "" {
				out = "Assistant: " + text
			}
			tcs, _ := m["tool_calls"].([]any)
			for _, tci := range tcs {
				tc, ok := tci.(map[string]any)
				if !ok {
					continue
				}
				fn, _ := tc["function"].(map[string]any)
				id, _ := tc["id"].(string)
				name, _ := fn["name"].(string)
				args := fn["arguments"]
				if args == nil {
					args = ""
				}
				if s, ok := args.(string); !ok {
					args = mustJSON(args)
				} else {
					args = s
				}
				out += fmt.Sprintf("\n[Assistant called tool %s (call_id=%s) with arguments: %v]", name, id, args)
			}
			blocks = append(blocks, out)
		case "tool", "function":
			hasToolResult = true
			id, _ := m["tool_call_id"].(string)
			name, _ := m["name"].(string)
			if name == "" {
				name = names[id]
			}
			extra := ""
			if name != "" {
				extra = ", name=" + name
			}
			blocks = append(blocks, fmt.Sprintf("Tool result (call_id=%s%s):\n%s", id, extra, text))
		default:
			blocks = append(blocks, role+": "+text)
		}
	}
	if len(blocks) == 0 {
		return "", strings.Join(sys, "\n\n"), hasToolResult
	}
	return strings.Join(blocks, "\n\n"), strings.Join(sys, "\n\n"), hasToolResult
}

// agentContentText 取 content 的纯文本（string 或 [{type:text,text}] 数组）；
// 图片等非文本部分以占位文字替代。
func agentContentText(v any) string {
	switch c := v.(type) {
	case string:
		return c
	case []any:
		var parts []string
		for _, pi := range c {
			p, ok := pi.(map[string]any)
			if !ok {
				if s, isStr := pi.(string); isStr {
					parts = append(parts, s)
				}
				continue
			}
			typ, _ := p["type"].(string)
			if typ == "text" || (typ == "" && p["text"] != nil) {
				if s, ok := p["text"].(string); ok && s != "" {
					parts = append(parts, s)
				}
				continue
			}
			// image_url / image / input_image 等 → 占位
			parts = append(parts, imagePlaceholder)
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}

// agentOfferedTools 抽取本轮开放给模型的工具（tool_choice 归一化在 payload 前置管线）。
func agentOfferedTools(obj map[string]any) []agentOfferedTool {
	list, _ := obj["tools"].([]any)
	choice, _ := obj["tool_choice"].(string)
	var only string
	if choice != "auto" && choice != "required" && choice != "" {
		only = choice
	}
	var out []agentOfferedTool
	seen := map[string]bool{}
	for _, item := range list {
		t, ok := item.(map[string]any)
		if !ok {
			continue
		}
		fn, ok := t["function"].(map[string]any)
		if !ok {
			fn = t
		}
		name, _ := fn["name"].(string)
		name = strings.TrimSpace(name)
		if name == "" || seen[name] || (only != "" && name != only) {
			continue
		}
		seen[name] = true
		desc, _ := fn["description"].(string)
		schema := ""
		switch p := fn["parameters"].(type) {
		case string:
			schema = p
		case map[string]any:
			schema = mustJSON(p)
		default:
			schema = `{"type":"object","properties":{}}`
		}
		// 根级 schema 必须归一为 type:object（非 object 根级上游报 4027）。
		var root map[string]any
		if json.Unmarshal([]byte(schema), &root) == nil && root != nil {
			if t, ok := root["type"].(string); !ok || t != "object" {
				root["type"] = "object"
				if root["properties"] == nil {
					root["properties"] = map[string]any{}
				}
				schema = mustJSON(root)
			}
		}
		out = append(out, agentOfferedTool{name: name, description: desc, schema: schema})
	}
	return out
}

// agentMCPToolList 把工具声明转成 mcp_tool_list 与 mcp_tool_name
// （后者必须是 map，数组上游 400）。
func agentMCPToolList(tools []agentOfferedTool) (list []map[string]any, names map[string]any) {
	names = map[string]any{}
	if len(tools) == 0 {
		return nil, names
	}
	arr := make([]any, 0, len(tools))
	for _, t := range tools {
		arr = append(arr, map[string]any{
			"name":         t.name,
			"full_label":   "client_" + t.name,
			"description":  t.description,
			"input_schema": t.schema,
		})
	}
	names["client"] = agentToolNames(tools)
	list = []map[string]any{{
		"server_name":                "client",
		"defer_loading_server_name":  "client",
		"tools":                      arr,
	}}
	return
}

func agentToolNames(tools []agentOfferedTool) []string {
	out := make([]string, 0, len(tools))
	for _, t := range tools {
		out = append(out, t.name)
	}
	return out
}

// availableToolList 门槛②：≥10 项。真实工具名在前，不足用占位槽补齐
//（traework2api 口径的补位写法）。
func availableToolList(tools []agentOfferedTool) []string {
	names := agentToolNames(tools)
	for len(names) < agentToolSlots {
		names = append(names, fmt.Sprintf("__trae_client_tool_slot_%d", len(names)))
	}
	return names
}

// agentDayParts 上游 render_context 的日期字段按国内时区墙钟（与 softRateResetLoc 同口径）。
func agentDayParts(now time.Time) (date, stamp string) {
	const cnZoneOffset = 8 * 60 * 60
	cn := now.In(time.FixedZone("UTC+8", cnZoneOffset))
	weekdays := [...]string{"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"}
	date = cn.Format("2006-01-02")
	stamp = fmt.Sprintf("%s 00:00:00, %s", cn.Format("20060102"), weekdays[cn.Weekday()])
	return
}

// agentRenderVariables render_context.variables（字段集对齐官方客户端，见 dsh wire 文档）。
func agentRenderVariables(uid, model, prompt, system string, now time.Time) string {
	date, stamp := agentDayParts(now)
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
		"available_terminals":       "<available_terminal>\nNo available terminals. Running command will automatically create a new terminal.\n</available_terminal>",
		"terminal_shell_type":       "powershell7+", "memory_info": nil, "project_chat_memory_folder": "",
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
	if system != "" {
		vars["custom_agent_prompt"] = system
	}
	return mustJSON(vars)
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// BuildAgentTaskBody 把已过渠道前置管线的 OpenAI chat 请求体改写为 create_agent_task
// 未加密请求体（调用方随后 sealAgentBody 加密）。
//
// function 由调用方传入（渠道 function 或按模型归属池覆盖，同 PrepareBody 口径）；
// agent_type 恒为 solo_agent（dsh 全目录 41 模型实测：agent_type 必须是 solo_agent，
// 填目录通道值如 chat_v3 会触发 __max 变体选模型失败 4001；function 仍传通道原值）。
func BuildAgentTaskBody(src []byte, function string, uid, token, deviceID string, now time.Time) []byte {
	var obj map[string]any
	if err := json.Unmarshal(src, &obj); err != nil || obj == nil {
		return nil
	}
	// 复用 payload.go 的 tool_choice 归一与 $ref 内联（Kimi/Moonshot 系 4027 递归坑同款）。
	normalizeToolChoice(obj)
	breakToolSchemaCycles(obj)
	normalizeTools(obj)

	prompt, system, hasToolResult := flattenAgentMessages(obj)
	if prompt == "" && system == "" {
		return nil
	}
	tools := agentOfferedTools(obj)
	toolNames := agentToolNames(tools)
	fullPrompt := prompt
	if len(toolNames) > 0 {
		fullPrompt = strings.TrimSpace(fullPrompt + "\n\n" + fmt.Sprintf(toolNoteTail, strings.Join(toolNames, ", ")))
	}
	if hasToolResult {
		fullPrompt = strings.TrimSpace(fullPrompt + "\n\n" + toolResultFollowupNote)
	}
	// 按模型实际归属池覆盖 function（同 PrepareBody 口径）。
	if model, _ := obj["model"].(string); functionForModel(strings.TrimSpace(model)) != "" {
		function = functionForModel(strings.TrimSpace(model))
	}
	model := strings.TrimSpace(obj["model"].(string))
	model = strings.Split(model, "__")[0] // 剥离 __max 等变体后缀
	if model == "" {
		model = DefaultConfigName
	}

	query := mustJSON([]any{map[string]any{"type": "text", "data": map[string]any{"content": fullPrompt}}})
	list, names := agentMCPToolList(tools)
	body := map[string]any{
		"agent_id": nil, "tunnel_id": nil, "is_custom_model": false, "provider": "",
		"conversation_id": randHex(8) + "-" + randHex(2) + "-" + randHex(2) + "-" + randHex(2) + "-" + randHex(6),
		"session_id":      randHex(12),
		"user_id":         uid, "device_id": deviceID,
		"ide_version": V3ClientVersion, "plugin_channel": "stable_cn",
		"agent_type": "solo_agent", "function": function,
		"config_name": model, "model_name": model, "config_source": 1,
		"agent_version": "v3", "mode_type": 0, "is_solo_mode": true,
		"session_type": "side_chat", "permission_profile_id": "auto_approval",
		"extra": map[string]any{"auth_token": token, "user_scope": "marscode"},
		"query":             query,
		"user_input":        map[string]any{"id": randHex(12), "messages": []any{map[string]any{"type": "text", "text_content": fullPrompt}}, "query": query},
		"history_id_list":   []any{},
		"missing_history":   nil,
		"available_tool_list": availableToolList(tools),
		"mcp_tool_list":     list,
		"mcp_tool_name":     names,
		"render_context":    map[string]any{"variables": agentRenderVariables(uid, model, fullPrompt, system, now), "references": map[string]any{}},
		"request_seq":       1,
		"queue_id":          nil,
		"custom_agent_list": []any{},
		"custom_subagent_info": map[string]any{},
		"extra_config": map[string]any{
			"disable_parallel_agent": true, "enable_todo_list": true, "enable_core_memory": false,
			"enable_ask_user_question_tool_user_config": true, "enable_init_command_user_config": false,
			"enable_chat_memory_user_config": false, "enable_cloud_memory_client_config": false,
			"disable_exit_plan_mode_tool": true, "visible_session_ids": nil, "hooks_configured": false,
		},
		"skill_list": []any{}, "skill_list_changed": false, "access_type": 0,
		"is_remote_req": false, "mcp_folder_base_path": "",
		"enable_decouple_model_extra_config": true, "history_message_limit": 600,
	}
	if system != "" {
		body["raw_rules"] = []any{map[string]any{"file_path": "SYSTEM_INSTRUCTIONS.md", "content": system, "rule_type": "always_apply"}}
	} else {
		body["raw_rules"] = []any{}
	}
	return mustJSON2bytes(body)
}

func mustJSON2bytes(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}
