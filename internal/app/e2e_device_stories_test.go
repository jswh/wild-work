// e2e_device_stories_test.go 按 spec 用户故事（US1–US12）的 ww 侧端到端场景。
//
// 每个用例都以「客户端使用者 / 网关运营者」的视角经真 HTTP 操作一台装配好的 ww：
// getTargets = 客户端拉清单，putToken = 客户端回推，chat = 网关注入头后出站到假上游。
package app

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wild-work/internal/config"
)

// TestE2E_DFTargetsSurface US1/US2/US6/US12：两渠道清单 + 变体常量 + 只读状态透出 + 鉴权/过滤。
func TestE2E_DFTargetsSurface(t *testing.T) {
	future := time.Now().Add(time.Hour).Unix()
	env := dfNewEnv(t, dfEnvOptions{
		CN: []dfAccountSpec{{UID: "cn-1", Nickname: "国内一号"}},
		Intl: []dfAccountSpec{{
			UID: "intl-1", Nickname: "Intl One",
			Extra: map[string]string{
				"device_token":            "v3:already",
				"device_token_expires_at": jsonInt(future),
			},
		}},
	})
	// 把 Intl 号标成需重登，验证 targets 透出而非隐藏（§7.3）。
	env.intlPool.MarkSessionDead("intl-1", "12153 Offline user session not found")

	// 无鉴权 ⇒ 401。
	if code, _ := env.getTargets("", false); code != http.StatusUnauthorized {
		t.Fatalf("无 Bearer：status=%d，want 401", code)
	}

	// 省略 channel = 两渠道都返回。
	code, resp := env.getTargets("", true)
	if code != http.StatusOK {
		t.Fatalf("GET targets status=%d", code)
	}
	if len(resp.Targets) != 2 {
		t.Fatalf("targets 数量=%d，want 2", len(resp.Targets))
	}
	by := dfTargetByUID(resp)

	cn := by["cn-1"]
	if cn.Channel != "workbuddy" || cn.Variant != "domestic" || cn.ChannelID != 109144 ||
		cn.Product != "WorkBuddy" || !strings.HasPrefix(cn.Version, "5.13.") {
		t.Fatalf("CN 变体常量错：%+v", cn)
	}
	if cn.TMFURL == "" || cn.Nickname != "国内一号" {
		t.Fatalf("CN meta 缺失：%+v", cn)
	}
	if cn.TokenExpiresAt != 0 {
		t.Fatalf("CN 无 token，token_expires_at 应=0，got %d", cn.TokenExpiresAt)
	}
	if cn.SessionDead || cn.SessionDeadReason != "" {
		t.Fatalf("CN 不应 session_dead：%+v", cn)
	}
	dfAssertProfileSchema(t, "cn", cn.Profile)

	it := by["intl-1"]
	if it.Channel != "workbuddyai" || it.Variant != "overseas" || it.ChannelID != 400111 ||
		it.Product != "WorkBuddy AI" || it.Version != "5.12.5" {
		t.Fatalf("Intl 变体常量错：%+v", it)
	}
	if it.TMFURL != "https://www.turingfraud.net" {
		t.Fatalf("Intl tmf_url=%q", it.TMFURL)
	}
	if it.TokenExpiresAt != future {
		t.Fatalf("Intl token_expires_at=%d，want %d", it.TokenExpiresAt, future)
	}
	if !it.SessionDead || !strings.Contains(it.SessionDeadReason, "12153") {
		t.Fatalf("Intl session_dead 未透出：%+v", it)
	}
	dfAssertProfileSchema(t, "intl", it.Profile)

	// ?channel= 过滤。
	if _, onlyCN := env.getTargets("?channel=workbuddy", true); len(onlyCN.Targets) != 1 || onlyCN.Targets[0].UID != "cn-1" {
		t.Fatalf("?channel=workbuddy 过滤失效：%+v", onlyCN.Targets)
	}
	if _, onlyIntl := env.getTargets("?channel=workbuddyai", true); len(onlyIntl.Targets) != 1 || onlyIntl.Targets[0].UID != "intl-1" {
		t.Fatalf("?channel=workbuddyai 过滤失效：%+v", onlyIntl.Targets)
	}
	// 未知 channel ⇒ 显式 400。
	if code, _ := env.getTargets("?channel=bogus", true); code != http.StatusBadRequest {
		t.Fatalf("未知 channel：status=%d，want 400", code)
	}
	// 停用账号不出现在清单里。
	env.cnPool.Disable("cn-1", "test disable")
	if _, after := env.getTargets("", true); len(after.Targets) != 1 || after.Targets[0].UID != "intl-1" {
		t.Fatalf("停用账号仍被列出：%+v", after.Targets)
	}
}

