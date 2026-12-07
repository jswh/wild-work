// e2e_codearts_fake_test.go CodeArts 渠道端到端测试的**假上游**（协议面 + 请求记录）。
//
// 上游一律 httptest（AGENTS.md §0.1：绝不打真实上游）。假上游刻意照抄真实协议的四个面：
//
//	GET  /v1/model/builtin                     动态目录（builtinEnvelope）
//	POST /api/v2/chat/completions              对话（SSE，含末帧 usage）
//	PUT  /snap-manager/v1/chat-session/heartbeat?status=idle  会话坑位释放（R145）
//	GET  /snap-manager/v1/statistics/plugin    账户/积分（裸对象，无 code/data 信封）
//
// 记录下来的**出站请求体**是本层的核心证据面：R183 的承诺全是「上游到底收到了哪个
// reasoning_effort」，它只能从假上游这一侧读——网关响应体里看不出档位是否被归一。
//
// 刻意**不**校验 HMAC 签名：签名向量由 internal/codearts 的单测逐字节锁死，本层要验的是
// 「签名之上的语义」（归一、剥参、模型面宣告），校验签名只会让本层多一份重复实现。
package app

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// caFake 模拟 CodeArts 上游。所有可变量带锁：一次对话会并发打进来（对话 + 收尾心跳）。
type caFake struct {
	mu sync.Mutex

	// builtin /v1/model/builtin 下发的模型；builtinStatus 非 0 时用于模拟目录失败
	// （走「静态兜底」那条模型面路径）。
	builtin       []string
	builtinStatus int
	// chatStatus 非 0 时对话回该状态码（模拟账号级错误）。
	chatStatus int
	// chatContent 正常流的正文增量。
	chatContent string

	reqs       []caReq
	heartbeats int
	srv        *httptest.Server
}

// caReq 一条被假上游收到的请求。
type caReq struct {
	Method string
	Path   string
	Query  string
	Header http.Header
	Body   []byte
}

func newCAFake(t *testing.T) *caFake {
	t.Helper()
	f := &caFake{
		// 默认目录与真实 builtin 同形（含 R176 的日期后缀 id：出站要回写原样 id）。
		builtin:     []string{"glm-5.3-flash", "deepseek-v4.1-flash-1017"},
		chatContent: "ok",
	}
	f.srv = httptest.NewServer(f.handler())
	t.Cleanup(f.srv.Close)
	return f
}

func (f *caFake) URL() string { return f.srv.URL }

func (f *caFake) setBuiltinStatus(status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.builtinStatus = status
}

func (f *caFake) setChatStatus(status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.chatStatus = status
}

func (f *caFake) record(r *http.Request, body []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, caReq{
		Method: r.Method,
		Path:   r.URL.Path,
		Query:  r.URL.RawQuery,
		Header: r.Header.Clone(),
		Body:   append([]byte(nil), body...),
	})
}

// reqsByPath 取某路径的全部请求（按时间顺序）。
func (f *caFake) reqsByPath(path string) []caReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]caReq, 0, len(f.reqs))
	for _, r := range f.reqs {
		if r.Path == path {
			out = append(out, r)
		}
	}
	return out
}

// chats 对话请求（按时间顺序）。
func (f *caFake) chats() []caReq { return f.reqsByPath(caEpChat) }

// lastChatBody 最后一次对话请求体（解析成 map；无请求时 Fatal）。
func (f *caFake) lastChatBody(t *testing.T) map[string]any {
	t.Helper()
	chats := f.chats()
	if len(chats) == 0 {
		t.Fatal("假上游没有收到任何对话请求")
	}
	return caMustJSON(t, chats[len(chats)-1].Body)
}

// heartbeatCount 收尾心跳次数（R145：对话结束后必须还回会话坑位）。
func (f *caFake) heartbeatCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.heartbeats
}

func (f *caFake) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reqs)
}

// 单测里与 internal/codearts 常量同名的路径字面量（本层刻意不 import 渠道包，
// 以免把「渠道内部实现」当成判据：端点若改了，这里应当跟着红）。
const (
	caEpChat      = "/api/v2/chat/completions"
	caEpBuiltin   = "/v1/model/builtin"
	caEpHeartbeat = "/snap-manager/v1/chat-session/heartbeat"
	caEpStats     = "/snap-manager/v1/statistics/plugin"
)

