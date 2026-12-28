package workbuddyai

import (
	"errors"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"wild-work/internal/auth"
	"wild-work/internal/provider"
)

// TestDeviceTokenOfExpiry 过期 token 必须按「缺 token」处理（返回空）。
//
// 背景：device token 有效期只有 5–10 分钟。过期值若照发，上游可能按
// 「无有效设备证明」处置（风险：账号 refresh token 被吊销、12153 需重登）。
func TestDeviceTokenOfExpiry(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name  string
		extra map[string]string
		want  string
	}{
		{"无 token", map[string]string{}, ""},
		{"有 token 无过期信息", map[string]string{ExtraDeviceToken: "v3:abc"}, "v3:abc"},
		{"未过期", map[string]string{ExtraDeviceToken: "v3:abc", ExtraDeviceTokenExpiresAt: itoa(now.Add(5 * time.Minute).Unix())}, "v3:abc"},
		{"已过期", map[string]string{ExtraDeviceToken: "v3:abc", ExtraDeviceTokenExpiresAt: itoa(now.Add(-time.Minute).Unix())}, ""},
		{"过期时间脏数据", map[string]string{ExtraDeviceToken: "v3:abc", ExtraDeviceTokenExpiresAt: "not-a-number"}, "v3:abc"},
	}
	for _, c := range cases {
		a := &auth.Auth{UID: "u1", Extra: c.extra}
		if got := deviceTokenOf(a); got != c.want {
			t.Fatalf("%s: deviceTokenOf = %q, want %q", c.name, got, c.want)
		}
	}
}

func itoa(v int64) string {
	return strconv.FormatInt(v, 10)
}

// TestChatStreamOnceExpiredTokenRefuses 过期 token 时不得发请求（渠道级不可用）。
func TestChatStreamOnceExpiredTokenRefuses(t *testing.T) {
	a := &auth.Auth{UID: "u1", AccessToken: "tok", Extra: map[string]string{
		ExtraDeviceToken:          "v3:abc",
		ExtraDeviceTokenExpiresAt: itoa(time.Now().Add(-time.Minute).Unix()),
	}}
	c := &Client{Base: "http://127.0.0.1:1", HTTP: http.DefaultClient}
	_, _, _, err := c.chatStreamOnce(a, []byte("{}"), "c1", "t1")
	if err == nil {
		t.Fatal("expected error for expired device token")
	}
	var pe *provider.Error
	if !errors.As(err, &pe) || pe.Kind != provider.ErrChannelUnavailable {
		t.Fatalf("expected ErrChannelUnavailable, got %v", err)
	}
}

// TestDeviceTokenConcurrentWriteAndRead 并发写（token 端点）与读（请求路径）不得 fatal。
//
// 这是 Go 的 "concurrent map read and map write"：不可 recover，进程直接死。
// 本测试用 -race 跑；无 race 时若裸读存在，最坏是偶发 fatal。
func TestDeviceTokenConcurrentWriteAndRead(t *testing.T) {
	a := &auth.Auth{UID: "u1", AccessToken: "tok", Extra: map[string]string{}}
	var wg sync.WaitGroup
	stop := make(chan struct{})
	// 写：模拟 PUT /settings/device-token 端点
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				_ = a.SetExtrasAndSave(map[string]string{
					ExtraDeviceToken:          "v3:abc",
					ExtraDeviceTokenExpiresAt: itoa(time.Now().Add(time.Minute).Unix()),
				})
			}
		}
	}()
	// 读：模拟请求路径
	for i := 0; i < 200; i++ {
		_ = deviceTokenOf(a)
	}
	close(stop)
	wg.Wait()
}
