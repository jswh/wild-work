"""Signer 接口 —— 客户端唯一的签名测试 seam。

真实现（T07）会跑官方 SDK + Frida 替换画像缓冲，产出真实 v3 token；
本包只依赖此接口，测试用 FakeSigner（固定 v3:stub），无需真 SDK。
"""

from __future__ import annotations

from abc import ABC, abstractmethod
from dataclasses import dataclass
from typing import Any, Callable


@dataclass(frozen=True)
class SignResult:
    token: str
    ttl: int  # 建议的 token 有效期（秒）


class Signer(ABC):
    @abstractmethod
    def sign(self, profile: dict[str, str], variant: dict[str, Any]) -> SignResult:
        """用设备画像 + 变体参数签出一枚 token（失败抛异常）。"""
        raise NotImplementedError


class FakeSigner(Signer):
    """测试用假签名器：固定令牌；可编程失败；自带并发检测。

    - fail_profiles: profile["1"](主机名) 命中即抛异常，用来模拟「某号签名失败」。
    - 若被并发重入（sign 尚未返回又被调用）⇒ concurrent=True 并抛错，用来证伪
      「并发签名」（调度器必须串行）。
    """

    def __init__(self, token: str = "v3:stub", ttl: int = 600):
        self.token = token
        self.ttl = ttl
        self.calls: list[tuple[dict[str, str], dict[str, Any]]] = []
        self.fail_profiles: set[str] = set()
        self.fail_hook: Callable[[dict[str, str], dict[str, Any]], None] | None = None
        self.concurrent = False
        self._active = False

    def sign(self, profile: dict[str, str], variant: dict[str, Any]) -> SignResult:
        if self._active:
            self.concurrent = True
            raise RuntimeError("concurrent sign detected (must be serial)")
        self._active = True
        try:
            self.calls.append((dict(profile), dict(variant)))
            if self.fail_hook is not None:
                self.fail_hook(profile, variant)
            if profile.get("1") in self.fail_profiles:
                raise RuntimeError("signer boom for " + str(profile.get("1")))
            return SignResult(self.token, self.ttl)
        finally:
            self._active = False
