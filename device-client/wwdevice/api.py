"""对 ww 管理 API 的拉取/推送（GET /api/device/targets、PUT /api/device/token）。

HTTP 走 transport 抽象：默认 urllib 实现；测试注入假 transport，无需真网络。
鉴权统一 Authorization: Bearer <api_key>。
"""

from __future__ import annotations

import json
import urllib.error
import urllib.parse
import urllib.request
from dataclasses import dataclass, field
from typing import Any, Protocol


@dataclass
class Target:
    """GET /api/device/targets 的单条目标（只读状态 + 画像 + 变体常量）。"""

    channel: str
    uid: str
    nickname: str = ""
    variant: str = ""
    channel_id: int = 0
    product: str = ""
    version: str = ""
    tmf_url: str = ""
    profile: dict[str, str] = field(default_factory=dict)
    token_expires_at: int = 0
    session_dead: bool = False
    session_dead_reason: str = ""

    @classmethod
    def from_json(cls, obj: dict[str, Any]) -> "Target":
        profile = obj.get("profile") or {}
        return cls(
            channel=str(obj.get("channel", "")),
            uid=str(obj.get("uid", "")),
            nickname=str(obj.get("nickname", "")),
            variant=str(obj.get("variant", "")),
            channel_id=int(obj.get("channel_id", 0) or 0),
            product=str(obj.get("product", "")),
            version=str(obj.get("version", "")),
            tmf_url=str(obj.get("tmf_url", "")),
            profile={str(k): str(v) for k, v in profile.items()},
            token_expires_at=int(obj.get("token_expires_at", 0) or 0),
            session_dead=bool(obj.get("session_dead", False)),
            session_dead_reason=str(obj.get("session_dead_reason", "")),
        )

    def variant_dict(self) -> dict[str, Any]:
        """供 Signer.sign(profile, variant) 的变体参数。"""
        return {
            "variant": self.variant,
            "channel_id": self.channel_id,
            "product": self.product,
            "version": self.version,
            "tmf_url": self.tmf_url,
        }


class ApiError(Exception):
    def __init__(self, status: int, body: bytes | str):
        self.status = status
        self.body = body
        super().__init__(f"ww api http {status}: {_short(body)}")


class Transport(Protocol):
    def request(
        self, method: str, url: str, headers: dict[str, str], data: bytes | None, timeout: float
    ) -> tuple[int, bytes]: ...


class UrllibTransport:
    """标准库实现（运行时唯一依赖）。非 2xx 也返回 (status, body)，由 Api 决策。"""

    def request(
        self, method: str, url: str, headers: dict[str, str], data: bytes | None, timeout: float
    ) -> tuple[int, bytes]:
        req = urllib.request.Request(url, data=data, headers=headers, method=method)
        try:
            with urllib.request.urlopen(req, timeout=timeout) as resp:
                return resp.status, resp.read()
        except urllib.error.HTTPError as e:  # 4xx/5xx
            return e.code, e.read()


class Api:
    def __init__(self, base_url: str, api_key: str, transport: Transport | None = None, timeout: float = 30.0):
        self.base_url = base_url.rstrip("/")
        self.api_key = api_key
        self.transport: Transport = transport or UrllibTransport()
        self.timeout = timeout

    def _headers(self) -> dict[str, str]:
        return {
            "Authorization": f"Bearer {self.api_key}",
            "Content-Type": "application/json",
            "Accept": "application/json",
        }

    def get_targets(self, channel: str | None = None) -> list[Target]:
        url = self.base_url + "/api/device/targets"
        if channel:
            url += "?channel=" + urllib.parse.quote(channel)
        status, body = self.transport.request("GET", url, self._headers(), None, self.timeout)
        if status != 200:
            raise ApiError(status, body)
        data = json.loads(body or b"{}")
        return [Target.from_json(x) for x in data.get("targets", [])]

    def put_token(self, channel: str, uid: str, token: str, ttl_seconds: int) -> dict[str, Any]:
        payload = json.dumps(
            {"channel": channel, "uid": uid, "token": token, "ttl_seconds": int(ttl_seconds)}
        ).encode("utf-8")
        status, body = self.transport.request(
            "PUT", self.base_url + "/api/device/token", self._headers(), payload, self.timeout
        )
        if status != 200:
            raise ApiError(status, body)
        return json.loads(body or b"{}")


def _short(body: bytes | str) -> str:
    if isinstance(body, bytes):
        body = body.decode("utf-8", "replace")
    return body[:200]
