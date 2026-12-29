"""GUI 展示逻辑（纯函数，无 tkinter 依赖）—— 便于无界面环境下单测。

GUI 只做「薄壳」：把 Engine 的 AccountState / Config 映射成可直接渲染的行与文案，
真正的调度/签名/推送逻辑全在 engine/api 核心层。
"""

from __future__ import annotations

import time
from dataclasses import is_dataclass
from typing import Any, Iterable

from .config import Config
from .engine import (
    STATUS_EXPIRING,
    STATUS_FAILED,
    STATUS_OK,
    STATUS_SESSION_DEAD,
    STATUS_SIGNING,
)

# 状态 → 中文标签（GUI 徽标文案，单一来源）。
STATUS_LABELS: dict[str, str] = {
    STATUS_OK: "正常",
    STATUS_EXPIRING: "即将过期",
    STATUS_SESSION_DEAD: "需重登",
    STATUS_SIGNING: "签名中",
    STATUS_FAILED: "签名失败",
}


def status_label(status: str) -> str:
    return STATUS_LABELS.get(status, status)


def format_remaining(expires_at: int, now: float) -> str:
    """令牌剩余：无 token → "—"；已过期 → "已过期"；否则 mm:ss。"""
    if expires_at <= 0:
        return "—"
    rem = int(expires_at - now)
    if rem <= 0:
        return "已过期"
    minutes, seconds = divmod(rem, 60)
    return f"{minutes:02d}:{seconds:02d}"


def format_last_sign(ts: float) -> str:
    if not ts or ts <= 0:
        return "—"
    return time.strftime("%H:%M:%S", time.gmtime(ts))


def account_row(state: Any, now: float) -> dict[str, Any]:
    return {
        "channel": state.channel,
        "uid": state.uid,
        "status": status_label(state.status),
        "status_raw": state.status,
        "remaining": format_remaining(getattr(state, "token_expires_at", 0), now),
        "last_sign": format_last_sign(getattr(state, "last_sign_at", 0.0)),
        "last_error": getattr(state, "last_error", ""),
    }


def account_rows(states: Iterable[Any], now: float) -> list[dict[str, Any]]:
    rows = [account_row(s, now) for s in states]
    rows.sort(key=lambda r: (r["channel"], r["uid"]))
    return rows


def summary(states: Iterable[Any]) -> dict[str, int]:
    counts = {label: 0 for label in STATUS_LABELS.values()}
    for s in states:
        label = status_label(getattr(s, "status", ""))
        counts[label] = counts.get(label, 0) + 1
    return counts


def connection_status(configured: bool, last_poll_ok: bool) -> str:
    if not configured:
        return "未配置"
    return "已连接" if last_poll_ok else "离线"


def can_operate(configured: bool, last_poll_ok: bool) -> bool:
    """顶部操作（刷新/全部重签）是否可用：已配置且在线才可用。"""
    return bool(configured and last_poll_ok)


def mask_key(key: str) -> str:
    """API Key 脱敏：短 key 全遮；长 key 露首尾各 4 位。"""
    if not key:
        return ""
    if len(key) <= 8:
        return "****"
    return key[:4] + "****" + key[-4:]


def settings_view(cfg: Config, reveal_key: bool = False) -> dict[str, Any]:
    """设置页展示数据：默认脱敏 api_key，reveal_key=True 才给明文（眼睛）。"""
    return {
        "ww_url": cfg.ww_url,
        "api_key": cfg.api_key if reveal_key else mask_key(cfg.api_key),
        "api_key_masked": not reveal_key,
        "channels": list(cfg.channels),
        "poll_seconds": cfg.poll_seconds,
        "autostart": cfg.autostart,
        "sdk_paths": dict(cfg.sdk_paths),
    }
