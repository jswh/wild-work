import base64
import json
import logging
import os
import zlib

import pytest

from wwdevice.frida_signer import (
    DEFAULT_TTL_SECONDS,
    FridaSigner,
    SignError,
    build_frida_script,
    decrypt_token_b,
    finalize_profile,
    find_sdk_for_variant,
    resolve_variant_params,
    verify_profile,
)

PROFILE = {"1": "PC-A1B2", "2": "9F3K", "18": "13th Gen Intel(R) Core(TM) i7-13700H",
           "23": "GPU-A:GPU-B"}


def _make_sdk(root, variant):
    d = root / ("sdk-" + variant)
    (d / "build" / "Release").mkdir(parents=True)
    (d / "build" / "Release" / "TuringShieldSDK.dll").write_bytes(b"MZ")
    (d / "turing-sdk-variant.json").write_text(json.dumps({"variant": variant}), "utf-8")
    return d


def test_variant_params_defaults_and_override():
    p = resolve_variant_params({"variant": "domestic"})
    assert (p.variant, p.channel_id, p.product) == ("domestic", 109144, "WorkBuddy")
    o = resolve_variant_params({"variant": "overseas"})
    assert (o.channel_id, o.product, o.version) == (400111, "WorkBuddy AI", "5.12.5")
    # 显式覆盖 targets 下发的值
    ov = resolve_variant_params({"variant": "overseas", "channel_id": 42, "product": "X", "version": "9"})
    assert (ov.channel_id, ov.product, ov.version) == (42, "X", "9")
    with pytest.raises(SignError):
        resolve_variant_params({"variant": "nope"})


def test_finalize_and_compress():
    text = finalize_profile(PROFILE)
    assert json.loads(text)["18"] == "13th Gen Intel(R) Core(TM) i7-13700H".ljust(47)
    assert text.index('"1"') < text.index('"18"')  # 键排序
    comp = zlib.compress(text.encode(), 6)
    assert zlib.decompress(comp).decode() == text
    assert comp[:1] == b"\x78"  # zlib 头


def test_find_sdk_auto_matches_variant(tmp_path):
    dom = _make_sdk(tmp_path, "domestic")
    _make_sdk(tmp_path, "overseas")
    got = find_sdk_for_variant("domestic", search_roots=[str(tmp_path)])
    assert got == dom


def test_find_sdk_explicit_ok_and_errors(tmp_path):
    dom = _make_sdk(tmp_path, "domestic")
    assert find_sdk_for_variant("domestic", explicit=str(dom)) == dom
    # 显式目录缺 DLL
    empty = tmp_path / "empty"
    empty.mkdir()
    with pytest.raises(SignError) as e:
        find_sdk_for_variant("domestic", explicit=str(empty))
    assert "TuringShieldSDK.dll" in str(e.value)
    # 变体不匹配
    ov = _make_sdk(tmp_path, "overseas")
    with pytest.raises(SignError) as e2:
        find_sdk_for_variant("domestic", explicit=str(ov))
    assert "变体不匹配" in str(e2.value)


def test_find_sdk_missing_is_actionable(tmp_path):
    _make_sdk(tmp_path, "overseas")  # 只有 overseas
    with pytest.raises(SignError) as e:
        find_sdk_for_variant("domestic", search_roots=[str(tmp_path)])
    msg = str(e.value)
    assert "未找到 domestic" in msg and "手动指定" in msg and "sdk-overseas" in msg


def test_build_frida_script_contains_hooks():
    js = build_frida_script("789cdeadbeef")
    assert "789cdeadbeef" in js
    for needle in ("BCryptEncrypt", "BCryptGenerateSymmetricKey", "TuringShieldSDK", "789c"):
        assert needle in js


class FakeRunner:
    def __init__(self, token="v3:ticket#0#QUJD", keys=None):
        self.token = token
        self.calls = []
        self.last_keys = keys or []

    def run(self, sdk_dir, params, compressed_hex, timeout):
        self.calls.append((sdk_dir, params, compressed_hex, timeout))
        return self.token


def test_frida_signer_orchestration(tmp_path):
    dom = _make_sdk(tmp_path, "domestic")
    runner = FakeRunner()
    signer = FridaSigner(runner, sdk_paths={"domestic": str(dom)})
    res = signer.sign(PROFILE, {"variant": "domestic"})
    assert res.token.startswith("v3:") and res.ttl == DEFAULT_TTL_SECONDS
    sdk_dir, params, comp_hex, _timeout = runner.calls[0]
    assert sdk_dir == dom and params.channel_id == 109144
    # 注入的压缩画像解压后必须等于 finalize_profile(PROFILE)（即「下发画像」而非 SDK 自采集）
    assert zlib.decompress(bytes.fromhex(comp_hex)).decode() == finalize_profile(PROFILE)


def test_frida_signer_rejects_non_v3(tmp_path):
    dom = _make_sdk(tmp_path, "domestic")
    signer = FridaSigner(FakeRunner(token="bad-token"), sdk_paths={"domestic": str(dom)})
    with pytest.raises(SignError):
        signer.sign(PROFILE, {"variant": "domestic"})


def test_frida_signer_propagates_runner_error(tmp_path):
    dom = _make_sdk(tmp_path, "domestic")

    class Boom(FakeRunner):
        def run(self, *a, **k):
            raise SignError("no frida")

    signer = FridaSigner(Boom(), sdk_paths={"domestic": str(dom)})
    with pytest.raises(SignError):
        signer.sign(PROFILE, {"variant": "domestic"})


def test_frida_signer_token_not_logged(tmp_path, caplog):
    caplog.set_level(logging.INFO, logger="wwdevice.signer")
    dom = _make_sdk(tmp_path, "domestic")
    token = "v3:SECRETTICKET#0#c2VjcmV0"
    signer = FridaSigner(FakeRunner(token=token), sdk_paths={"domestic": str(dom)})
    r = signer.sign(PROFILE, {"variant": "domestic"})
    assert r.token == token
    assert token not in caplog.text          # 绝不回显整 token
    assert "PC-A1B2" not in caplog.text      # 不回显画像
    assert "len=" in caplog.text and "prefix=v3:SE" in caplog.text


def _craft_token(profile_text, key):
    from cryptography.hazmat.primitives import padding
    from cryptography.hazmat.primitives.ciphers import Cipher, algorithms, modes

    data = zlib.compress(profile_text.encode("utf-8"), 6)
    pad = padding.PKCS7(128).padder()
    padded = pad.update(data) + pad.finalize()
    iv = os.urandom(16)
    enc = Cipher(algorithms.AES(key), modes.CBC(iv)).encryptor()
    ct = enc.update(padded) + enc.finalize()
    return "v3:ticket-xyz#0#" + base64.b64encode(iv + ct).decode()


def test_token_b_decrypt_and_verify_roundtrip():
    key = os.urandom(32)
    text = finalize_profile(PROFILE)
    token = _craft_token(text, key)
    ok, got, err = decrypt_token_b(token, key)
    assert ok and got == text, err
    assert verify_profile(token, [key], text) == (True, "")
    # 期望画像不符 → False
    assert verify_profile(token, [key], text + "x")[0] is False
    # 错误密钥 → False
    assert verify_profile(token, [os.urandom(32)], text)[0] is False
