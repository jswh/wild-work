"""真 Signer（T07）：调用官方 TuringShield SDK + Frida 替换设备画像缓冲，产出真 v3 token。

机制（对齐 manager 的 `turing_token.py` / `node_runner.cjs`）：
  1. 把 ww 下发的画像 finalize（排序紧凑 JSON，字段 18 补 47 宽）后 zlib 压缩；
  2. Node 子进程 `require(SDK).configure(channelId,product,version)` 后调用 `fetchDeviceToken()`；
  3. Frida hook `bcrypt!BCryptEncrypt`，在 SDK 加密前把「自采集的压缩画像」换成我们的压缩画像；
  4. SDK 完成 RSA/票据/AES 组装，返回 `v3:<ticket>#0#<base64(iv+ciphertext)>`。

**可测性**：真正的 node+frida+SDK 只在 Windows 真机跑（不进 CI）。此模块把易测的部分拆成
纯函数（变体映射 / finalize / 压缩 / frida 脚本 / SDK 定位 / token B 解密校验），并把
「跑一次子进程拿 token」抽成 `TokenRunner` 接口——单测注入假 runner 即可覆盖 sign() 的编排。
"""

from __future__ import annotations

import json
import logging
import os
import zlib
from dataclasses import dataclass
from pathlib import Path
from typing import Any, Protocol

from .signer import Signer, SignResult

# 实测建议 TTL（官方 device token 约 5–10 分钟）；ww 侧上限 3600，默认 600（D6）。
DEFAULT_TTL_SECONDS = 600

# 变体 → 编译期常量快照（S2：上游版本串无法自动探测，版本变化时改这里）。
VARIANTS: dict[str, dict[str, Any]] = {
    "domestic": {"channel_id": 109144, "product": "WorkBuddy", "version": "5.13.2"},
    "overseas": {"channel_id": 400111, "product": "WorkBuddy AI", "version": "5.12.5"},
}
CPU_BRAND_WIDTH = 47
_VARIANT_MARKER = "turing-sdk-variant.json"

_VARIANT_ALIASES = {
    "domestic": "domestic", "cn": "domestic", "workbuddy": "domestic", "国内": "domestic",
    "overseas": "overseas", "intl": "overseas", "international": "overseas",
    "workbuddyai": "overseas", "海外": "overseas",
}


class SignError(RuntimeError):
    """签名相关可行动错误（缺 SDK / 变体未知 / 替换未生效 / token 形态异常）。"""


@dataclass(frozen=True)
class VariantParams:
    variant: str      # domestic | overseas
    channel_id: int
    product: str
    version: str


def normalize_variant(name: str) -> str:
    key = str(name or "").strip().lower()
    if key in _VARIANT_ALIASES:
        return _VARIANT_ALIASES[key]
    raise SignError(f"未知设备变体 {name!r}（应为 domestic / overseas）")


def resolve_variant_params(variant: dict[str, Any]) -> VariantParams:
    """从 targets 下发的 variant_dict 解析参数；缺字段则回退变体默认常量。"""
    norm = normalize_variant(variant.get("variant", ""))
    base = VARIANTS[norm]
    channel_id = int(variant.get("channel_id") or base["channel_id"])
    product = str(variant.get("product") or base["product"])
    version = str(variant.get("version") or base["version"])
    return VariantParams(norm, channel_id, product, version)


def finalize_profile(profile: dict[str, Any]) -> str:
    """与 manager 同口径：排序紧凑 JSON，字段 18（CPU 品牌）右侧空格补到 47 宽。"""
    normalized = {str(k): str(v) for k, v in profile.items()}
    normalized["18"] = normalized.get("18", "").rstrip().ljust(CPU_BRAND_WIDTH)
    return json.dumps(normalized, ensure_ascii=False, separators=(",", ":"), sort_keys=True)


def compress_profile(profile: dict[str, Any]) -> bytes:
    return zlib.compress(finalize_profile(profile).encode("utf-8"), 6)


# ---------------------------------------------------------------- SDK 定位 ----

def _sdk_variant_of(sdk_dir: Path) -> str | None:
    marker = sdk_dir / _VARIANT_MARKER
    if not marker.is_file():
        return None
    try:
        obj = json.loads(marker.read_text(encoding="utf-8"))
    except Exception:  # noqa: BLE001
        return None
    raw = obj.get("variant") or obj.get("channel") or obj.get("product")
    if not raw:
        return None
    try:
        return normalize_variant(raw)
    except SignError:
        return None


