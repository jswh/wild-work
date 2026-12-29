# -*- mode: python ; coding: utf-8 -*-
"""PyInstaller one-folder 打包配置（Windows）。

在 device-client/ 目录执行：  python build.py            （见 build.py，会调用本 spec）
或直接：                      python -m PyInstaller client.spec --noconfirm --clean

- 单入口：run_client.py（→ wwdevice.gui.main）
- 随包数据：wwdevice/assets/node_runner.cjs（Node 侧签名驱动，T07）
- Node 运行时：若设置了 WW_NODE_EXE 或存在 vendor/node.exe，则一并打入 vendor/（不分发闭源官方 DLL）
- SDK（TuringShieldSDK.dll 等）**不打包**：运行时按变体从本机已装官方客户端定位，或设置里手配
"""

import os

block_cipher = None
_here = os.path.abspath(os.getcwd())

# 必带数据：Node 侧签名驱动脚本。
_datas = [
    (os.path.join("wwdevice", "assets", "node_runner.cjs"), os.path.join("wwdevice", "assets")),
]

# 可选：把 Windows 版 node.exe 一起打进 vendor/（不从网络下载，用户也可自备）。
_node = os.environ.get("WW_NODE_EXE", "").strip()
if not _node:
    _candidate = os.path.join("vendor", "node.exe")
    if os.path.isfile(_candidate):
        _node = _candidate
if _node and os.path.isfile(_node):
    _datas.append((_node, "vendor"))

# 动态/懒导入的第三方模块需显式声明，PyInstaller 静态分析看不到：
_hidden = [
    "wwdevice",
    "wwdevice.gui",
    "wwdevice.frida_signer",
    "wwdevice.demo",
    "wwdevice.viewmodel",
    "wwdevice.instance",
    "wwdevice.api",
    "wwdevice.config",
    "wwdevice.engine",
    "wwdevice.signer",
    "frida",          # 真机签名（T07）
    "cryptography",   # token B 本地校验（可选）
    "pystray",        # 托盘（可选）
    "PIL",            # pystray 依赖
]

a = Analysis(
    ["run_client.py"],
    pathex=[_here],
    binaries=[],
    datas=_datas,
    hiddenimports=_hidden,
    hookspath=[],
    runtime_hooks=[],
    excludes=["tkinter.test", "test"],
    cipher=block_cipher,
)
pyz = PYZ(a.pure, a.zipped_data, cipher=block_cipher)

exe = EXE(
    pyz,
    a.scripts,
    [],
    exclude_binaries=True,
    name="wildwork-device-client",
    debug=False,
    bootloader_ignore_signals=False,
    strip=False,
    upx=False,
    console=False,  # GUI 程序：不弹控制台窗口
)
coll = COLLECT(
    exe,
    a.binaries,
    a.zipfiles,
    a.datas,
    strip=False,
    upx=False,
    name="wildwork-device-client",  # 产出 dist/wildwork-device-client/ 目录（one-folder）
)
