"""打包/分发回归（T08）：PyInstaller spec 配置、README 文档、入口与 --check 前置校验。

无需 Windows / PyInstaller / 真 SDK：仅校验可打包性与入口接线（headless 可跑）。
"""

import subprocess
import sys
from pathlib import Path

import pytest

BASE = Path(__file__).resolve().parents[1]


def _run(args):
    return subprocess.run([sys.executable, *args], cwd=BASE, capture_output=True, text=True)


def test_spec_declares_entry_assets_and_onefolder():
    spec = (BASE / "client.spec").read_text(encoding="utf-8")
    assert "run_client.py" in spec                      # 单一入口
    assert "node_runner.cjs" in spec                    # 随包 Node 驱动
    assert "COLLECT" in spec                            # one-folder
    assert "console=False" in spec                      # GUI 无控制台
    assert "wildwork-device-client" in spec             # 产物名


def test_readme_documents_deps_sdk_and_run():
    readme = (BASE / "README.md").read_text(encoding="utf-8")
    for kw in ("Python 3.10+", "Node", "TuringShield SDK", "SDK 定位", "%APPDATA%",
               "run_client.py", "--demo", "python build.py"):
        assert kw in readme, f"README 缺少：{kw}"


def test_requirements_lists_runtime_and_build_deps():
    req = (BASE / "requirements.txt").read_text(encoding="utf-8")
    for kw in ("frida", "cryptography", "pystray", "pyinstaller", "pytest"):
        assert kw in req


def test_build_check_passes():
    p = _run([str(BASE / "build.py"), "--check"])
    assert p.returncode == 0, p.stderr + p.stdout
    assert "RESULT: OK" in p.stdout
    assert "node_runner.cjs" in p.stdout


def test_entry_help_works():
    p = _run([str(BASE / "run_client.py"), "--help"])
    assert p.returncode == 0, p.stderr
    assert "--demo" in p.stdout and "--no-tray" in p.stdout


def test_entry_headless_graceful_without_tk():
    import wwdevice.gui as gui

    if gui._TK_OK:
        pytest.skip("本机有 tkinter，未触发无显示降级")
    p = _run([str(BASE / "run_client.py"), "--demo", "--no-tray"])
    assert p.returncode == 1
    assert "tkinter" in (p.stderr + p.stdout)