func dfAssertProfileSchema(t *testing.T, label string, p map[string]string) {
	t.Helper()
	required := []string{
		"1", "2", "3", "5", "7", "8", "9", "10", "12", "13",
		"14", "15", "16", "17", "18", "19", "20", "21", "22", "23",
	}
	for _, k := range required {
		if strings.TrimSpace(p[k]) == "" {
			t.Fatalf("%s profile 缺字段 %q：%v", label, k, p)
		}
	}
	if !strings.HasPrefix(p["1"], "PC-") || len(p["1"]) != 7 {
		t.Fatalf("%s 字段1 形态错：%q", label, p["1"])
	}
	if len(p["18"]) != 47 {
		t.Fatalf("%s 字段18 宽度=%d，want 47", label, len(p["18"]))
	}
	if p["3"] != "2" || p["21"] != "34404" {
		t.Fatalf("%s 常量字段错：3=%q 21=%q", label, p["3"], p["21"])
	}
	gpus := strings.Split(p["23"], ":")
	if len(gpus) != 4 {
		t.Fatalf("%s 字段23 应有 4 段 GPU，got %d", label, len(gpus))
	}
	if !strings.HasPrefix(p["13"], "file_") || !strings.HasPrefix(p["14"], "file_") {
		t.Fatalf("%s 字段13/14 形态错：%q / %q", label, p["13"], p["14"])
	}
}

// TestE2E_DFLazyGenerationAndPersistenceAcrossRelogin US3/US5：惰性生成、独立存储、重登不丢身份。
func TestE2E_DFLazyGenerationAndPersistenceAcrossRelogin(t *testing.T) {
	profDir := filepath.Join(t.TempDir(), "data")
	env1 := dfNewEnv(t, dfEnvOptions{
		ProfilesDir: profDir,
		CN:          []dfAccountSpec{{UID: "cn-1", Nickname: "n1"}},
	})
	// 惰性：首次拉取之前没有任何指纹文件。
	profFile := filepath.Join(profDir, "device-profiles-workbuddy.json")
	if _, err := os.Stat(profFile); !os.IsNotExist(err) {
		t.Fatalf("首次 targets 之前不应有指纹文件：%v", err)
	}

	_, first := env1.getTargets("?channel=workbuddy", true)
	if len(first.Targets) != 1 {
		t.Fatalf("targets=%d", len(first.Targets))
	}
	p1 := first.Targets[0].Profile
	// 首次拉取即落盘且文件以 uid 为键。
	rawProf, err := os.ReadFile(profFile)
	if err != nil {
		t.Fatalf("指纹文件未落盘：%v", err)
	}
	if !strings.Contains(string(rawProf), `"cn-1"`) || !strings.Contains(string(rawProf), `"seed"`) {
		t.Fatalf("指纹文件缺少 uid/seed：%s", rawProf)
	}

	// 身份独立于 auth 文件：auth 文件里不应出现 seed 或画像字段。
	authPath := filepath.Join(env1.authDir, "workbuddy-cn-1.json")
	rawAuth, err := os.ReadFile(authPath)
	if err != nil {
		t.Fatalf("读 auth 文件失败：%v", err)
	}
	if strings.Contains(string(rawAuth), p1["1"]) || strings.Contains(string(rawAuth), `"seed"`) {
		t.Fatalf("画像/seed 不应写进 auth 文件：%s", rawAuth)
	}

	// 模拟重登：auth 文件被整文件重写（新 token、无 Extra），uid 不变。
	// 用同一 ProfilesDir 重新装配一台 ww（等价于重启/重载后按 uid 命中旧指纹）。
	env2 := dfNewEnv(t, dfEnvOptions{
		ProfilesDir: profDir,
		CN:          []dfAccountSpec{{UID: "cn-1", Nickname: "n1"}},
	})
	// 新环境的 auth 文件是全新的（新 token）；但身份必须由指纹文件维持。
	_, second := env2.getTargets("?channel=workbuddy", true)
	if len(second.Targets) != 1 {
		t.Fatalf("重登后 targets=%d", len(second.Targets))
	}
	p2 := second.Targets[0].Profile

	// 除易变字段 "16" 外逐字段相同（重登不得换机器）。
	id1, id2 := dfProfileIdentity(p1), dfProfileIdentity(p2)
	for k, v := range id1 {
		if id2[k] != v {
			t.Fatalf("重登后身份字段 %q 漂移：%q → %q", k, v, id2[k])
		}
	}
	if len(id1) != len(id2) {
		t.Fatalf("身份字段数量变了：%d → %d", len(id1), len(id2))
	}
}

