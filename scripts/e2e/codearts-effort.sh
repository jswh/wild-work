#!/usr/bin/env bash
# codearts 思考档位的**整机层**可复跑入口（Go 层，非 panel⇄backend 那套 Node 套件）。
#
# 用例在 internal/app/e2e_codearts_{harness,fake,stories,contracts}_test.go：
#   假上游（httptest：builtin 目录 + SSE 对话 + 会话心跳 + 积分）
#   → 真实 codearts.Client（Base 注入到假上游）→ 真 TCP 端口 → 真 /v1/* 与 /api/*
#   → 出站 body 由假上游侧记录（「档位到底发了什么」只有这一侧能给出证据）
#
# 覆盖面（spec `.scratch/codearts-effort/spec.md` 的 user story）：
#   US-01 上游原生的 low/high/max 原样到达
#   US-02 客户端词汇（medium/minimal/xhigh/大小写/空白）落到三档之一
#   US-03 映射不出的档位（off/none/未知/空/非字符串/null）**整键消失**（不是发空串）
#   US-04 模型面宣告 supported_efforts=[low,high,max]，且不编造 default_effort /
#         can_disable_thinking（R49）；渠道级声明覆盖全部条目
#   US-05 目录接口挂了 ⇒ 静态兜底同样宣告（mergeCatalog / modelInfos 两处都要填）
#   US-06 面板消费的 /api/fees 与 /v1/models 同源逐行带档位
#   US-07 别名（developer/devops）继承主力能力，对话走主力模型 + 归一后的档位 + 日志留痕
#   US-08 OpenAI Responses / Anthropic Messages 两条兼容入口都能把档位送到上游
#   US-09 关闭思考走 thinking:{type:disabled}，且**不会**同时发 reasoning_effort
#   US-10 档位归一是 codearts 私有的：自定义渠道收到的档位原样不动
#   US-11 版本号未因本特性 bump（spec D6）
#   US-12 面板「思考强度」注入与客户端显式档位互不覆盖
#   US-13 档位不影响流完整性（正文到达、DONE 归一、会话坑位归还）
#   US-14 非流式聚合同样吃到档位
#   契约 §2.3 本机 pi 插件：thinkingLevelMap 形态（本机未装插件时 SKIP，不静默通过）
#
# 不打真上游：上游一律 httptest，凭据是假 AK/SK；调度器两个时刻表都是显式空切片
# （R39：传 nil 会被补成默认 9:00/21:00，那正是「测试偷偷打上游」的形态）。
#
# 用法：
#   bash scripts/e2e/codearts-effort.sh                 # 全部（-v）
#   bash scripts/e2e/codearts-effort.sh -run Alias      # 附加参数原样透传给 go test
set -euo pipefail
cd "$(dirname "$0")/../.."

# go 不一定在 PATH 上（本仓常在没有 /usr/local/go 的机器上装了一份自备 toolchain）。
if ! command -v go >/dev/null 2>&1; then
  for cand in "$HOME/go/bin/go" /usr/lib/go/bin/go /usr/local/go/bin/go; do
    if [ -x "$cand" ]; then
      PATH="$(dirname "$cand"):$PATH"
      export PATH
      break
    fi
  done
fi

exec env GOPROXY="${GOPROXY:-https://goproxy.cn,direct}" \
  go test ./internal/app/ -run '^TestE2E_CA' -count=1 -v "$@"