def _sdk_has_dll(sdk_dir: Path) -> bool:
    return (sdk_dir / "build" / "Release" / "TuringShieldSDK.dll").is_file()


def _iter_sdk_dirs(root: Path):
    """在候选根下发现 SDK 目录：常见安装布局 + 任意带变体标记文件的目录（限深 4）。"""
    seen: set[Path] = set()
    out: list[Path] = []

    def add(p: Path) -> None:
        try:
            if p.is_dir() and p not in seen:
                seen.add(p)
                out.append(p)
        except OSError:
            pass

    add(root)
    for pat in ("turing-sdk", "*/turing-sdk", "*/native/turing-sdk",
                "*/resources/app.asar.unpacked/native/turing-sdk",
                "*/versions/*/resources/app.asar.unpacked/native/turing-sdk"):
        for p in root.glob(pat):
            add(p)
    for depth in range(1, 5):
        for marker in root.glob("/".join(["*"] * depth) + "/" + _VARIANT_MARKER):
            add(marker.parent)
    return out


def default_search_roots() -> list[str]:
    roots: list[str] = []
    env = os.environ.get("WW_TURING_SDK_ROOTS", "")
    if env:
        roots += [p for p in env.split(os.pathsep) if p]
    la = os.environ.get("LOCALAPPDATA")
    if la:
        roots += [os.path.join(la, "WorkBuddy"), os.path.join(la, "WorkbuddyAI"),
                  os.path.join(la, "Programs", "WorkBuddy")]
    pf = os.environ.get("ProgramFiles")
    if pf:
        roots += [os.path.join(pf, "WorkBuddy"), os.path.join(pf, "WorkbuddyAI")]
    roots += [r"D:\soft\WorkbuddyAI", r"D:\soft\WorkBuddy"]
    return [r for r in dict.fromkeys(roots) if r and os.path.isdir(r)]


def find_sdk_for_variant(variant: str, explicit: str | None = None,
                         search_roots: list[str] | None = None) -> Path:
    """按变体定位官方 turing-sdk 目录；显式路径优先，否则在候选根下探测变体标记文件。

    缺失/不匹配时抛 `SignError`（含已搜索路径与手配提示），供 GUI 显示可行动错误。
    """
    norm = normalize_variant(variant)
    if explicit:
        path = Path(explicit).expanduser()
        if not path.is_dir():
            raise SignError(f"SDK 目录不存在：{path}")
        if not _sdk_has_dll(path):
            raise SignError(f"SDK 目录缺少 build/Release/TuringShieldSDK.dll：{path}")
        found = _sdk_variant_of(path)
        if found is not None and found != norm:
            raise SignError(f"SDK 变体不匹配：目录标记为 {found}，但需要 {norm}（{path}）")
        return path

    roots = list(search_roots) if search_roots is not None else default_search_roots()
    searched: list[str] = []
    for root in roots:
        for cand in _iter_sdk_dirs(Path(root)):
            if not cand.is_dir() or not _sdk_has_dll(cand):
                continue
            searched.append(str(cand))
            if _sdk_variant_of(cand) == norm:
                return cand
    raise SignError(
        f"未找到 {norm} 变体的官方 Turing SDK。已搜索：{searched or '（无候选根）'}。"
        f"请安装官方客户端，或在设置里为该渠道手动指定 turing-sdk 目录"
        f"（含 build/Release/TuringShieldSDK.dll 与 {_VARIANT_MARKER}）。"
    )


# ------------------------------------------------------- Frida 脚本 / 校验 ----