// TestE2E_DFProfileStableAcrossHandoffs US4：同一账号每次换 token 用同一张画像（仅字段16随时间刷新）。
func TestE2E_DFProfileStableAcrossHandoffs(t *testing.T) {
	env := dfNewEnv(t, dfEnvOptions{
		CN: []dfAccountSpec{{UID: "cn-1", Nickname: "n1"}},
	})
	_, a := env.getTargets("?channel=workbuddy", true)
	pA := a.Targets[0].Profile
	time.Sleep(15 * time.Millisecond)
	_, b := env.getTargets("?channel=workbuddy", true)
	pB := b.Targets[0].Profile

	idA, idB := dfProfileIdentity(pA), dfProfileIdentity(pB)
	for k, v := range idA {
		if idB[k] != v {
			t.Fatalf("两次交接身份字段 %q 漂移：%q → %q", k, v, idB[k])
		}
	}
	var nA, nB int64
	if err := json.Unmarshal([]byte(pA["16"]), &nA); err != nil {
		t.Fatalf("字段16 非数字：%q", pA["16"])
	}
	if err := json.Unmarshal([]byte(pB["16"]), &nB); err != nil {
		t.Fatalf("字段16 非数字：%q", pB["16"])
	}
	if nB < nA {
		t.Fatalf("字段16 应随交接刷新不倒退：%d → %d", nA, nB)
	}

	// 回推一次 token 后再拉：身份仍不变。
	if code, _ := env.putToken(`{"channel":"workbuddy","uid":"cn-1","token":"v3:handoff","ttl_seconds":600}`, true); code != http.StatusOK {
		t.Fatalf("PUT token status=%d", code)
	}
	_, c := env.getTargets("?channel=workbuddy", true)
	idC := dfProfileIdentity(c.Targets[0].Profile)
	for k, v := range idA {
		if idC[k] != v {
			t.Fatalf("回推 token 后身份字段 %q 漂移：%q → %q", k, v, idC[k])
		}
	}
}

