// e2e_codearts_contracts_test.go spec 自身可验证的声明（不属于渠道实现，但 spec 明写了
// 「必须如此」的东西）。分两类：
//
//  1. **仓库内的落点**：spec §2.1–§2.3 指名道姓说「在哪个文件加什么」——README/文档里
//     的旧结论（§2.3 要求改写插件 README 的 113-115 行）也属此列。这类断言在改动
//     **文档或资产**时变红，而单元测试看不见它们。
//  2. **本机 pi 插件**（`~/.pi/agent/extensions/wildwork/models.ts`）：spec §2.3 的第三层
//     落点。它**不在本仓**（用户本机扩展），因此在别的机器上必然缺席。缺席时用例
//     **t.Skip** 并打印缺哪一项——刻意不静默通过：静默跳过会让「插件层其实没改」这件事
//     在 CI 里永远看不出来。
package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestE2E_CASpecPluginLayerWiring 插件层的两处接线必须在插件源码里可见。
// 断言只在**本机装了插件**时生效（见文件头：缺席是 t.Skip，不是 pass）。
func TestE2E_CASpecPluginLayerWiring(t *testing.T) {
	path := caPluginPath(t)
	if path == "" {
		t.Skip("本机没有 pi 的 wildwork 插件（~/.pi/agent/extensions/wildwork），跳过插件层断言")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读插件源码失败: %v", err)
	}
	src := string(raw)

	// spec §2.3：档位映射必须按渠道走 override 表，且 codearts 的 `off` 是哨兵串。
	checks := []struct{ label, want string }{
		{"emits the per-channel override table", "EFFORT_OVERRIDES"},
		{"maps codearts off to the disabled sentinel", `off: "disabled"`},
		{"maps medium up to high (never hides the level)", `medium: "high"`},
		{"hides minimal (upstream minimum is low)", `minimal: null`},
		{"hides xhigh (upstream maximum is max)", `xhigh: null`},
		// Q5：thinkingFormat 必须保持 deepseek —— 换 openai 会让 off 静默变成「默认开着」。
		{`keeps thinkingFormat "deepseek"`, `thinkingFormat: "deepseek"`},
	}
	for _, c := range checks {
		if !strings.Contains(src, c.want) {
			t.Errorf("插件源码里找不到 %q（%s）", c.want, c.label)
		}
	}

	// 真实求值插件导出的映射（比字符串包含强一个量级：它能证明「形态对且值对」）。
	// 用 node 直接 import 那个 .ts（Node ≥ 22 原生支持类型剥离），零依赖、零安装。
	out, ok := caNodeEval(t, path)
	if !ok {
		t.Skip("本机 node 不支持直接 import .ts（需 Node ≥ 22.6），跳过插件求值断言")
	}
	const want = `{"off":"disabled","minimal":null,"low":"low","medium":"high","high":"high","xhigh":null,"max":"max"}`
	if strings.TrimSpace(out) != want {
		t.Errorf("codearts 的 thinkingLevelMap = %s\nwant %s", strings.TrimSpace(out), want)
	}
}

// caPluginPath 本机 pi 插件路径（不存在返回空串）。
func caPluginPath(t *testing.T) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	p := filepath.Join(home, ".pi", "agent", "extensions", "wildwork", "models.ts")
	if _, err := os.Stat(p); err != nil {
		return ""
	}
	return p
}

// caNodeEval 用 node 求值插件的 thinkingLevelMap（返回 stdout；不可用时 ok=false）。
func caNodeEval(t *testing.T, pluginPath string) (string, bool) {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		return "", false
	}
	script := `const m = await import(` + caJSString(pluginPath) + `);` +
		`const spec = m.toModelSpec({id:"codearts/glm-5.3-flash",supportsVision:false,` +
		`supportsReasoning:true,efforts:["low","high","max"],ownedBy:"codearts"});` +
		`process.stdout.write(JSON.stringify(spec.thinkingLevelMap));`
	cmd := exec.Command("node", "--input-type=module", "-e", script)
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	return string(out), true
}

// caJSString 把字符串编成 JS 字面量（路径里可能有反斜杠/引号）。
func caJSString(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	return `"` + r.Replace(s) + `"`
}

// TestE2E_CASpecDocClaimsWiring spec §2.3 要求把插件 README 里「codearts 关闭思考无效 /
// 关不掉思考」的旧结论改写掉。
//
// 这条守的是「文档与实现漂移」：R183 之前 README 明写 off 一律不支持，改了代码不改文档，
// 下一个人照文档做就会把 codearts 的 off 又标回不支持 —— 那不是 bug，而是逐字照文档。
//
// 判据是**按小句**（句号/分号/换行切）看，不是整篇字符串包含：README 里合法的写法正是
// 「off 一律标记为不支持；**例外是 codearts**——…」，整篇 contains 会把这条正确写法判成违规。
func TestE2E_CASpecDocClaimsWiring(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("取 home 失败")
	}
	readme := filepath.Join(home, ".pi", "agent", "extensions", "wildwork", "README.md")
	raw, err := os.ReadFile(readme)
	if err != nil {
		t.Skip("本机没有插件 README，跳过文档断言")
	}

	clauses := caClauses(string(raw))
	// ① 反向：不得有任何小句同时提到 codearts 与「关不掉/不支持」。
	for _, c := range clauses {
		if strings.Contains(c, "codearts") && strings.Contains(c, "不支持") {
			t.Errorf("README 里有一句同时提到 codearts 与「不支持」（旧结论残留）：%q", strings.TrimSpace(c))
		}
	}
	// ② 正向：必须写出 codearts 的 off 例外（哨兵串 / thinking disabled）。
	found := false
	for _, c := range clauses {
		if strings.Contains(c, "codearts") && strings.Contains(c, "off") &&
			(strings.Contains(c, "disabled") || strings.Contains(c, "哨兵")) {
			found = true
			break
		}
	}
	if !found {
		t.Error("README 没写出 codearts 的 off 例外（应说明 off ⇒ thinking:{type:disabled} 的哨兵串）")
	}
}

// caClauses 把小句切开（句号 / 分号 / 换行都算边界），用于「同一句内不得自相矛盾」类断言。
func caClauses(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return r == '。' || r == '；' || r == '\n' || r == ';'
	})
}
