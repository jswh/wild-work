"""客户端配置：%APPDATA%/wildwork-device-client/config.json。

安全红线：api_key 是受限凭据，**绝不进日志**。因此 Config 的 __repr__/__str__ 一律
脱敏，另提供 redacted() 供需要打印配置结构的地方使用；日志代码不要直接打印
api_key 字段。
"""

from __future__ import annotations

import json
import os
from dataclasses import dataclass, field
from typing import Any


DEFAULT_CHANNELS = ("workbuddy", "workbuddyai")
DEFAULT_POLL_SECONDS = 60


def default_config_path() -> str:
    """返回默认配置路径。Windows 用 %APPDATA%；其他平台回落 ~/.config。"""
    base = os.environ.get("APPDATA") or os.path.expanduser("~/.config")
    return os.path.join(base, "wildwork-device-client", "config.json")


@dataclass
class Config:
    ww_url: str = "http://127.0.0.1:7863"
    api_key: str = ""
    channels: list[str] = field(default_factory=lambda: list(DEFAULT_CHANNELS))
    poll_seconds: int = DEFAULT_POLL_SECONDS
    autostart: bool = False
    sdk_paths: dict[str, str] = field(default_factory=dict)

    # ---- 序列化 ----
    def to_dict(self) -> dict[str, Any]:
        return {
            "ww_url": self.ww_url,
            "api_key": self.api_key,
            "channels": list(self.channels),
            "poll_seconds": self.poll_seconds,
            "autostart": self.autostart,
            "sdk_paths": dict(self.sdk_paths),
        }

    @classmethod
    def from_dict(cls, data: dict[str, Any]) -> "Config":
        # 宽容解析：未知字段忽略，缺失字段用默认值（老配置零迁移）。
        base = cls()
        channels = data.get("channels")
        return cls(
            ww_url=str(data.get("ww_url", base.ww_url)),
            api_key=str(data.get("api_key", base.api_key)),
            channels=[str(c) for c in channels] if isinstance(channels, list) else list(base.channels),
            poll_seconds=int(data.get("poll_seconds", base.poll_seconds) or DEFAULT_POLL_SECONDS),
            autostart=bool(data.get("autostart", base.autostart)),
            sdk_paths={str(k): str(v) for k, v in (data.get("sdk_paths") or {}).items()},
        )

    def normalized(self) -> "Config":
        """返回校验后的副本：poll_seconds 至少为 1；渠道去重保序。"""
        poll = self.poll_seconds if self.poll_seconds and self.poll_seconds > 0 else DEFAULT_POLL_SECONDS
        seen: list[str] = []
        for c in self.channels:
            if c and c not in seen:
                seen.append(c)
        return Config(
            ww_url=self.ww_url.rstrip("/"),
            api_key=self.api_key,
            channels=seen or list(DEFAULT_CHANNELS),
            poll_seconds=poll,
            autostart=self.autostart,
            sdk_paths=dict(self.sdk_paths),
        )

    # ---- 读写 ----
    @classmethod
    def load(cls, path: str) -> "Config":
        with open(path, "r", encoding="utf-8") as f:
            return cls.from_dict(json.load(f)).normalized()

    @classmethod
    def load_or_default(cls, path: str) -> "Config":
        try:
            return cls.load(path)
        except FileNotFoundError:
            return cls().normalized()

    def save(self, path: str) -> None:
        os.makedirs(os.path.dirname(os.path.abspath(path)), exist_ok=True)
        tmp = path + ".tmp"
        with open(tmp, "w", encoding="utf-8") as f:
            json.dump(self.normalized().to_dict(), f, ensure_ascii=False, indent=2)
        os.replace(tmp, path)
        _restrict_perms(path)

    # ---- 脱敏 ----
    def redacted(self) -> dict[str, Any]:
        d = self.to_dict()
        if d.get("api_key"):
            d["api_key"] = "***"
        return d

    def __repr__(self) -> str:  # 防止调试打印泄漏 api_key
        return f"Config(ww_url={self.ww_url!r}, api_key='***', channels={self.channels!r}, poll_seconds={self.poll_seconds!r})"


def _restrict_perms(path: str) -> None:
    """尽力把配置文件权限收成仅属主可读写（Windows 上忽略；靠 ACL）。"""
    try:
        os.chmod(path, 0o600)
    except OSError:
        pass