// TestE2E_DFTokenPushAndOutboundInjection US7/US9：渠道化回推落盘热生效 + 两渠道出站都带 X-Device-Token。
func TestE2E_DFTokenPushAndOutboundInjection(t *testing.T) {
	env := dfNewEnv(t, dfEnvOptions{
		CN:   []dfAccountSpec{{UID: "cn-1", Nickname: "n1"}},
		Intl: []dfAccountSpec{{UID: "intl-1", Nickname: "i1"}},
	})
	// 无 token 时 CN 直接对话会被门拦（不罚号），此处先推 token。
	code, raw := env.putToken(`{"channel":"workbuddy","uid":"cn-1","token":"v3:cn-token-1","ttl_seconds":600}`, true)
	if code != http.StatusOK {
		t.Fatalf("PUT CN token status=%d body=%s", code, raw)
	}
	var out struct {
		Updated   int   `json:"updated"`
		TTL       int   `json:"ttl"`
		ExpiresAt int64 `json:"expires_at"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("解码 PUT 响应失败：%v body=%s", err, raw)
	}
	if out.Updated != 1 || out.TTL != 600 || out.ExpiresAt <= time.Now().Unix() {
		t.Fatalf("PUT 响应异常：%+v", out)
	}

	// 落盘：auth 文件里有 token 与到期时刻（用户视角：重启后仍在）。
	authRaw, err := os.ReadFile(filepath.Join(env.authDir, "workbuddy-cn-1.json"))
	if err != nil {
		t.Fatalf("读 CN auth 文件失败：%v", err)
	}
	if !strings.Contains(string(authRaw), "v3:cn-token-1") || !strings.Contains(string(authRaw), "device_token_expires_at") {
		t.Fatalf("token 未落盘到 CN auth：%s", authRaw)
	}

	// 热生效：紧接着的对话出站真的带上它（假上游记录头）。
	if st, body, _ := env.chat("workbuddy/glm-5.2"); st != http.StatusOK {
		t.Fatalf("CN chat status=%d body=%s", st, body)
	}
	cnReqs := env.cnFake.ChatRequests()
	if len(cnReqs) != 1 {
		t.Fatalf("CN 假上游收到 %d 次请求，want 1", len(cnReqs))
	}
	if cnReqs[0].DeviceToken != "v3:cn-token-1" {
		t.Fatalf("CN 出站 X-Device-Token=%q，want v3:cn-token-1", cnReqs[0].DeviceToken)
	}

	// Intl 渠道各自回推：只动自己的池。
	if code, raw := env.putToken(`{"channel":"workbuddyai","uid":"intl-1","token":"v3:intl-token-2","ttl_seconds":600}`, true); code != http.StatusOK {
		t.Fatalf("PUT Intl token status=%d body=%s", code, raw)
	}
	if st, body, _ := env.chat("workbuddyai/hy3"); st != http.StatusOK {
		t.Fatalf("Intl chat status=%d body=%s", st, body)
	}
	intlReqs := env.intlFake.ChatRequests()
	if len(intlReqs) != 1 || intlReqs[0].DeviceToken != "v3:intl-token-2" {
		t.Fatalf("Intl 出站 X-Device-Token 错：%+v", intlReqs)
	}
	// CN 池的 token 不受 Intl 推送影响。
	if got := env.cnPool.AuthByUID("cn-1").ExtraSnapshot("device_token")["device_token"]; got != "v3:cn-token-1" {
		t.Fatalf("Intl 推送污染了 CN token：%q", got)
	}

	// 旧端点原样保留：只写 Intl（且不加 D3 校验），CN 不动。
	reqBody := []byte(`{"token":"legacy tok","ttl_seconds":600}`)
	if code, raw, _ := env.do(http.MethodPut, "/settings/device-token", env.bearer(), reqBody); code != http.StatusOK {
		t.Fatalf("旧端点 status=%d body=%s", code, raw)
	}
	if got := env.intlPool.AuthByUID("intl-1").ExtraSnapshot("device_token")["device_token"]; got != "legacy tok" {
		t.Fatalf("旧端点未写 Intl：%q", got)
	}
	if got := env.cnPool.AuthByUID("cn-1").ExtraSnapshot("device_token")["device_token"]; got != "v3:cn-token-1" {
		t.Fatalf("旧端点误写 CN：%q", got)
	}
}

// TestE2E_DFTokenFormValidation US8/D3：形态校验（单行可见 ASCII + ≤128KiB）+ 未知/错渠道拒绝。
func TestE2E_DFTokenFormValidation(t *testing.T) {
	env := dfNewEnv(t, dfEnvOptions{
		CN:   []dfAccountSpec{{UID: "cn-1", Nickname: "n1"}},
		Intl: []dfAccountSpec{{UID: "intl-1", Nickname: "i1"}},
	})
	// 先放一个基线 token，随后断言被拒请求不会覆盖它。
	if code, _ := env.putToken(`{"channel":"workbuddy","uid":"cn-1","token":"v3:baseline"}`, true); code != http.StatusOK {
		t.Fatalf("基线 token 写入失败")
	}

	long := strings.Repeat("a", 131073)
	cases := []struct{ name, body string }{
		{"empty", `{"channel":"workbuddy","uid":"cn-1","token":""}`},
		{"space", `{"channel":"workbuddy","uid":"cn-1","token":"v3:ab c"}`},
		{"newline", "{\"channel\":\"workbuddy\",\"uid\":\"cn-1\",\"token\":\"v3:ab\\nc\"}"},
		{"tab", "{\"channel\":\"workbuddy\",\"uid\":\"cn-1\",\"token\":\"v3:ab\\tc\"}"},
		{"del", "{\"channel\":\"workbuddy\",\"uid\":\"cn-1\",\"token\":\"v3:ab\u007fc\"}"},
		{"nonascii", `{"channel":"workbuddy","uid":"cn-1","token":"v3:abé"}`},
		{"too_long", `{"channel":"workbuddy","uid":"cn-1","token":"` + long + `"}`},
		{"bad_channel", `{"channel":"bogus","uid":"cn-1","token":"v3:x"}`},
		{"missing_channel", `{"uid":"cn-1","token":"v3:x"}`},
		{"unknown_uid", `{"channel":"workbuddy","uid":"nope","token":"v3:x"}`},
		{"cross_channel_uid", `{"channel":"workbuddy","uid":"intl-1","token":"v3:x"}`},
	}
	for _, c := range cases {
		if code, raw := env.putToken(c.body, true); code != http.StatusBadRequest {
			t.Fatalf("%s：status=%d，want 400（body=%s）", c.name, code, raw)
		}
	}
	// 被拒请求不得覆盖已有 token 或写入错渠道池。
	if got := env.cnPool.AuthByUID("cn-1").ExtraSnapshot("device_token")["device_token"]; got != "v3:baseline" {
		t.Fatalf("被拒请求改写了基线 token：%q", got)
	}
	if got := env.intlPool.AuthByUID("intl-1").ExtraSnapshot("device_token")["device_token"]; got != "" {
		t.Fatalf("跨渠道拒绝仍写入了 Intl：%q", got)
	}
	// 无鉴权 ⇒ 401。
	if code, _ := env.putToken(`{"channel":"workbuddy","uid":"cn-1","token":"v3:x"}`, false); code != http.StatusUnauthorized {
		t.Fatalf("无 Bearer PUT：status=%d，want 401", code)
	}
	// 非 v3: 前缀照收（只看字符与长度）；恰好 131072 字节接受（上限含）。
	if code, raw := env.putToken(`{"channel":"workbuddy","uid":"cn-1","token":"plain-token-123"}`, true); code != http.StatusOK {
		t.Fatalf("非 v3 前缀被拒：status=%d body=%s", code, raw)
	} else {
		var o struct {
			TTL int `json:"ttl"`
		}
		_ = json.Unmarshal(raw, &o)
		if o.TTL != 600 {
			t.Fatalf("ttl 缺省应=600，got %d", o.TTL)
		}
	}
	// ttl 超上限夹到 3600（D6）。
	if code, raw := env.putToken(`{"channel":"workbuddy","uid":"cn-1","token":"v3:cap","ttl_seconds":99999}`, true); code != http.StatusOK {
		t.Fatalf("超长 ttl 应接受并夹上限：status=%d body=%s", code, raw)
	} else {
		var o struct {
			TTL       int   `json:"ttl"`
			ExpiresAt int64 `json:"expires_at"`
		}
		_ = json.Unmarshal(raw, &o)
		if o.TTL != 3600 || o.ExpiresAt <= time.Now().Unix()+3000 {
			t.Fatalf("ttl 上限夹持错：%+v", o)
		}
	}
	exact := strings.Repeat("b", 131072)
	if code, raw := env.putToken(`{"channel":"workbuddy","uid":"cn-1","token":"`+exact+`"}`, true); code != http.StatusOK {
		t.Fatalf("恰好上限被拒：status=%d body=%s", code, truncateForLog(raw))
	}
}

// TestE2E_DFMissingOrExpiredTokenFallback US10：缺/过期 token 走降级链（不 502、不罚号）。
func TestE2E_DFMissingOrExpiredTokenFallback(t *testing.T) {
	future := time.Now().Add(30 * time.Minute).Unix()
	past := time.Now().Add(-time.Minute).Unix()

	// 子场景 1：CN 缺 token → 降级到 Intl 备胎（200 + 降级头，CN 上游 0 请求，CN 号不罚）。
	t.Run("cn_missing_token", func(t *testing.T) {
		env := dfNewEnv(t, dfEnvOptions{
			CN:   []dfAccountSpec{{UID: "cn-1", Nickname: "n1"}},
			Intl: []dfAccountSpec{{UID: "intl-1", Nickname: "i1", Extra: map[string]string{
				"device_token": "v3:intl-ok", "device_token_expires_at": jsonInt(future),
			}}},
			Fallbacks: []config.ModelFallbackRule{
				{From: "workbuddy/glm-5.2", To: []string{"workbuddyai/hy3"}},
			},
		})
		st, body, hdr := env.chat("workbuddy/glm-5.2")
		if st != http.StatusOK {
			t.Fatalf("应降级成功：status=%d body=%s", st, body)
		}
		if got := hdr.Get("X-Model-Fallback"); got != "workbuddy/glm-5.2 -> workbuddyai/hy3" {
			t.Fatalf("X-Model-Fallback=%q", got)
		}
		if n := env.cnFake.ChatCount(); n != 0 {
			t.Fatalf("缺 token 时不应向上游发请求，CN 收到 %d 次", n)
		}
		if n := env.intlFake.ChatCount(); n != 1 {
			t.Fatalf("备胎 Intl 应收到 1 次请求，got %d", n)
		}
		dfAssertNotPenalized(t, env, "cn-1")
	})

	// 子场景 2：CN token 已过期 ⇒ 与缺 token 同等降级。
	t.Run("cn_expired_token", func(t *testing.T) {
		env := dfNewEnv(t, dfEnvOptions{
			CN: []dfAccountSpec{{UID: "cn-1", Nickname: "n1", Extra: map[string]string{
				"device_token": "v3:expired", "device_token_expires_at": jsonInt(past),
			}}},
			Intl: []dfAccountSpec{{UID: "intl-1", Nickname: "i1", Extra: map[string]string{
				"device_token": "v3:intl-ok", "device_token_expires_at": jsonInt(future),
			}}},
			Fallbacks: []config.ModelFallbackRule{
				{From: "workbuddy/glm-5.2", To: []string{"workbuddyai/hy3"}},
			},
		})
		st, body, _ := env.chat("workbuddy/glm-5.2")
		if st != http.StatusOK {
			t.Fatalf("过期 token 应降级成功：status=%d body=%s", st, body)
		}
		if n := env.cnFake.ChatCount(); n != 0 {
			t.Fatalf("过期 token 不应出站，CN 收到 %d 次", n)
		}
		dfAssertNotPenalized(t, env, "cn-1")
	})

	// 子场景 3：Intl 缺 token 同样走降级（对称）。
	t.Run("intl_missing_token", func(t *testing.T) {
		env := dfNewEnv(t, dfEnvOptions{
			CN: []dfAccountSpec{{UID: "cn-1", Nickname: "n1", Extra: map[string]string{
				"device_token": "v3:cn-ok", "device_token_expires_at": jsonInt(future),
			}}},
			Intl: []dfAccountSpec{{UID: "intl-1", Nickname: "i1"}},
			Fallbacks: []config.ModelFallbackRule{
				{From: "workbuddyai/hy3", To: []string{"workbuddy/glm-5.2"}},
			},
		})
		st, body, _ := env.chat("workbuddyai/hy3")
		if st != http.StatusOK {
			t.Fatalf("Intl 缺 token 应降级成功：status=%d body=%s", st, body)
		}
		if n := env.intlFake.ChatCount(); n != 0 {
			t.Fatalf("Intl 缺 token 不应出站，收到 %d 次", n)
		}
		if n := env.cnFake.ChatCount(); n != 1 {
			t.Fatalf("备胎 CN 应收到 1 次，got %d", n)
		}
		dfAssertNotPenalized(t, env, "intl-1")
	})

	// 子场景 4：无备胎时也不得 502 透传（渠道级不可用 ⇒ 503），且不罚号。
	t.Run("no_fallback_not_502_no_penalty", func(t *testing.T) {
		env := dfNewEnv(t, dfEnvOptions{
			CN: []dfAccountSpec{{UID: "cn-1", Nickname: "n1"}},
		})
		st, body, _ := env.chat("workbuddy/glm-5.2")
		if st == http.StatusBadGateway {
			t.Fatalf("缺 token 不得 502 透传：status=%d body=%s", st, body)
		}
		if st != http.StatusServiceUnavailable {
			t.Fatalf("无备胎时缺 token 期望 503（渠道级不可用），got %d body=%s", st, body)
		}
		dfAssertNotPenalized(t, env, "cn-1")
	})
}

// TestE2E_DF12153SessionDeadSurfaced US11/US12：上游 12153 → 标「需重登」（不 Disable）且 targets 透出。
func TestE2E_DF12153SessionDeadSurfaced(t *testing.T) {
	env := dfNewEnv(t, dfEnvOptions{
		CN: []dfAccountSpec{{UID: "cn-1", Nickname: "n1", Extra: map[string]string{
			"device_token":            "v3:good",
			"device_token_expires_at": jsonInt(time.Now().Add(30 * time.Minute).Unix()),
		}}},
	})
	env.cnFake.SetChatResponse(http.StatusUnauthorized, `{"code":12153,"msg":"Offline user session not found"}`)

	st, _, _ := env.chat("workbuddy/glm-5.2")
	if st == http.StatusOK {
		t.Fatalf("上游 12153 不应被当成成功")
	}
	if n := env.cnFake.ChatCount(); n != 1 {
		t.Fatalf("应出站 1 次（有有效 token），got %d", n)
	}
	// 身份状态：session_dead 标记、不是停用。
	status := env.cnPool.List()
	if len(status) != 1 {
		t.Fatalf("池内账号数=%d", len(status))
	}
	acc := status[0]
	if !acc.SessionDead {
		t.Fatalf("12153 后应标 session_dead：%+v", acc)
	}
	if acc.Disabled {
		t.Fatalf("session_dead 不应等于停用（Disable）：%+v", acc)
	}
	if !strings.Contains(acc.SessionDeadReason, "12153") {
		t.Fatalf("session_dead_reason 未含 12153：%q", acc.SessionDeadReason)
	}

	// targets 只读透出，且该号仍被列出（供客户端保持供 token + GUI 标红）。
	code, resp := env.getTargets("?channel=workbuddy", true)
	if code != http.StatusOK {
		t.Fatalf("GET targets status=%d", code)
	}
	if len(resp.Targets) != 1 {
		t.Fatalf("session_dead 号仍应被 targets 列出，got %d", len(resp.Targets))
	}
	tv := resp.Targets[0]
	if !tv.SessionDead || !strings.Contains(tv.SessionDeadReason, "12153") {
		t.Fatalf("targets 未透出 session_dead：%+v", tv)
	}
	if tv.TokenExpiresAt <= 0 {
		t.Fatalf("token 仍有效，token_expires_at 应 >0，got %d", tv.TokenExpiresAt)
	}
}

func dfAssertNotPenalized(t *testing.T, env *dfEnv, uid string) {
	t.Helper()
	var found bool
	for _, s := range env.cnPool.List() {
		if s.UID == uid && env.cnPool != nil {
			found = true
			if s.Disabled || s.Cooling || s.ErrCount != 0 || s.SessionDead {
				t.Fatalf("账号被处罚（应不罚号）：%+v", s)
			}
		}
	}
	for _, s := range env.intlPool.List() {
		if s.UID == uid {
			found = true
			if s.Disabled || s.Cooling || s.ErrCount != 0 || s.SessionDead {
				t.Fatalf("账号被处罚（应不罚号）：%+v", s)
			}
		}
	}
	if !found {
		t.Fatalf("账号 %s 不在任一池里", uid)
	}
}

// TestE2E_DFCorruptProfileFileRecovers §7.1：损坏的指纹文件不得拖垮 targets（隔离后按缺省重建）。
func TestE2E_DFCorruptProfileFileRecovers(t *testing.T) {
	profDir := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(profDir, 0o755); err != nil {
		t.Fatal(err)
	}
	corrupt := filepath.Join(profDir, "device-profiles-workbuddy.json")
	if err := os.WriteFile(corrupt, []byte("{not valid json"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := dfNewEnv(t, dfEnvOptions{
		ProfilesDir: profDir,
		CN:          []dfAccountSpec{{UID: "cn-1", Nickname: "n1"}},
	})
	code, resp := env.getTargets("?channel=workbuddy", true)
	if code != http.StatusOK || len(resp.Targets) != 1 {
		t.Fatalf("损坏文件应隔离并重建：status=%d targets=%d", code, len(resp.Targets))
	}
	dfAssertProfileSchema(t, "recovered", resp.Targets[0].Profile)
	// 隔离备份保留现场（.corrupt-*），且新文件已是合法 JSON。
	entries, err := os.ReadDir(profDir)
	if err != nil {
		t.Fatal(err)
	}
	hasCorrupt, hasValid := false, false
	for _, e := range entries {
		name := e.Name()
		if strings.Contains(name, ".corrupt-") {
			hasCorrupt = true
		}
		if name == "device-profiles-workbuddy.json" {
			raw, _ := os.ReadFile(filepath.Join(profDir, name))
			var doc map[string]any
			if json.Unmarshal(raw, &doc) == nil {
				hasValid = true
			}
		}
	}
	if !hasCorrupt || !hasValid {
		t.Fatalf("期望有 .corrupt-* 备份与合法新文件：hasCorrupt=%v hasValid=%v", hasCorrupt, hasValid)
	}
}

// TestE2E_DFConcurrentLazyGeneration 并发首次拉 targets：不崩、身份一致、文件原子写。
func TestE2E_DFConcurrentLazyGeneration(t *testing.T) {
	env := dfNewEnv(t, dfEnvOptions{
		CN: []dfAccountSpec{{UID: "cn-1", Nickname: "n1"}},
	})
	const n = 8
	type result struct {
		code int
		prof map[string]string
	}
	ch := make(chan result, n)
	for i := 0; i < n; i++ {
		go func() {
			code, raw, _ := env.do(http.MethodGet, "/api/device/targets?channel=workbuddy", env.bearer(), nil)
			var r result
			r.code = code
			if code == http.StatusOK {
				var resp dfTargetsResp
				_ = json.Unmarshal(raw, &resp)
				if len(resp.Targets) == 1 {
					r.prof = resp.Targets[0].Profile
				}
			}
			ch <- r
		}()
	}
	var first map[string]string
	for i := 0; i < n; i++ {
		r := <-ch
		if r.code != http.StatusOK || r.prof == nil {
			t.Fatalf("并发请求失败：code=%d prof=%v", r.code, r.prof)
		}
		if first == nil {
			first = r.prof
			continue
		}
		for k, v := range dfProfileIdentity(first) {
			if r.prof[k] != v {
				t.Fatalf("并发请求身份漂移：字段 %q %q != %q", k, r.prof[k], v)
			}
		}
	}
}

func jsonInt(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
