package codearts

import (
	"reflect"
	"testing"

	"wild-work/internal/provider"
)

// wantEfforts 渠道级声明的三档（顺序即展示序）。
var wantEfforts = []string{"low", "high", "max"}

// assertDeclaredEfforts 断言每个模型条目都带三档、且 Default/CanDisable 保持「未声明」。
func assertDeclaredEfforts(t *testing.T, models []provider.ModelInfo) {
	t.Helper()
	if len(models) == 0 {
		t.Fatal("模型列表为空，无法断言档位宣告")
	}
	for _, m := range models {
		if !reflect.DeepEqual(m.ReasoningEfforts, wantEfforts) {
			t.Errorf("%s: ReasoningEfforts = %v, want %v", m.ID, m.ReasoningEfforts, wantEfforts)
		}
		if m.DefaultReasoningEffort != "" {
			t.Errorf("%s: DefaultReasoningEffort = %q, want 空（上游未声明，不编造）", m.ID, m.DefaultReasoningEffort)
		}
		if m.CanDisableThinking != nil {
			t.Errorf("%s: CanDisableThinking 必须为 nil（D3/Q9），实际 %v", m.ID, *m.CanDisableThinking)
		}
	}
}

// TestModelInfosDeclareEfforts 静态表路径（StaticModels → modelInfos）必须宣告三档。
func TestModelInfosDeclareEfforts(t *testing.T) {
	assertDeclaredEfforts(t, StaticModels())
}

// TestFetchModelsStaticFallbackDeclaresEfforts 动态目录路径（无凭据 ⇒ 回退静态合并）也必须宣告三档。
// 守 mergeCatalog().add 的填值：只填 modelInfos 会让真实走的动态路径漏宣告。
func TestFetchModelsStaticFallbackDeclaresEfforts(t *testing.T) {
	var c Client // 零值：无凭据 ⇒ 跳过 builtin 拉取、走静态兜底
	ms, err := c.FetchModels(nil)
	if err != nil {
		t.Fatalf("FetchModels: %v", err)
	}
	assertDeclaredEfforts(t, ms)
}

// TestMergeCatalogKeepsEfforts 直接锁 mergeCatalog 的 add 闭包：动态项与静态补齐项都必须带档位。
// 变异：add 闭包不填 ReasoningEfforts ⇒ 本用例红。
func TestMergeCatalogKeepsEfforts(t *testing.T) {
	dynamic := []modelEntry{{ID: "brand-new-model"}}
	fallback := []modelEntry{{ID: "GLM-5.2", ContextWindow: 300000}}
	out := mergeCatalog(dynamic, fallback)
	if len(out) != 2 {
		t.Fatalf("合并结果 = %d 条，want 2", len(out))
	}
	for _, mi := range out {
		if !reflect.DeepEqual(mi.ReasoningEfforts, wantEfforts) {
			t.Errorf("%s: ReasoningEfforts = %v, want %v（add 闭包必须填）", mi.ID, mi.ReasoningEfforts, wantEfforts)
		}
	}
}
