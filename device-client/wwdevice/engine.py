"""调度 + 状态机核心（不依赖 GUI / 网络实现细节）。

单线程轮询：每 poll_seconds 拉一次 targets；对每个启用渠道的账号，
「无 token 或剩余 < sign_threshold(默认120s)」才签；签名串行；单号失败指数退避、
不阻塞其他号；新号自动纳入、删号自动停。

时钟可注入（clock），便于用确定性时间测试「仅需要才签 / 退避 / 到期」。
"""

from __future__ import annotations

import logging
import threading
import time
from dataclasses import dataclass, field
from typing import Any, Callable

from .api import Api, Target
from .signer import Signer

DEFAULT_POLL_SECONDS = 60
SIGN_THRESHOLD_SECONDS = 120

# 账号状态机的对外状态值（GUI 后续直接消费）。
STATUS_OK = "ok"
STATUS_EXPIRING = "expiring"  # 剩余 < 阈值，即将过期
STATUS_SESSION_DEAD = "session_dead"
STATUS_SIGNING = "signing"
STATUS_FAILED = "failed"


@dataclass
class AccountState:
    channel: str
    uid: str
    token_expires_at: int = 0
    status: str = STATUS_OK
    session_dead: bool = False
    backoff_until: float = 0.0
    backoff_level: int = 0
    last_error: str = ""
    last_sign_at: float = 0.0


class Engine:
    def __init__(
        self,
        api: Api,
        signer: Signer,
        enabled_channels: list[str],
        *,
        sign_threshold: int = SIGN_THRESHOLD_SECONDS,
        poll_seconds: int = DEFAULT_POLL_SECONDS,
        clock: Callable[[], float] = time.time,
        backoff_base: float = 5.0,
        backoff_max: float = 300.0,
    ):
        self.api = api
        self.signer = signer
        self.enabled_channels = list(enabled_channels)
        self.sign_threshold = sign_threshold
        self.poll_seconds = poll_seconds
        self.clock = clock
        self.backoff_base = backoff_base
        self.backoff_max = backoff_max
        self.state: dict[tuple[str, str], AccountState] = {}
        self.log = logging.getLogger("wwdevice.engine")

    # --- 判据（单一来源）---
    def needs_sign(self, expires_at: int, now: float) -> bool:
        """无 token(<=0) 或 剩余 < 阈值 ⇒ 需要签。"""
        return expires_at <= 0 or (expires_at - now) < self.sign_threshold

    def _set_status(self, st: AccountState, now: float) -> None:
        if st.session_dead:
            st.status = STATUS_SESSION_DEAD
            return
        if st.token_expires_at <= 0:
            st.status = STATUS_OK  # 待签（下一步会处理）
            return
        st.status = STATUS_EXPIRING if (st.token_expires_at - now) < self.sign_threshold else STATUS_OK

    def poll_once(self, now: float | None = None) -> list[dict[str, Any]]:
        """执行一轮：拉取 → 同步状态 → 串行签名+推送。返回每号的动作清单（供日志/测试）。"""
        now = self.clock() if now is None else now
        targets = self.api.get_targets()

        by_key: dict[tuple[str, str], Target] = {}
        for t in targets:
            if t.channel not in self.enabled_channels:
                continue
            key = (t.channel, t.uid)
            by_key[key] = t
            st = self.state.get(key)
            if st is None:
                st = AccountState(channel=t.channel, uid=t.uid)
                self.state[key] = st
            # 用服务端真值同步到期时刻（只取更大值，避免陈旧快照把本地新签的 token 拉低）。
            if t.token_expires_at > st.token_expires_at:
                st.token_expires_at = t.token_expires_at
            st.session_dead = t.session_dead

        # 删号自动停：不在本轮目标里的状态清掉。
        for key in list(self.state.keys()):
            if key not in by_key:
                del self.state[key]

        results: list[dict[str, Any]] = []
        for key in sorted(by_key):
            t = by_key[key]
            st = self.state[key]
            if st.backoff_until > now:
                results.append({"channel": t.channel, "uid": t.uid, "action": "backoff"})
                continue
            if not self.needs_sign(st.token_expires_at, now):
                self._set_status(st, now)
                results.append({"channel": t.channel, "uid": t.uid, "action": "skip"})
                continue

            # 串行签名（本循环单线程，天然串行）。
            st.status = STATUS_SIGNING
            try:
                res = self.signer.sign(t.profile, t.variant_dict())
                self.api.put_token(t.channel, t.uid, res.token, res.ttl)
            except Exception as e:  # noqa: BLE001 —— 单号失败不影响其他号
                st.backoff_level += 1
                delay = min(self.backoff_max, self.backoff_base * (2 ** (st.backoff_level - 1)))
                st.backoff_until = now + delay
                st.last_error = str(e)
                st.status = STATUS_FAILED
                self.log.warning("sign failed channel=%s uid=%s err=%s", t.channel, t.uid, e)
                results.append({"channel": t.channel, "uid": t.uid, "action": "failed", "error": str(e)})
                continue

            st.token_expires_at = int(now + res.ttl)
            st.backoff_until = 0.0
            st.backoff_level = 0
            st.last_error = ""
            st.last_sign_at = now
            self._set_status(st, now)
            results.append({"channel": t.channel, "uid": t.uid, "action": "signed"})

        return results

    # --- 后台单线程循环（GUI/服务入口用；测试直接调 poll_once）---
    def run_forever(self, stop_event: threading.Event) -> None:
        while not stop_event.is_set():
            try:
                self.poll_once()
            except Exception as e:  # noqa: BLE001 —— 整轮失败（如 ww 不可达）退避重连
                self.log.warning("poll failed: %s", e)
            stop_event.wait(self.poll_seconds)


class Runner:
    """把 Engine 跑在单个后台线程里（可选，供 GUI 调用）。"""

    def __init__(self, engine: Engine):
        self.engine = engine
        self._stop = threading.Event()
        self._thread: threading.Thread | None = None

    def start(self) -> None:
        self._thread = threading.Thread(target=self.engine.run_forever, args=(self._stop,), daemon=True)
        self._thread.start()

    def stop(self) -> None:
        self._stop.set()
        if self._thread is not None:
            self._thread.join(timeout=5)