def build_frida_script(compressed_hex: str) -> str:
    """Windows 原生后端脚本：hook bcrypt.dll 的 BCryptEncrypt / BCryptGenerateSymmetricKey。"""
    return r"""
var compHex = __COMP__;
var compLen = compHex.length / 2;
var patches = 0;
function moduleName(a){ try { var m=Process.findModuleByAddress(a); return m?m.name:''; } catch(e){ return ''; } }
function isTuring(a){ return /TuringShieldSDK/i.test(moduleName(a)); }
function hex(p,n){ try { if(!p||n<=0) return ''; return Array.from(new Uint8Array(p.readByteArray(n))).map(function(x){return x.toString(16).padStart(2,'0');}).join(''); } catch(e){ return ''; } }
function install(){
  try {
    var enc = Module.getExportByName('bcrypt.dll','BCryptEncrypt');
    var key = Module.getExportByName('bcrypt.dll','BCryptGenerateSymmetricKey');
    Interceptor.attach(enc, { onEnter: function(args){
      try {
        if(!isTuring(this.returnAddress)) return;
        var n = args[2].toInt32(); var flags = args[9].toInt32();
        if(flags !== 1 || n < 100 || n > 2000) return;
        var head = hex(args[1],2);
        if(head!=='789c' && head!=='78da' && head!=='7801') return;
        if(compLen > n){ send({event:'patchfail', error:'fake profile too large: '+compLen+' > '+n}); return; }
        var raw = new Uint8Array(compLen);
        for(var i=0;i<compLen;i++){ raw[i]=parseInt(compHex.substr(i*2,2),16); }
        args[1].writeByteArray(raw); args[2]=ptr(compLen); patches++;
        send({event:'patch', index:patches, original_len:n, new_len:compLen});
      } catch(e){ send({event:'patcherr', error:String(e)}); }
    }});
    Interceptor.attach(key, { onEnter: function(args){
      try { if(!isTuring(this.returnAddress)) return; var len=args[5].toInt32();
        if(len>=16 && len<=64){ send({event:'key', hex:hex(args[4],len)}); } } catch(e){}
    }});
    send({event:'hooks_ready'});
  } catch(e){ setTimeout(install, 50); }
}
setTimeout(install, 50);
""".replace("__COMP__", json.dumps(compressed_hex))


def decrypt_token_b(token: str, key: bytes) -> tuple[bool, str, str]:
    """用捕获的 AES 密钥解密 token B 段，返回 (ok, profile_text, error)。需 cryptography。"""
    try:
        import base64

        from cryptography.hazmat.primitives import padding
        from cryptography.hazmat.primitives.ciphers import Cipher, algorithms, modes
    except ImportError:
        return False, "", "local verify requires cryptography"
    try:
        if not token.startswith("v3:"):
            return False, "", "token does not start with v3:"
        parts = token[3:].split("#")
        if len(parts) != 3 or parts[1] != "0":
            return False, "", f"unexpected token parts: {len(parts)}"
        blob = base64.b64decode(parts[2])
        if len(blob) < 32:
            return False, "", "token B too short"
        iv, ciphertext = blob[:16], blob[16:]
        dec = Cipher(algorithms.AES(key), modes.CBC(iv)).decryptor()
        padded = dec.update(ciphertext) + dec.finalize()
        unp = padding.PKCS7(128).unpadder()
        data = unp.update(padded) + unp.finalize()
        return True, zlib.decompress(data).decode("utf-8"), ""
    except Exception as exc:  # noqa: BLE001
        return False, "", f"{type(exc).__name__}: {exc}"


def verify_profile(token: str, keys: list[bytes], fake_profile: str) -> tuple[bool, str]:
    errors: list[str] = []
    for key in keys:
        ok, text, err = decrypt_token_b(token, key)
        if ok and text == fake_profile:
            return True, ""
        errors.append(err or "decrypted profile does not match")
    return False, "; ".join(errors) or "no AES key captured"


# --------------------------------------------------------------- Runner ----

class TokenRunner(Protocol):
    def run(self, sdk_dir: Path, params: VariantParams, compressed_hex: str, timeout: float) -> str:
        ...