func (f *caFake) handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc(caEpBuiltin, func(w http.ResponseWriter, r *http.Request) {
		f.record(r, nil)
		f.mu.Lock()
		status, ids := f.builtinStatus, f.builtin
		f.mu.Unlock()
		if status != 0 {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"error_code":"TM.000010001","error_msg":"builtin unavailable"}`)
			return
		}
		models := make([]map[string]string, 0, len(ids))
		for _, id := range ids {
			models = append(models, map[string]string{"model_id": id, "model_name": id})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"builtinModels": models})
	})

	mux.HandleFunc(caEpChat, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		f.record(r, raw)
		f.mu.Lock()
		status, content := f.chatStatus, f.chatContent
		f.mu.Unlock()
		if status != 0 {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"error_code":"InferHub.4291.200","error_msg":"quota exhausted"}`)
			return
		}
		caWriteSSE(w, content)
	})

	mux.HandleFunc(caEpHeartbeat, func(w http.ResponseWriter, r *http.Request) {
		f.record(r, nil)
		f.mu.Lock()
		f.heartbeats++
		f.mu.Unlock()
		_, _ = io.WriteString(w, `{"code":0}`)
	})

	// 积分端点：本层不刷积分，但保留它以免任何路径误打公网（打到 404 也算「没打上游」，
	// 只是让失败原因更明确）。
	mux.HandleFunc(caEpStats, func(w http.ResponseWriter, r *http.Request) {
		f.record(r, nil)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"package": map[string]any{"package_name_cn": "E2E 套餐", "is_credit_package": true},
			"metrics": []any{map[string]any{
				"name": "usageTotalPackageCredit", "package_credit_amount": 1000,
				"package_credit_used": 100, "package_credit_remain": 900,
			}},
		})
	})

	return mux
}

// caWriteSSE 按上游真实形态发流：`data:{json}`（冒号后**无空格**）+ `data:[DONE]`
// ——渠道的 streamTap 正是按这两种形态归一（它的单测锁的就是这个形状）。
func caWriteSSE(w http.ResponseWriter, content string) {
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	fl, _ := w.(http.Flusher)

	write := func(line string) {
		_, _ = io.WriteString(w, line+"\n")
		if fl != nil {
			fl.Flush()
		}
	}
	write(`data:{"id":"ca-e2e-1","object":"chat.completion.chunk","created":1700000000,"model":"glm-5.3-flash","choices":[{"index":0,"finish_reason":null,"delta":{"role":"assistant","content":""}}]}`)
	write(`data:{"id":"ca-e2e-1","choices":[{"index":0,"finish_reason":null,"delta":{"content":"` + content + `"}}]}`)
	write(`data:{"id":"ca-e2e-1","choices":[{"index":0,"finish_reason":"stop","delta":{}}],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}`)
	write("data:[DONE]")
	if fl != nil {
		fl.Flush()
	}
}

// ---------------------------------------------------------------------------
// 自定义渠道假上游（US-10「不碰其它渠道」的对照组）
// ---------------------------------------------------------------------------

// caCustomFake 一个 OpenAI 兼容上游：只记录请求体并回一个非流式应答。
// 它存在的意义是证明「档位归一」是 codearts 私有的，不是全局改写。
type caCustomFake struct {
	mu   sync.Mutex
	reqs [][]byte
	srv  *httptest.Server
}

func newCACustomFake(t *testing.T) *caCustomFake {
	t.Helper()
	f := &caCustomFake{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.reqs = append(f.reqs, append([]byte(nil), raw...))
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"cu-e2e","object":"chat.completion","created":1700000000,`+
			`"model":"probe-model","choices":[{"index":0,"message":{"role":"assistant","content":"custom-ok"},"finish_reason":"stop"}],`+
			`"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *caCustomFake) URL() string { return f.srv.URL }

func (f *caCustomFake) lastBody(t *testing.T) map[string]any {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.reqs) == 0 {
		t.Fatal("自定义渠道假上游没有收到请求")
	}
	return caMustJSON(t, f.reqs[len(f.reqs)-1])
}

func (f *caCustomFake) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reqs)
}
