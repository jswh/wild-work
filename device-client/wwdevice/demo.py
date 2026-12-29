"""离线演示：内置一个内存版 ww（无需真实网关/网络）+ 假 Signer，供 GUI --demo 运行。

演示数据覆盖多种状态（无 token / 即将过期 / 有 token 但需重登），全部走 T05 核心，
方便在没有任何后端与真 SDK 的机器上看界面（真机签名替换见 T07）。
"""

from __future__ import annotations

import json
import time
from urllib.parse import urlparse

from .api import Api
from .engine import Engine
from .signer import FakeSigner, Signer


class InMemoryWw:
    """最小内存实现：GET targets / PUT token，PUT 时更新 token_expires_at。"""

    def __init__(self, targets=None, clock=None):
        self.targets = [dict(t) for t in (targets or [])]
        self.clock = clock or time.time
        self.requests: list[tuple[str, str]] = []

    def request(self, method, url, headers, data, timeout):
        self.requests.append((method, url))
        path = urlparse(url).path
        if method == "GET" and path == "/api/device/targets":
            return 200, json.dumps({"targets": self.targets}).encode()
        if method == "PUT" and path == "/api/device/token":
            body = json.loads(data.decode("utf-8"))
            for t in self.targets:
                if t.get("channel") == body["channel"] and t.get("uid") == body["uid"]:
                    t["token_expires_at"] = int(self.clock()) + int(body.get("ttl_seconds", 600))
            return 200, json.dumps({"updated": 1}).encode()
        return 404, b"{}"


def sample_targets(now: int | None = None) -> list[dict]:
    now = int(time.time()) if now is None else int(now)
    base = {
        "variant": "overseas", "channel_id": 400111, "product": "WorkBuddy AI",
        "version": "5.12.5", "tmf_url": "https://www.turingfraud.net",
    }
    return [
        {"channel": "workbuddy", "uid": "wb-1001", "nickname": "设计-李",
         "variant": "domestic", "channel_id": 109144, "product": "WorkBuddy",
         "version": "5.13.2", "tmf_url": "https://www.turingfraud.net",
         "profile": {"1": "PC-A1B2", "2": "9F3K"},
         "token_expires_at": 0, "session_dead": False, "session_dead_reason": ""},
        {"channel": "workbuddyai", "uid": "wbai-2002", "nickname": "研发-Bob",
         **base, "profile": {"1": "PC-C3D4", "2": "2XQ7"},
         "token_expires_at": now + 90, "session_dead": False, "session_dead_reason": ""},
        {"channel": "workbuddyai", "uid": "wbai-3003", "nickname": "测试-Carol",
         **base, "profile": {"1": "PC-E5F6", "2": "7LM2"},
         "token_expires_at": now + 3600, "session_dead": True,
         "session_dead_reason": "12153 需重登"},
    ]


def build_demo_engine(channels=("workbuddy", "workbuddyai"), clock=None, signer: Signer | None = None):
    """返回 (engine, signer, transport)，已接内存 ww 与假 Signer。"""
    transport = InMemoryWw(sample_targets(int((clock or time.time)())), clock=clock)
    api = Api("http://demo.invalid", "demo-key", transport=transport)
    signer = signer or FakeSigner()
    engine = Engine(api, signer, list(channels), clock=(clock or time.time))
    return engine, signer, transport