class SubprocessFridaRunner:
    """真机后端：spawn Windows node.exe 跑 node_runner.cjs，Frida 注入 + 读回 token。

    `frida` 只在真正运行时导入；缺依赖或非 Windows 时抛 SignError（CI 不会走到这里）。
    """

    def __init__(self, node_exe: str | None = None):
        self.node_exe = node_exe
        self.last_events: list[dict[str, Any]] = []
        self.last_keys: list[bytes] = []

    def run(self, sdk_dir: Path, params: VariantParams, compressed_hex: str, timeout: float) -> str:
        import shutil
        import tempfile

        try:
            import frida  # noqa: F401
        except ImportError as exc:
            raise SignError("真机签名需要 frida：python -m pip install frida") from exc
        node = self.node_exe or os.environ.get("NODE_EXE") or shutil.which("node")
        if not node:
            raise SignError("找不到 node，可通过 NODE_EXE 指定 node.exe")
        runner_js = Path(__file__).with_name("assets") / "node_runner.cjs"
        if not runner_js.is_file():
            raise SignError(f"缺少 node_runner.cjs 资源：{runner_js}")

        work = Path(tempfile.mkdtemp(prefix="wwsign-"))
        sdk_copy = work / "sdk"
        shutil.copytree(sdk_dir, sdk_copy)
        token_path = work / "token.txt"
        status_path = work / "status.json"
        env = dict(os.environ,
                   TURING_CHANNEL_ID=str(params.channel_id),
                   TURING_PRODUCT_NAME=params.product,
                   TURING_PRODUCT_VERSION=params.version)
        argv = [node, str(runner_js), str(sdk_copy), str(token_path),
                str(int(timeout * 1000)), str(status_path)]
        self.last_events = []
        self.last_keys = []

        def on_message(message, _data):
            if message.get("type") == "send":
                payload = message.get("payload") or {}
                self.last_events.append(payload)
                if payload.get("event") == "key" and payload.get("hex"):
                    self.last_keys.append(bytes.fromhex(payload["hex"]))

        device = frida.get_local_device()
        pid = device.spawn(argv, cwd=str(work), env=env)
        session = device.attach(pid)
        try:
            script = session.create_script(build_frida_script(compressed_hex))
            script.on("message", on_message)
            script.load()
            device.resume(pid)
            if not _wait_file(token_path, timeout + 12):
                raise SignError("生成超时：Node/Turing SDK 未在预期时间内写出 token")
        finally:
            try:
                session.detach()
            except Exception:  # noqa: BLE001
                pass
        if [e for e in self.last_events if e.get("event") == "patchfail"]:
            raise SignError("画像替换失败：合成画像压缩后大于 SDK 原缓冲区")
        if not [e for e in self.last_events if e.get("event") == "patch"]:
            raise SignError("画像替换未生效：没有捕获到目标 BCryptEncrypt 调用")
        return token_path.read_text(encoding="utf-8").strip()


def _wait_file(path: Path, timeout: float) -> bool:
    import time

    deadline = time.time() + timeout
    while time.time() < deadline:
        if path.is_file() and path.stat().st_size > 10:
            return True
        time.sleep(0.2)
    return False


class FridaSigner(Signer):
    def __init__(self, runner: TokenRunner | None = None, *, sdk_paths: dict[str, str] | None = None,
                 search_roots: list[str] | None = None, ttl_seconds: int = DEFAULT_TTL_SECONDS,
                 timeout: float = 20.0, verify: bool = False, logger: logging.Logger | None = None):
        self.runner = runner or SubprocessFridaRunner()
        self.sdk_paths = dict(sdk_paths or {})
        self.search_roots = search_roots
        self.ttl_seconds = int(ttl_seconds)
        self.timeout = timeout
        self.verify = verify
        self.log = logger or logging.getLogger("wwdevice.signer")

    def sign(self, profile: dict[str, str], variant: dict[str, Any]) -> SignResult:
        params = resolve_variant_params(variant)
        profile_text = finalize_profile(profile)
        compressed = zlib.compress(profile_text.encode("utf-8"), 6)
        sdk_dir = find_sdk_for_variant(
            params.variant, explicit=self.sdk_paths.get(params.variant), search_roots=self.search_roots,
        )
        token = self.runner.run(sdk_dir, params, compressed.hex(), self.timeout)
        token = (token or "").strip()
        if not token:
            raise SignError("SDK 未返回 token")
        if not token.startswith("v3:"):
            raise SignError(f"SDK 返回的 token 形态异常（非 v3:）：{token[:12]}")
        if self.verify:
            keys = getattr(self.runner, "last_keys", []) or []
            ok, err = verify_profile(token, keys, profile_text)
            if not ok:
                raise SignError(f"token 本地校验失败：{err}")
        # 只记前缀/长度，绝不回显整 token（D4）。
        self.log.info("signed device token: variant=%s len=%d prefix=%s profile_bytes=%d",
                      params.variant, len(token), token[:6], len(profile_text))
        return SignResult(token, self.ttl_seconds)
