"""wwdevice — WildWork 设备签名客户端核心（无 GUI、无真 SDK）。

这一层只负责「拉账号+画像 → 用 Signer 签 token → 回推 ww → 维护状态机」。
真 SDK 签名在 signer.Signer 接口后面（T07 提供真实现）；本包只依赖 Python 标准库，
测试用假 Signer stub 与假 HTTP transport，无需真上游、无需真 SDK。
"""

from .config import Config, default_config_path
from .api import Api, ApiError, Target
from .signer import Signer, SignResult, FakeSigner
from .engine import Engine, AccountState
from .frida_signer import FridaSigner, SignError

__all__ = [
    "Config",
    "default_config_path",
    "Api",
    "ApiError",
    "Target",
    "Signer",
    "SignResult",
    "FakeSigner",
    "Engine",
    "AccountState",
    "FridaSigner",
    "SignError",
]
