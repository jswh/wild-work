// effort.go 思考档位归一（协议 §2.3「思考（推理）控制」）。
//
// codearts 上游只认三档 **low / high / max**（注意不是 OpenAI 常见的 low/medium/high），
// 而各客户端各有各的档位词汇（pi 是 off/minimal/low/medium/high/xhigh/max，Claude Code 走
// Anthropic 边缘时恒定发 medium）。本文件负责把客户端档位翻译成上游线值，翻译不了的一律丢弃。
//
// 判据层级（AGENTS §0.1）：
//   - low/high/max 三档上游支持 = **实测**（owner 2026-12-05，样本 glm-5.3-flash）；
//   - `medium→high` / `minimal→low` / `xhigh→max` = **本工具决定**（就近映射，不是上游声明；
//     与 lingxi 的 mapEffort「medium 与 high 同档、避免丢档」同款）；
//   - 「上游收到未知值会怎样」= **未实证**，且因本函数把未知值一律丢弃而**不可达**——
//     故无需为此打上游探针。
package codearts

import "strings"

// mapEffort 把客户端档位归一成 codearts 上游线值；返回空串 = **丢弃该字段**（走上游默认）。
//
// 大小写/首尾空白宽松归一（客户端可能发 "High"）；无法识别的取值（off/none/未知/空）返回空串。
// 「关闭思考」不是档位取值——它由客户端的 `thinking:{type:"disabled"}` 表达（实测有效，
// 胖虎 msg 17509295：reasoning_tokens=1），与 effort 无关。
func mapEffort(effort string) string {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "low":
		return "low"
	case "high":
		return "high"
	case "max":
		return "max"
	case "medium":
		return "high" // 升档：上游无 medium，就近取 high（与 lingxi 一致，避免丢档）
	case "minimal":
		return "low" // 上游最低档就是 low
	case "xhigh":
		return "max" // 上游最高档就是 max
	default:
		return ""
	}
}
