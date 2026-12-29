// e2e_device_fake_test.go 假上游：记录出站请求（尤其 X-Device-Token）并按脚本回包。
//
// CN 与 Intl 两条渠道的 chat 都落在 `/v2/chat/completions`（见 upstream/client.go 与
// workbuddyai/constants.go）；本 fake 用一台 httptest 承接全部出站路径，只对 chat
// 路径记录请求并回 SSE，其余（账单/刷新/目录）回一个无害 200——即使装配层意外发起
// 定时请求，也绝不会触达公网（AGENTS §0.1）。
package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// dfChatReq 是假上游侧看到的「一次对话出站请求」。
type dfChatReq struct {
	Path          string
	DeviceToken   string
	Authorization string
	UserID        string
	Model         string
}

// dfFake 记录 chat 出站请求；可切换 200 / 401-12153 两种响应。
type dfFake struct {
	srv *httptest.Server

	mu         sync.Mutex
	chatReqs   []dfChatReq
	chatStatus int
	chatBody   string
	// statusPath 允许按路径定制非 200（本层未用，留作扩展点）。
}

func dfNewFake(t *testing.T) *dfFake {
	t.Helper()
	f := &dfFake{chatStatus: http.StatusOK}
	f.srv = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *dfFake) URL() string { return f.srv.URL }

// SetChatResponse 设置 chat 路径的状态码与包体（空 body + 200 = 默认 SSE）。
func (f *dfFake) SetChatResponse(status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.chatStatus = status
	f.chatBody = body
}

// ChatRequests 返回当前累计的 chat 出站请求副本。
func (f *dfFake) ChatRequests() []dfChatReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]dfChatReq(nil), f.chatReqs...)
}

func (f *dfFake) ChatCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.chatReqs)
}

func (f *dfFake) handle(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/v2/chat/completions") {
		// 读取并丢弃请求体（body 形状由 handler/客户端各自单测锁定；本层只要头与路由）。
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.chatReqs = append(f.chatReqs, dfChatReq{
			Path:          r.URL.Path,
			DeviceToken:   r.Header.Get("X-Device-Token"),
			Authorization: r.Header.Get("Authorization"),
			UserID:        r.Header.Get("X-User-Id"),
			Model:         body.Model,
		})
		status, override := f.chatStatus, f.chatBody
		f.mu.Unlock()

		if status != http.StatusOK {
			if override == "" {
				override = `{"code":12153,"msg":"Offline user session not found"}`
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(override))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(dfFakeSSE))
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		return
	}
	// 其余路径（账单/刷新/目录）：无害 200，避免任何装配路径因 404 走进重试。
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
}

// dfFakeSSE 是一段最小但合法的 OpenAI SSE：agg 能拼出 content，末帧带 usage 与 [DONE]。
const dfFakeSSE = `data: {"id":"chatcmpl-fake","object":"chat.completion.chunk","model":"fake","choices":[{"index":0,"delta":{"role":"assistant","content":"pong"},"finish_reason":null}]}

data: {"id":"chatcmpl-fake","object":"chat.completion.chunk","model":"fake","choices":[{"index":0,"delta":{"content":""},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}

data: [DONE]

`
