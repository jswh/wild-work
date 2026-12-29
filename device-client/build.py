#!/usr/bin/env python3
"""打包辅助（Windows）：校验打包配置 / 调用 PyInstaller one-folder 构建。

用法（在 device-client/ 目录）：

    python build.py --check                 # 只校验打包前置条件（不依赖 PyInstaller，可在任意 OS 跑）
    python build.py                         # 调用 PyInstaller 构建 dist/wildwork-device-client/
    python build.py --node-exe path\node.exe # 额外把 Windows node.exe 打进 vendor/
    python build.py --no-clean              # 保留 PyInstaller 缓存

设计：`--check` 是 CI/非 Windows 上可复跑的打包前置校验（入口、随包资产、模块可导入），
真正产出 one-folder 需在 **Windows x64** 上跑（PyInstaller 不支持交叉编译）。
"""

from __future__ import annotations

import argparse
import os
import sys
from pathlib import Path

BASE = Path(__file__).resolve().parent


def check() -> bool:
    """校验打包前置条件；返回 True=OK。不导入 PyInstaller，不写盘。"""
    ok = True
    entry = BASE / "run_client.py"
    assets = BASE / "wwdevice" / "assets" / "node_runner.cjs"
    spec = BASE / "client.spec"
    pkg = BASE / "wwdevice" / "__init__.py"

    for label, path in (
        ("入口脚本 run_client.py", entry),
        ("Node 驱动 wwdevice/assets/node_runner.cjs", assets),
        ("PyInstaller spec client.spec", spec),
        ("客户端包 wwdevice/__init__.py", pkg),
    ):
        exists = path.is_file()
        print(("  OK  " if exists else "  FAIL") + f" {label}: {path}")
        ok = ok and exists

    # spec 必须声明入口与随包资产（防止被打包配置漏掉）
    if spec.is_file():
        text = spec.read_text(encoding="utf-8")
        for needle in ("run_client.py", "node_runner.cjs", "COLLECT"):
            present = needle in text
            print(("  OK  " if present else "  FAIL") + f" spec 含 {needle}")
            ok = ok and present

    # 客户端包可导入（不拉 tkinter/网络；导入失败说明源码树不完整）
    try:
        sys.path.insert(0, str(BASE))
        import wwdevice  # noqa: F401
        import wwdevice.gui  # noqa: F401
        print("  OK  包可导入：wwdevice, wwdevice.gui")
    except Exception as exc:  # noqa: BLE001
        print(f"  FAIL 包导入失败：{exc}")
        ok = False

    node = os.environ.get("WW_NODE_EXE", "").strip() or str(BASE / "vendor" / "node.exe")
    print(f"  INFO node.exe：{node if Path(node).is_file() else '未提供（可选；可用 --node-exe 或 vendor/node.exe）'}")

    print("RESULT:", "OK" if ok else "FAIL")
    return ok


def build(node_exe: str | None, clean: bool) -> int:
    if sys.platform != "win32":
        print("注意：PyInstaller 不能交叉编译；one-folder 产物需在 Windows x64 上构建。", file=sys.stderr)
    if node_exe:
        os.environ["WW_NODE_EXE"] = str(Path(node_exe).resolve())
    try:
        import PyInstaller.__main__ as pyi
    except ImportError:
        print("缺少 PyInstaller：pip install pyinstaller", file=sys.stderr)
        return 1
    argv = [str(BASE / "client.spec"), "--noconfirm", "--distpath", str(BASE / "dist"),
            "--workpath", str(BASE / "build")]
    if clean:
        argv.append("--clean")
    os.chdir(BASE)
    pyi.run(argv)
    out = BASE / "dist" / "wildwork-device-client"
    print("构建完成：", out if out.exists() else "（未找到输出目录，请检查上面的 PyInstaller 日志）")
    return 0 if out.exists() else 1


def main(argv=None) -> int:
    p = argparse.ArgumentParser(description="workbuddy 设备指纹客户端打包辅助")
    p.add_argument("--check", action="store_true", help="只校验打包前置条件（不调用 PyInstaller）")
    p.add_argument("--node-exe", default=None, help="Windows 版 node.exe 路径（打入 vendor/，可选）")
    p.add_argument("--no-clean", action="store_true", help="保留 PyInstaller 缓存")
    a = p.parse_args(argv)
    if a.check:
        return 0 if check() else 1
    return build(a.node_exe, clean=not a.no_clean)


if __name__ == "__main__":
    raise SystemExit(main())
