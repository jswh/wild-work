"""T10 真机验收采集工具：对某账号所在渠道连发 N 次 chat，记录每次状态码与失败标记。

用途：owner 在真机按 ACCEPTANCE.md 执行「CN+Intl 各 1 号连续 >20 次 chat 无 401/12153」，
用本工具产生可复跑的结构化证据（JSONL）。

    export WW_API_KEY=...                       # 建议走环境变量，避免出现在 shell 历史/进程树
    python tools/acceptance_chat.py \
        --ww-url http://<host>:7863 \
        --model workbuddy/<model> --count 25 --out cn_run.jsonl

判定：单次 ok = HTTP 200 且响应体不含失败标记（401/12153/ErrChannelUnavailable/no_healthy_account/
unauthorized/insufficient）。全部 ok 才算该号通过（退出码 0），否则退出码 1。
"""

from __future__ import annotations

import argparse
import json
import os
import sys
import time
import urllib.error
import urllib.request
from typing import Callable

Transport = Callable[[str, dict, bytes, float], "tuple[int, bytes]"]

# 真机验收判定的失败标记（命中任一即视为该次不通过）。
FAIL_MARKERS = (
    "401",
    "12153",
    "ErrChannelUnavailable",
    "no_healthy_account",
    "unauthorized",
    "insufficient",
)


def _urllib_post(url: str, headers: dict, data: bytes, timeout: float) -> "tuple[int, bytes]":
    req = urllib.request.Request(url, data=data, headers=headers, method="POST")
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            return resp.status, resp.read()
    except urllib.error.HTTPError as exc:
        return exc.code, exc.read()
    except Exception as exc:  # noqa: BLE001  (网络错误记 0 + 文本)
        return 0, str(exc).encode("utf-8", "replace")


def evaluate(status: int, body: bytes) -> "tuple[bool, list[str]]":
    text = body.decode("utf-8", "replace")
    hits = [m for m in FAIL_MARKERS if m in text]
    return (status == 200 and not hits), hits


def run(ww_url: str, api_key: str, model: str, count: int = 25, *,
        transport: Transport | None = None, timeout: float = 60.0,
        sleep: float = 0.0, logger=print) -> "tuple[list[dict], int]":
    """连发 count 次，返回 (逐次结果, 通过数)。transport 可注入便于单测。"""
    transport = transport or _urllib_post
    url = ww_url.rstrip("/") + "/v1/chat/completions"
    headers = {"Authorization": "Bearer " + api_key, "Content-Type": "application/json"}
    results: list[dict] = []
    for i in range(1, count + 1):
        payload = json.dumps({
            "model": model,
            "messages": [{"role": "user", "content": f"acceptance ping {i}"}],
            "max_tokens": 16,
            "stream": False,
        }).encode("utf-8")
        t0 = time.time()
        status, body = transport(url, headers, payload, timeout)
        ms = int((time.time() - t0) * 1000)
        ok, hits = evaluate(status, body)
        results.append({"i": i, "status": status, "ok": ok, "markers": hits, "ms": ms})
        logger(f"[{i}/{count}] status={status} ok={ok} markers={hits or '-'} {ms}ms")
        if sleep:
            time.sleep(sleep)
    passed = sum(1 for r in results if r["ok"])
    return results, passed


def summarize(results: "list[dict]") -> dict:
    total = len(results)
    passed = sum(1 for r in results if r["ok"])
    return {"total": total, "passed": passed, "failed": total - passed}


def main(argv=None) -> int:
    p = argparse.ArgumentParser(description="T10 真机验收：连续 chat 采集")
    p.add_argument("--ww-url", required=True, help="网关地址，如 http://host:7863")
    p.add_argument("--api-key", default=os.environ.get("WW_API_KEY", ""),
                   help="面板 API Key（建议用 WW_API_KEY 环境变量，避免落 shell 历史）")
    p.add_argument("--model", required=True, help="路由到目标账号的模型，如 workbuddy/<model>")
    p.add_argument("--count", type=int, default=25, help="连续请求次数（验收要求 >20）")
    p.add_argument("--out", default="", help="逐次结果 JSONL 输出路径（留空则不落盘）")
    p.add_argument("--sleep", type=float, default=0.0, help="每次间隔秒（默认 0）")
    a = p.parse_args(argv)
    if not a.api_key:
        print("缺少 api_key：请设 WW_API_KEY 或 --api-key", file=sys.stderr)
        return 2
    results, _passed = run(a.ww_url, a.api_key, a.model, a.count, sleep=a.sleep)
    summary = summarize(results)
    print("SUMMARY " + json.dumps(summary, ensure_ascii=False))
    if a.out:
        with open(a.out, "w", encoding="utf-8") as f:
            for r in results:
                f.write(json.dumps(r, ensure_ascii=False) + "\n")
        print("saved: " + a.out)
    return 0 if summary["failed"] == 0 else 1


if __name__ == "__main__":
    raise SystemExit(main())
