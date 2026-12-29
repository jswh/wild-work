// e2e_device_crosslang_test.go 跨语言线协议契约：真 Python 客户端（device-client/wwdevice）
// 打真 Go ww 设备端点，验证两端字段名/形状/鉴权真的对得上。
//
// 为什么补这一条：Go 整机层锁「Go 端对外契约」，Python 套件锁「客户端逻辑（对假 ww）」。
// 两端各自绿不代表线协议一致（字段改名、鉴权头写法、channel 取值都会两边各自通过）。
// 本测试把真实客户端（Api 真 urllib + Engine 调度）打到真实 Go handler 上，跑一次
// 「拉 targets → 签（stub）→ 回推 PUT → 回读 token_expires_at」闭环。
//
// 环境无 python3 时 SKIP（不静默通过：-v 可见 --- SKIP）。
package app

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestE2E_DFClientScriptAgainstRealWw(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 不可用，跳过跨语言契约联调")
	}
	env := dfNewEnv(t, dfEnvOptions{
		CN:   []dfAccountSpec{{UID: "cn-1", Nickname: "n1"}},
		Intl: []dfAccountSpec{{UID: "ai-1", Nickname: "i1"}},
	})
	script := filepath.Join(dfRepoRoot(t), "scripts", "e2e", "device-client-e2e.py")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, py, script, "--ww-url", env.base, "--api-key", env.apiKey)
	cmd.Dir = dfRepoRoot(t)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Python 客户端对真 ww 联调失败：%v\n%s", err, out)
	}
	// 脚本末行是 JSON 汇总。
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	last := lines[len(lines)-1]
	var summary struct {
		OK    bool `json:"ok"`
		Fails int  `json:"failed"`
	}
	if jerr := json.Unmarshal([]byte(last), &summary); jerr != nil {
		t.Fatalf("解析联调汇总失败：%v\nlast=%s\nfull=%s", jerr, last, out)
	}
	if !summary.OK || summary.Fails != 0 {
		t.Fatalf("联调断言失败：%s\n%s", last, out)
	}

	// Go 侧确认：客户端回推确实落到了两渠道各自的账号里（跨语言调用真的生效）。
	cnTok := env.cnPool.AuthByUID("cn-1").ExtraSnapshot("device_token")["device_token"]
	aiTok := env.intlPool.AuthByUID("ai-1").ExtraSnapshot("device_token")["device_token"]
	if !strings.HasPrefix(cnTok, "v3:stub-") || !strings.HasPrefix(aiTok, "v3:stub-") {
		t.Fatalf("客户端回推未落盘：cn=%q ai=%q", cnTok, aiTok)
	}
	_, resp := env.getTargets("", true)
	for _, tv := range resp.Targets {
		if tv.TokenExpiresAt <= 0 {
			t.Fatalf("回推后 targets 应透出 token_expires_at>0：%+v", tv)
		}
	}
}

// dfRepoRoot 从测试工作目录（internal/app）回溯仓库根。
func dfRepoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("定位仓库根失败: %v", err)
	}
	return root
}
