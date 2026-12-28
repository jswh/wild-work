package traework

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"wild-work/internal/auth"
)

const v5SSESample = "event: context_config\n" +
	`data:{"context_id":"ctx_test_123"}` + "\n\n" +
	"event: reasoning_delta\n" +
	`data:{"delta":"正在思考..."}` + "\n\n" +
	"event: output_text_delta\n" +
	`data:{"delta":"你好，需要帮忙吗"}` + "\n\n" +
	"event: token_usage\n" +
	`data:{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}` + "\n\n" +
	"event: request_completion\n" +
	`data:{"status":"completed","finish_reason":"stop"}` + "\n\n"

// TestChatStreamV5EndToEnd httptest 模拟 v5/generate 上游：验证 v5 通道可被选中、
// SSE 被转译为 SOLO 口径。
func TestChatStreamV5EndToEnd(t *testing.T) {
	var gotPath, gotUA, gotPin, gotAt, gotHelios, gotMedusa string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotUA = r.Header.Get("User-Agent")
		gotPin = r.Header.Get("X-Request-Pin")
		gotAt = r.Header.Get("X-Requested-At")
		gotHelios = r.Header.Get("X-Helios")
		gotMedusa = r.Header.Get("X-Medusa")
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, v5SSESample)
	}))
	defer srv.Close()

	c := New()
	c.V5Host = srv.URL // 覆盖生产主机，走本地测试服务器
	c.HTTP = srv.Client()
	c.StreamHTTP = srv.Client()
	a := &auth.Auth{UID: "u1", AccessToken: "tok", DeviceID: "dev1"}
	body := []byte(`{"model":"deepseek-v4.1-flash","messages":[{"role":"user","content":"hi"}]}`)
	rc, status, _, err := c.ChatStream(a, body)
	if err != nil {
		t.Fatalf("ChatStreamV5: %v", err)
	}
	defer rc.Close()
	if status != 200 {
		t.Fatalf("status = %d", status)
	}
	if gotPath != EpV5Generate {
		t.Fatalf("upstream path = %q, want %q", gotPath, EpV5Generate)
	}
	if gotUA != "TraeClient/TTNet" {
		t.Fatalf("UA = %q, want TraeClient/TTNet", gotUA)
	}
	if gotPin == "" || gotAt == "" {
		t.Fatalf("v5 headers missing: pin=%q at=%q", gotPin, gotAt)
	}
	// v5 不应发送 X-Helios / X-Medusa
	if gotHelios != "" {
		t.Fatalf("X-Helios should be empty on v5, got %q", gotHelios)
	}
	if gotMedusa != "" {
		t.Fatalf("X-Medusa should be empty on v5, got %q", gotMedusa)
	}
	raw, _ := io.ReadAll(rc)
	agg, err := AggregateWithModel(strings.NewReader(string(raw)), "deepseek-v4.1-flash")
	if err != nil {
		t.Fatalf("AggregateWithModel on translated stream: %v\nraw:\n%s", err, raw)
	}
	msg := agg["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)
	if msg["content"] != "你好，需要帮忙吗" {
		t.Fatalf("content = %q", msg["content"])
	}
	if agg["choices"].([]any)[0].(map[string]any)["finish_reason"] != "stop" {
		t.Fatalf("finish_reason = %v", agg)
	}
}
