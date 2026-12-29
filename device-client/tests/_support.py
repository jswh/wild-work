"""测试辅助：假 ww HTTP transport + target 构造器（标准库，无第三方依赖）。"""

from __future__ import annotations

import json
import time
from urllib.parse import urlparse


class FakeTransport:
    """模拟 ww 的 transport：内存维护 targets，PUT 时更新 token_expires_at。"""

    def __init__(self, clock=None):
        self.requests: list[dict] = []
        self.targets: list[dict] = []
        self.status_override: int | None = None
        self.clock = clock or time.time

    def request(self, method, url, headers, data, timeout):
        self.requests.append(
            {"method": method, "url": url, "headers": dict(headers), "data": data}
        )
        path = urlparse(url).path
        if self.status_override is not None:
            return self.status_override, b'{"error":"forced"}'
        if method == "GET" and path == "/api/device/targets":
            return 200, json.dumps({"targets": self.targets}).encode()
        if method == "PUT" and path == "/api/device/token":
            body = json.loads(data.decode("utf-8"))
            for t in self.targets:
                if t.get("channel") == body["channel"] and t.get("uid") == body["uid"]:
                    t["token_expires_at"] = int(self.clock()) + int(body.get("ttl_seconds", 600))
            return 200, json.dumps({"updated": 1, "ttl": body.get("ttl_seconds"), "expires_at": 0}).encode()
        return 404, b"{}"


def target_dict(uid, channel="workbuddy", token_expires_at=0, session_dead=False,
                host="PC-AAAA", profile=None):
    return {
        "channel": channel,
        "uid": uid,
        "nickname": "n-" + uid,
        "variant": "domestic" if channel == "workbuddy" else "overseas",
        "channel_id": 109144 if channel == "workbuddy" else 400111,
        "product": "WorkBuddy" if channel == "workbuddy" else "WorkBuddy AI",
        "version": "5.13.2" if channel == "workbuddy" else "5.12.5",
        "tmf_url": "https://www.turingfraud.net",
        "profile": profile or {"1": host, "2": "ABCD"},
        "token_expires_at": token_expires_at,
        "session_dead": session_dead,
        "session_dead_reason": "dead" if session_dead else "",
    }


def put_bodies(transport: FakeTransport) -> list[dict]:
    """返回所有 PUT /api/device/token 的请求体（已解码）。"""
    out = []
    for r in transport.requests:
        if r["method"] == "PUT" and urlparse(r["url"]).path == "/api/device/token":
            out.append(json.loads(r["data"].decode("utf-8")))
    return out
