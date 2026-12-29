#!/usr/bin/env bash
# workbuddy 设备指纹 + Windows 签名客户端（spec `device-fingerprint-spec.md`）的
# ww 侧整机层可复跑入口（Go 层，非 panel⇄backend 那套 Node 套件）。
#
# 用例在 internal/app/e2e_device_{harness,fake,stories}_test.go：
#   真 server.Handler（真路由 + withAuth）+ 真 TCP 端口
#   → 真渠道客户端（CN `internal/upstream` / Intl `internal/workbuddyai`，基址注入假上游）
#   → 假上游 httptest 记录出站请求（X-Device-Token 只有出站侧能取证）
#   → 落盘的真 auth 文件与指纹文件（跨重登持久化断言）。
#
# 覆盖面（spec 用户故事 US1–US12，ww 侧）：
#   US1/US2 两渠道变体常量与稳定画像
#   US3     画像/seed 独立于 auth 落盘（重登重写 auth 后身份不漂）
#   US4     每次交接同图（仅易变字段 "16" 刷新）
#   US5     惰性生成（首次拉 targets 才落盘）
#   US6     targets 返回账号清单 + 画像 + 变体常量
#   US7     客户端回推 token 可按渠道（CN/Intl 各落各池）
#   US8     D3 形态校验（单行可见 ASCII + ≤128KiB）与拒绝不落盘
#   US9     CN 出站也带 X-Device-Token（与 Intl 一致）
#   US10    缺/过期 token → 降级链换备胎（不 502、不罚号）
#   US11    上游 12153 → 标「需重登」（不 Disable）
#   US12    targets 透出 token_expires_at + session_dead(+reason) + nickname
#
# 不打真上游：两条渠道所有上游基址（chat/billing/refresh）都指向假上游，凭据是假 token，
# 无调度器参与（AGENTS §0.1）。
#
# 用法：
#   bash scripts/e2e/device-fingerprint.sh                 # 全部（-v）
#   bash scripts/e2e/device-fingerprint.sh -run Fallback   # 附加参数透传给 go test
set -euo pipefail
cd "$(dirname "$0")/../.."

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
  go test ./internal/app/ -run '^TestE2E_Device' -count=1 -v "$@"
