package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"wild-work/internal/auth"
	"wild-work/internal/pool"
	"wild-work/internal/provider"
)

type targetView struct {
	Channel           string            `json:"channel"`
	UID               string            `json:"uid"`
	Nickname          string            `json:"nickname"`
	Variant           string            `json:"variant"`
	ChannelID         int               `json:"channel_id"`
	Product           string            `json:"product"`
	Version           string            `json:"version"`
	TMFURL            string            `json:"tmf_url"`
	Profile           map[string]string `json:"profile"`
	TokenExpiresAt    int64             `json:"token_expires_at"`
	SessionDead       bool              `json:"session_dead"`
	SessionDeadReason string            `json:"session_dead_reason"`
}

type targetsResp struct {
	Targets []targetView `json:"targets"`
}

func mkAcct(t *testing.T, dir, kind, uid, nick, file string, extra map[string]string) *auth.Auth {
	t.Helper()
	fp := filepath.Join(dir, file)
	doc := map[string]any{
		"auth":    map[string]any{"accessToken": "tok", "refreshToken": "rt", "expiresAt": time.Now().Add(time.Hour).Unix(), "domain": "www.workbuddy.ai"},
		"account": map[string]any{"uid": uid, "nickname": nick},
	}
	raw, _ := json.MarshalIndent(doc, "", "  ")
	if err := os.WriteFile(fp, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := auth.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	a.Kind, a.FilePath = kind, fp
	if extra != nil {
		a.Extra = extra
	}
	return a
}

// newDeviceTargetsHandler 装配含 workbuddy + workbuddyai 两渠道、各一个账号的 handler。
func newDeviceTargetsHandler(t *testing.T) (*Handler, string) {
	t.Helper()
	dir := t.TempDir()
	profDir := filepath.Join(dir, "profiles")

	wb := mkAcct(t, dir, "workbuddy", "u1", "n1", "workbuddy-u1.json", nil)
	wbai := mkAcct(t, dir, "workbuddyai", "u2", "n2", "workbuddyai-u2.json", map[string]string{
		"device_token":            "v3:x",
		"device_token_expires_at": strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10),
	})

	wbPool := pool.New(filepath.Join(dir, "state-wb.json"))
	wbPool.Add(wb)
	wbaiPool := pool.New(filepath.Join(dir, "state-wbai.json"))
	wbaiPool.Add(wbai)
	wbaiPool.MarkSessionDead("u2", "12153 test")

	h := NewHandler(Config{
		Runtimes: map[provider.Kind]*Runtime{
			provider.WorkBuddy:   {Kind: provider.WorkBuddy, Pool: wbPool},
			provider.WorkBuddyAI: {Kind: provider.WorkBuddyAI, Pool: wbaiPool},
		},
		APIKey: "k", DeviceProfilesDir: profDir,
		HardCooldown: time.Hour, SoftCooldown: time.Minute,
		ErrThreshold: 1, ErrCooldown: time.Minute,
	})
	return h, profDir
}

func getTargets(t *testing.T, h *Handler, query string, withAuth bool) (*httptest.ResponseRecorder, targetsResp) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/device/targets"+query, nil)
	if withAuth {
		req.Header.Set("Authorization", "Bearer k")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var resp targetsResp
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v body=%s", err, rec.Body.String())
		}
	}
	return rec, resp
}

func byUID(resp targetsResp) map[string]targetView {
	m := map[string]targetView{}
	for _, t := range resp.Targets {
		m[t.UID] = t
	}
	return m
}

