// agenttask_sse.go create_agent_task 上游 agent SSE → SOLO SSE 实时转译。
//
// 上游事件（实测，见 dsh trae-agent-task.md §4 回包解析）：
//
//	event:thought            data:{"thought":"<正文增量>","reasoning_content":"<思考增量>"}
//	event:output|message     data:{"response":"<正文增量>","reasoning_content":...}
//	event:tool_call          data:{"toolcall_id":..,"tool_name":..,"arguments":<片段>}
//	event:token_usage        data:{...平铺 token 计数}
//	event:turn_completion    data:{"finish_reason":"end_turn|tool_use|max_tokens"}
//	event:error              data:{"code":4011,"message":"access_rejected [U002]"}
//
// 注意（极易踩错）：thought 事件的 d.thought 是**正文**、d.reasoning_content 才是思考；
// output/message 的正文取 d.response ?? d.content。
//
// 转译产物为既有 SOLO 事件（output/token_usage/done/error），下游
// StreamWithModel/AggregateWithModel 零改动（同 dsh 的「桥接回 SOLO SSE」架构）。
package traework

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// agentToolCall 流内工具调用的聚合状态。
type agentToolCall struct {
	id     string
	name   string
	pieces []string // arguments 片段（可能按字符切分，也可能逐 key 累积）
}

// agentXlator 把上游 agent SSE 事件流转译为 SOLO 事件流。
type agentXlator struct {
	declared map[string]bool // 已声明的业务工具名（剥 client_ 前缀用）
	toolIdx  int
	calls    map[string]*agentToolCall // key: id 或 "name:<tool>"
	order    []string
	usage    map[string]any
	finish   string
	done     bool
	sawText  bool
}

func newAgentXlator(declared map[string]bool) *agentXlator {
	return &agentXlator{declared: declared, calls: map[string]*agentToolCall{}}
}

