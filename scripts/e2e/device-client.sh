#!/usr/bin/env bash
# device-client 端到端套件入口（纯标准库，无 pytest/第三方依赖）。
#
#   bash scripts/e2e/device-client.sh
#   bash scripts/e2e/device-client.sh --ww-url http://127.0.0.1:7863 --api-key KEY
#
# 覆盖 spec 用户故事 13–21（客户端侧）。ww 侧（US1–US12）见
# scripts/e2e/device-fingerprint.sh。两条通道 fake ww 的契约由 Go 整机层锁定。
set -euo pipefail
cd "$(dirname "$0")/../.."

exec python3 scripts/e2e/device-client-e2e.py "$@"