// TestDeviceTargetsDefaultBothChannels 省略 channel 返回两渠道，字段齐备。
func TestDeviceTargetsDefaultBothChannels(t *testing.T) {
	h, _ := newDeviceTargetsHandler(t)
	rec, resp := getTargets(t, h, "", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if len(resp.Targets) != 2 {
		t.Fatalf("expected 2 targets, got %d", len(resp.Targets))
	}
	m := byUID(resp)

	u1 := m["u1"]
	if u1.Channel != "workbuddy" || u1.Variant != "domestic" || u1.ChannelID != 109144 || u1.Product != "WorkBuddy" || u1.Version != "5.13.2" {
		t.Fatalf("u1 variant wrong: %+v", u1)
	}
	if u1.Nickname != "n1" || u1.TMFURL == "" {
		t.Fatalf("u1 nickname/tmf wrong: %+v", u1)
	}
	if u1.TokenExpiresAt != 0 {
		t.Fatalf("u1 token_expires_at = %d, want 0 (no token)", u1.TokenExpiresAt)
	}
	if u1.SessionDead || u1.SessionDeadReason != "" {
		t.Fatalf("u1 should not be session_dead: %+v", u1)
	}
	if u1.Profile["1"][:3] != "PC-" || u1.Profile["23"] == "" {
		t.Fatalf("u1 profile malformed: %+v", u1.Profile)
	}

	u2 := m["u2"]
	if u2.Channel != "workbuddyai" || u2.Variant != "overseas" || u2.ChannelID != 400111 || u2.Product != "WorkBuddy AI" || u2.Version != "5.12.5" {
		t.Fatalf("u2 variant wrong: %+v", u2)
	}
	if len(u2.Profile) == 0 || u2.Profile["1"][:3] != "PC-" {
		t.Fatalf("u2 profile malformed: %+v", u2.Profile)
	}
	if u2.TMFURL != "https://www.turingfraud.net" {
		t.Fatalf("u2 tmf_url = %q", u2.TMFURL)
	}
	if u2.TokenExpiresAt <= 0 {
		t.Fatalf("u2 token_expires_at = %d, want >0", u2.TokenExpiresAt)
	}
	if !u2.SessionDead || u2.SessionDeadReason != "12153 test" {
		t.Fatalf("u2 session_dead not surfaced: %+v", u2)
	}
}

// TestDeviceTargetsLazyGenerateThenReuse 首次惰性生成落盘，二次复用不重生。
func TestDeviceTargetsLazyGenerateThenReuse(t *testing.T) {
	h, profDir := newDeviceTargetsHandler(t)
	_, first := getTargets(t, h, "?channel=workbuddy", true)
	if len(first.Targets) != 1 {
		t.Fatalf("expected 1 target, got %d", len(first.Targets))
	}
	host1 := first.Targets[0].Profile["1"]

	// 文件已落盘且含 u1。
	raw, err := os.ReadFile(filepath.Join(profDir, "device-profiles-workbuddy.json"))
	if err != nil {
		t.Fatalf("profile file not written: %v", err)
	}
	if !strings.Contains(string(raw), "u1") {
		t.Fatalf("profile file missing u1: %s", raw)
	}

	_, second := getTargets(t, h, "?channel=workbuddy", true)
	host2 := second.Targets[0].Profile["1"]
	if host1 != host2 {
		t.Fatalf("identity changed across calls (regenerated): %q -> %q", host1, host2)
	}
}

// TestDeviceTargetsFilterAndUnknown channel 过滤生效、未知 channel 显式 400。
func TestDeviceTargetsFilterAndUnknown(t *testing.T) {
	h, _ := newDeviceTargetsHandler(t)
	if rec, resp := getTargets(t, h, "?channel=workbuddy", true); rec.Code != 200 || len(resp.Targets) != 1 || resp.Targets[0].UID != "u1" {
		t.Fatalf("filter workbuddy: code=%d resp=%+v", rec.Code, resp)
	}
	if rec, resp := getTargets(t, h, "?channel=workbuddyai", true); rec.Code != 200 || len(resp.Targets) != 1 || resp.Targets[0].UID != "u2" {
		t.Fatalf("filter workbuddyai: code=%d resp=%+v", rec.Code, resp)
	}
	if rec, _ := getTargets(t, h, "?channel=bogus", true); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown channel status = %d, want 400", rec.Code)
	}
}

// TestDeviceTargetsRequiresAuth 无 API Key ⇒ 401。
func TestDeviceTargetsRequiresAuth(t *testing.T) {
	h, _ := newDeviceTargetsHandler(t)
	if rec, _ := getTargets(t, h, "", false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

// TestDeviceTargetsExcludesDisabled 停用账号不列出（session_dead 仍列出）。
func TestDeviceTargetsExcludesDisabled(t *testing.T) {
	h, _ := newDeviceTargetsHandler(t)
	h.getRuntime(provider.WorkBuddy).Pool.Disable("u1", "test disable")
	_, resp := getTargets(t, h, "", true)
	if len(resp.Targets) != 1 || resp.Targets[0].UID != "u2" {
		t.Fatalf("disabled u1 should be excluded; got %+v", resp.Targets)
	}
}

// TestDeviceTargetsExpiredTokenIsZero 过期 token 的 token_expires_at 必须为 0。
func TestDeviceTargetsExpiredTokenIsZero(t *testing.T) {
	dir := t.TempDir()
	profDir := filepath.Join(dir, "profiles")
	acc := mkAcct(t, dir, "workbuddyai", "u9", "n9", "workbuddyai-u9.json", map[string]string{
		"device_token":            "v3:old",
		"device_token_expires_at": strconv.FormatInt(time.Now().Add(-time.Minute).Unix(), 10),
	})
	p := pool.New(filepath.Join(dir, "state.json"))
	p.Add(acc)
	h := NewHandler(Config{
		Runtimes:          map[provider.Kind]*Runtime{provider.WorkBuddyAI: {Kind: provider.WorkBuddyAI, Pool: p}},
		APIKey:            "k",
		DeviceProfilesDir: profDir,
		HardCooldown:      time.Hour, SoftCooldown: time.Minute, ErrThreshold: 1, ErrCooldown: time.Minute,
	})
	_, resp := getTargets(t, h, "", true)
	if len(resp.Targets) != 1 {
		t.Fatalf("expected 1 target, got %d", len(resp.Targets))
	}
	if resp.Targets[0].TokenExpiresAt != 0 {
		t.Fatalf("expired token should expose token_expires_at 0, got %d", resp.Targets[0].TokenExpiresAt)
	}
}