// xlate 主循环：逐行读上游 SSE，写出 SOLO 事件行。
func xlateAgentStream(r io.Reader, w io.Writer, declared map[string]bool) error {
	x := newAgentXlator(declared)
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
		ev, err := x.onFrame(evName, line)
		if err != nil {
			return err
		}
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
		if e := x.consumeLine(strings.TrimRight(line, "\r\n"), &event, &data); e != nil {
			return e
		}
		if strings.TrimSpace(line) == "" {
			if e := flushFrame(); e != nil {
				return e
			}
		}
		if err == io.EOF {
			// 上游断流：若已出字则补 done（按已有 finish 或默认 stop），否则交由
			// 下游按「零事件流」触发同账号空响应重试。
			if e := flushFrame(); e != nil {
				return e
			}
			if x.sawText && !x.done {
				if _, e := bw.WriteString(soloEvent("done", map[string]any{"finish_reason": "stop"})); e != nil {
					return e
				}
				return bw.Flush()
			}
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (x *agentXlator) consumeLine(line string, event *string, data *strings.Builder) error {
	switch {
	case strings.HasPrefix(line, "event:"):
		*event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
	case strings.HasPrefix(line, "data:"):
		data.WriteString(strings.TrimPrefix(line, "data:"))
	case strings.HasPrefix(line, "id:"), strings.HasPrefix(line, ":"), line == "":
	}
	return nil
}

// onFrame 处理一帧上游事件；返回要写出的 SOLO 事件文本（可为空）。
func (x *agentXlator) onFrame(event, dataLine string) (string, error) {
	var d map[string]any
	if dataLine != "" {
		if err := json.Unmarshal([]byte(dataLine), &d); err != nil {
			return "", nil // 非 JSON 帧忽略（同 SOLO 侧解析口径）
		}
	}
	// data 里自带 event 名（无 event: 行的形态）。
	if event == "" {
		if name, ok := d["event"].(string); ok {
			event = name
		}
	}
	switch event {
	case "error":
		code, _ := json.Number(fmt.Sprintf("%v", d["code"])).Int64()
		msg, _ := d["message"].(string)
		if msg == "" {
			msg, _ = d["msg"].(string)
		}
		return soloEvent("error", map[string]any{"code": code, "message": msg}), nil
	case "thought":
		return x.onText(d, true), nil
	case "output", "message":
		return x.onText(d, false), nil
	case "tool_call":
		x.onToolCall(d)
		return "", nil
	case "token_usage":
		if u := normalizeAgentUsage(d); u != nil {
			x.usage = u
		}
		return "", nil
	case "turn_completion", "done", "chat_done":
		x.done = true
		if f, ok := d["finish_reason"].(string); ok {
			x.finish = agentFinishReason(f)
		} else if f, ok := d["stop_reason"].(string); ok {
			x.finish = agentFinishReason(f)
		}
		return x.emitEnd(), nil
	}
	return "", nil
}

// onText 正文/思考增量：thought 事件正文在 thought 字段；output/message 在 response/content。
func (x *agentXlator) onText(d map[string]any, isThought bool) string {
	var sb strings.Builder
	if r, ok := d["reasoning_content"].(string); ok && r != "" {
		sb.WriteString(soloEvent("output", map[string]any{"reasoning_content": r, "response": ""}))
	}
	text := ""
	if isThought {
		text, _ = d["thought"].(string)
	} else {
		text, _ = d["response"].(string)
		if text == "" {
			text, _ = d["content"].(string)
		}
	}
	if text != "" {
		x.sawText = true
		sb.WriteString(soloEvent("output", map[string]any{"response": text}))
	}
	return sb.String()
}

func (x *agentXlator) onToolCall(d map[string]any) {
	id := agentStr(d, "toolcall_id", "tool_call_id", "toolCallId", "id")
	name := agentStr(d, "tool_name", "name")
	if id == "" && name == "" {
		return
	}
	key := id
	if key == "" {
		key = "name:" + name
	}
	c, ok := x.calls[key]
	if !ok {
		callID := id
		if callID == "" {
			x.toolIdx++
			callID = fmt.Sprintf("call_%020d", x.toolIdx)
		}
		c = &agentToolCall{id: callID}
		x.calls[key] = c
		x.order = append(x.order, key)
	}
	if name != "" {
		c.name = name
	}
	switch a := d["arguments"].(type) {
	case string:
		if a != "" {
			c.pieces = append(c.pieces, a)
		}
	case nil:
	default:
		c.pieces = append(c.pieces, string(mustJSON2bytes(a)))
	}
}

// emitEnd 收尾：聚合工具调用（解包 run_mcp / client_ 前缀）→ usage → done。
func (x *agentXlator) emitEnd() string {
	var sb strings.Builder
	var toolCalls []any
	for _, key := range x.order {
		c := x.calls[key]
		name, args := x.unwrapCall(c)
		if name == "" {
			continue
		}
		x.toolIdx++
		toolCalls = append(toolCalls, map[string]any{
			"index": len(toolCalls),
			"id":    c.id,
			"type":  "function",
			"function": map[string]any{
				"name":      name,
				"arguments": args,
			},
		})
	}
	if len(toolCalls) > 0 {
		sb.WriteString(soloEvent("output", map[string]any{"response": "", "tool_calls": toolCalls}))
	}
	if x.usage != nil {
		sb.WriteString(soloEvent("token_usage", x.usage))
	}
	finish := x.finish
	if finish == "" {
		finish = "stop"
	}
	if len(toolCalls) > 0 && finish != "length" {
		finish = "tool_calls"
	}
	sb.WriteString(soloEvent("done", map[string]any{"finish_reason": finish}))
	return sb.String()
}

// unwrapCall 解包 run_mcp {server_name, tool_name, args} 为业务工具名与参数；
// 模型直接以 full_label（client_<name>）调用时同样剥前缀。参数片段先尝试整段拼接
// JSON.parse，失败走按 key 合并（上游两种分片形态都存在）。
func (x *agentXlator) unwrapCall(c *agentToolCall) (string, string) {
	name := c.name
	argsStr := strings.TrimSpace(strings.Join(c.pieces, ""))
	var argsObj map[string]any
	if argsStr != "" {
		if json.Unmarshal([]byte(argsStr), &argsObj) != nil {
			argsObj = mergeArgsByKey(c.pieces)
		}
	}
	if name == "run_mcp" {
		inner := agentStr(argsObj, "tool_name", "name")
		if inner != "" {
			name = inner
		}
		switch a := argsObj["args"].(type) {
		case string:
			var m map[string]any
			if json.Unmarshal([]byte(a), &m) == nil {
				argsObj = m
			}
		case map[string]any:
			argsObj = a
		}
	}
	if !x.declared[name] && strings.HasPrefix(name, "client_") && x.declared[strings.TrimPrefix(name, "client_")] {
		name = strings.TrimPrefix(name, "client_")
	}
	if name == "" {
		return "", ""
	}
	if argsObj != nil {
		return name, string(mustJSON2bytes(argsObj))
	}
	return name, argsStr
}

// mergeArgsByKey 逐 key 累积片段合并（{"cmd":"cd C:\\de"} + {"cmd":"anc"}）。
func mergeArgsByKey(pieces []string) map[string]any {
	out := map[string]any{}
	for _, p := range pieces {
		var m map[string]any
		if json.Unmarshal([]byte(strings.TrimSpace(p)), &m) != nil {
			continue
		}
		for k, v := range m {
			if s, ok := v.(string); ok {
				prev, _ := out[k].(string)
				if prev != "" && strings.HasPrefix(s, prev) {
					out[k] = s
				} else {
					out[k] = prev + s
				}
			} else {
				out[k] = v
			}
		}
	}
	return out
}

// normalizeAgentUsage token_usage 别名归一为 SOLO 平铺字段。
func normalizeAgentUsage(d map[string]any) map[string]any {
	prompt := agentNum(d, "prompt_tokens", "input_tokens")
	completion := agentNum(d, "completion_tokens", "output_tokens")
	total := agentNum(d, "total_tokens")
	if prompt == 0 && completion == 0 && total == 0 {
		return nil
	}
	if total == 0 {
		total = prompt + completion
	}
	reasoning := agentNum(d, "reasoning_tokens")
	if reasoning == 0 {
		if det, ok := d["completion_tokens_details"].(map[string]any); ok {
			reasoning = agentNum(det, "reasoning_tokens")
		}
	}
	out := map[string]any{"prompt_tokens": prompt, "completion_tokens": completion, "total_tokens": total}
	if reasoning > 0 {
		out["reasoning_tokens"] = reasoning
	}
	return out
}

func agentStr(d map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := d[k].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

func agentNum(d map[string]any, keys ...string) int64 {
	for _, k := range keys {
		switch v := d[k].(type) {
		case float64:
			return int64(v)
		case json.Number:
			n, _ := v.Int64()
			return n
		}
	}
	return 0
}

func agentFinishReason(f string) string {
	switch strings.ToLower(strings.TrimSpace(f)) {
	case "end_turn", "stop":
		return "stop"
	case "tool_use", "tool_calls":
		return "tool_calls"
	case "max_tokens":
		return "length"
	}
	return ""
}

func soloEvent(event string, data map[string]any) string {
	return fmt.Sprintf("event: %s\ndata: %s\n\n", event, string(mustJSON2bytes(data)))
}
