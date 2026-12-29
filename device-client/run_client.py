#!/usr/bin/env python3
"""客户端入口（PyInstaller 打包入口 & 开发期直接运行都走这里）。

    python run_client.py            # 正常启动（需已配置网关/API Key）
    python run_client.py --demo     # 用内置假 ww + 假 Signer 离线演示
    python run_client.py --no-tray  # 不启用系统托盘

真正的 GUI 在 wwdevice.gui；本文件只做入口，便于打包时指定单一 script。
"""

from __future__ import annotations

import sys

from wwdevice.gui import main


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
