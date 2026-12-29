"""Windows GUI 薄壳（tkinter 主窗 + 可选 pystray 托盘）。

设计原则：**不含业务逻辑** —— 调度/签名/推送全在 engine/api 核心层；本模块只把
核心状态经 viewmodel 渲染成控件、把用户操作转成核心调用。这样无显示环境下也能对
展示逻辑做单测（见 tests/test_viewmodel.py）。

tkinter / pystray 均用 try 导入：缺库（如无桌面 Linux）时模块仍可 import，
仅 run_gui() 拒绝启动 —— 便于在 CI/服务器上做导入与逻辑测试。
"""

from __future__ import annotations

import argparse
import logging
import os
import queue
import sys
import threading
import time

from .api import Api
from .config import Config, default_config_path
from .engine import Engine
from .instance import SingleInstance
from .signer import FakeSigner, Signer
from .viewmodel import account_rows, can_operate, connection_status, settings_view, summary

try:  # 延迟/容错导入：无 libtk 时不拖垮模块导入
    import tkinter as tk
    from tkinter import filedialog, messagebox, ttk

    _TK_OK = True
except Exception:  # noqa: BLE001
    tk = ttk = messagebox = filedialog = None  # type: ignore[assignment]
    _TK_OK = False

try:
    import pystray
    from PIL import Image

    _TRAY_OK = True
except Exception:  # noqa: BLE001
    pystray = Image = None  # type: ignore[assignment]
    _TRAY_OK = False

_LOG = logging.getLogger("wwdevice.gui")

CHANNEL_NAMES = {"workbuddy": "WorkBuddy(CN)", "workbuddyai": "WorkBuddyAI(Intl)"}


def locate_sdk(channel: str) -> str:
    """自动定位 SDK 路径（占位：真机定位逻辑在 T07 真 Signer 里实现）。"""
    return ""


def build_engine(cfg: Config, demo: bool, signer: Signer | None = None) -> Engine:
    if demo:
        from .demo import build_demo_engine

        engine, _, _ = build_demo_engine(channels=tuple(cfg.channels))
        return engine
    api = Api(cfg.ww_url, cfg.api_key)
    if signer is None:
        _LOG.warning("未提供真 Signer，暂用假 Signer（真机签名在 T07）")
        signer = FakeSigner()
    return Engine(api, signer, list(cfg.channels), poll_seconds=cfg.poll_seconds)


class App:
    def __init__(self, root, engine: Engine, cfg: Config, cfg_path: str, demo: bool):
        self.root = root
        self.engine = engine
        self.cfg = cfg
        self.cfg_path = cfg_path
        self.demo = demo
        self.last_poll_ok = demo  # 演示模式下视为已连接
        self.log_queue: "queue.Queue[str]" = queue.Queue()
        self._logging_handler = None
        self._build_ui()
        self._setup_logging()
        self.refresh_rows()
        self.root.after(800, self._tick)

    # ---- UI 构建 ----
    def _build_ui(self) -> None:
        self.root.title("WildWork 设备签名控制台")
        self.root.geometry("880x560")
        top = ttk.Frame(self.root, padding=8)
        top.pack(fill="x")
        self.btn_refresh = ttk.Button(top, text="刷新", command=self.on_refresh)
        self.btn_refresh.pack(side="left")
        self.btn_sign_all = ttk.Button(top, text="全部重签", command=self.on_sign_all)
        self.btn_sign_all.pack(side="left", padx=6)
        ttk.Button(top, text="设置", command=self.open_settings).pack(side="left")
        ttk.Button(top, text="日志", command=self.open_logs).pack(side="left", padx=6)
        self.lbl_conn = ttk.Label(top, text="—")
        self.lbl_conn.pack(side="right")
        self.lbl_summary = ttk.Label(self.root, padding=(8, 0))
        self.lbl_summary.pack(fill="x")

        cols = ("channel", "uid", "status", "remaining", "last_sign", "note")
        self.tree = ttk.Treeview(self.root, columns=cols, show="headings", height=14)
        for c, t, w in [
            ("channel", "渠道", 130), ("uid", "账号", 150), ("status", "状态", 90),
            ("remaining", "令牌剩余", 100), ("last_sign", "上次签名", 100), ("note", "备注", 260),
        ]:
            self.tree.heading(c, text=t)
            self.tree.column(c, width=w, anchor="w")
        self.tree.pack(fill="both", expand=True, padx=8, pady=6)
        self.tree.bind("<Double-1>", self.on_row_sign)

    def _setup_logging(self) -> None:
        self._logging_handler = _QueueHandler(self.log_queue)
        self._logging_handler.setFormatter(logging.Formatter("%(asctime)s %(levelname)s %(message)s"))
        lg = logging.getLogger("wwdevice")
        lg.addHandler(self._logging_handler)
        lg.setLevel(logging.INFO)

    # ---- 渲染 ----
    def refresh_rows(self, now: float | None = None) -> None:
        now = time.time() if now is None else now
        rows = account_rows(self.engine.state.values(), now)
        self.tree.delete(*self.tree.get_children())
        for r in rows:
            self.tree.insert("", "end", values=(
                CHANNEL_NAMES.get(r["channel"], r["channel"]), r["uid"], r["status"],
                r["remaining"], r["last_sign"], r["last_error"],
            ), tags=(r["uid"],))
        self.lbl_summary.config(text=" · ".join(f"{k}:{v}" for k, v in summary(self.engine.state.values()).items() if v))
        self.lbl_conn.config(text=connection_status(bool(self.cfg.api_key) or self.demo, self.last_poll_ok))
        self._update_buttons()

    def _update_buttons(self) -> None:
        state = "normal" if can_operate(bool(self.cfg.api_key) or self.demo, self.last_poll_ok) else "disabled"
        self.btn_refresh.config(state=state)
        self.btn_sign_all.config(state=state)

    # ---- 行为 ----
    def _poll(self) -> None:
        try:
            self.engine.poll_once()
            self.last_poll_ok = True
        except Exception as e:  # noqa: BLE001
            self.last_poll_ok = False
            _LOG.warning("poll failed: %s", e)
        self.root.after(0, self.refresh_rows)

    def on_refresh(self) -> None:
        threading.Thread(target=self._poll, daemon=True).start()

    def on_sign_all(self) -> None:
        for st in self.engine.state.values():
            st.token_expires_at = 0
            st.backoff_until = 0.0
        self.on_refresh()

    def on_row_sign(self, _event) -> None:
        sel = self.tree.selection()
        if not sel:
            return
        uid = self.tree.item(sel[0], "tags")[0]
        for key, st in self.engine.state.items():
            if st.uid == uid:
                st.token_expires_at = 0
                st.backoff_until = 0.0
        self.on_refresh()

    def _tick(self) -> None:
        if can_operate(bool(self.cfg.api_key) or self.demo, self.last_poll_ok):
            self.on_refresh()
        self.root.after(max(1, self.cfg.poll_seconds) * 1000, self._tick)

    # ---- 设置/日志 ----
    def open_settings(self) -> None:
        SettingsDialog(self.root, self.cfg, self.cfg_path, on_saved=self._on_settings_saved)

    def _on_settings_saved(self, cfg: Config) -> None:
        self.cfg = cfg
        self.engine.enabled_channels = list(cfg.channels)
        self.engine.poll_seconds = cfg.poll_seconds
        self.refresh_rows()

    def open_logs(self) -> None:
        win = tk.Toplevel(self.root)
        win.title("活动日志")
        win.geometry("720x400")
        text = tk.Text(win)
        text.pack(fill="both", expand=True)
        while not self.log_queue.empty():
            text.insert("end", self.log_queue.get() + "\n")
        text.see("end")

    def _setup_tray(self) -> None:
        if not _TRAY_OK:
            return
        image = Image.new("RGB", (64, 64), (37, 99, 235))
        menu = pystray.Menu(
            pystray.MenuItem("打开主界面", lambda *_: self.root.after(0, self.root.deiconify)),
            pystray.MenuItem("最小化", lambda *_: self.root.after(0, self.root.iconify)),
            pystray.MenuItem("退出", lambda *_: self.root.after(0, self.root.destroy)),
        )
        self.tray = pystray.Icon("wildwork-device", image, "WildWork 设备签名", menu)
        threading.Thread(target=self.tray.run, daemon=True).start()


class SettingsDialog:
    def __init__(self, root, cfg: Config, cfg_path: str, on_saved):
        self.cfg = cfg
        self.cfg_path = cfg_path
        self.on_saved = on_saved
        self.reveal = False
        self.win = tk.Toplevel(root)
        self.win.title("设置")
        self.win.geometry("520x460")
        self._build()
        self._load(settings_view(cfg))

    def _build(self) -> None:
        frm = ttk.Frame(self.win, padding=12)
        frm.pack(fill="both", expand=True)
        self.vars: dict[str, object] = {}
        self.vars["ww_url"] = tk.StringVar()
        self.vars["poll_seconds"] = tk.StringVar()
        self.vars["autostart"] = tk.BooleanVar()
        self._row(frm, "网关地址", tk.Entry(frm, textvariable=self.vars["ww_url"]))
        # API Key：眼睛 + 复制
        keyrow = ttk.Frame(frm)
        self.key_entry = tk.Entry(keyrow, textvariable=tk.StringVar(), show="*")
        self.key_entry.pack(side="left", fill="x", expand=True)
        self.eye = tk.BooleanVar(value=False)
        ttk.Checkbutton(keyrow, text="👁", variable=self.eye, command=self._toggle_key).pack(side="left")
        ttk.Button(keyrow, text="复制", command=self._copy_key).pack(side="left")
        self._row(frm, "API Key", keyrow)
        self._row(frm, "轮询间隔(秒)", tk.Entry(frm, textvariable=self.vars["poll_seconds"]))
        ttk.Checkbutton(frm, text="开机自启", variable=self.vars["autostart"]).pack(anchor="w", pady=4)
        # 渠道勾选
        chrow = ttk.Frame(frm)
        self.channel_vars = {}
        for ch in ("workbuddy", "workbuddyai"):
            v = tk.BooleanVar()
            self.channel_vars[ch] = v
            ttk.Checkbutton(chrow, text=CHANNEL_NAMES[ch], variable=v).pack(side="left")
        self._row(frm, "启用渠道", chrow)
        # 每渠道 SDK 路径
        self.sdk_vars = {}
        for ch in ("workbuddy", "workbuddyai"):
            row = ttk.Frame(frm)
            v = tk.StringVar()
            self.sdk_vars[ch] = v
            tk.Entry(row, textvariable=v).pack(side="left", fill="x", expand=True)
            ttk.Button(row, text="自动定位", command=lambda c=ch: self.sdk_vars[c].set(locate_sdk(c))).pack(side="left")
            self._row(frm, "SDK:" + ch, row)
        ttk.Button(frm, text="保存", command=self._save).pack(anchor="e", pady=8)

    def _row(self, parent, label, widget) -> None:
        r = ttk.Frame(parent)
        r.pack(fill="x", pady=3)
        ttk.Label(r, text=label, width=14).pack(side="left")
        widget.pack(side="left", fill="x", expand=True)

    def _load(self, view) -> None:
        self.vars["ww_url"].set(view["ww_url"])
        self.vars["poll_seconds"].set(str(view["poll_seconds"]))
        self.vars["autostart"].set(bool(view["autostart"]))
        self._plain_key = self.cfg.api_key
        self.key_entry.delete(0, "end")
        self.key_entry.insert(0, view["api_key"])  # 默认脱敏
        for ch, v in self.channel_vars.items():
            v.set(ch in view["channels"])
        for ch, v in self.sdk_vars.items():
            v.set(view["sdk_paths"].get(ch, ""))

    def _toggle_key(self) -> None:
        self.reveal = bool(self.eye.get())
        self.key_entry.config(show="" if self.reveal else "*")
        cur = self.key_entry.get()
        # 隐藏态显示脱敏串；展开态给明文（只活在本次交互）。
        from .viewmodel import mask_key

        self.key_entry.delete(0, "end")
        if self.reveal:
            self.key_entry.insert(0, self._plain_key)
        else:
            self.key_entry.insert(0, mask_key(self._plain_key))

    def _copy_key(self) -> None:
        self.win.clipboard_clear()
        self.win.clipboard_append(self._plain_key)  # 复制真值到剪贴板（不写日志）

    def _save(self) -> None:
        from .viewmodel import mask_key

        entered = self.key_entry.get()
        # 用户没改（仍是脱敏串）则保留原 key；否则用新输入。
        apikey = self._plain_key if entered == mask_key(self._plain_key) else entered
        self.cfg.ww_url = self.vars["ww_url"].get().strip()
        self.cfg.api_key = apikey
        self.cfg.poll_seconds = _to_int(self.vars["poll_seconds"].get(), self.cfg.poll_seconds)
        self.cfg.autostart = bool(self.vars["autostart"].get())
        self.cfg.channels = [ch for ch, v in self.channel_vars.items() if v.get()] or list(self.cfg.channels)
        self.cfg.sdk_paths = {ch: v.get() for ch, v in self.sdk_vars.items() if v.get()}
        self.cfg.save(self.cfg_path)
        self.on_saved(self.cfg)
        self.win.destroy()


class _QueueHandler(logging.Handler):
    def __init__(self, q: "queue.Queue[str]"):
        super().__init__()
        self.q = q

    def emit(self, record: logging.LogRecord) -> None:
        try:
            self.q.put(self.format(record))
        except Exception:  # noqa: BLE001
            pass


def _to_int(s, default: int) -> int:
    try:
        v = int(s)
        return v if v > 0 else default
    except (TypeError, ValueError):
        return default


def run_gui(config_path: str | None = None, demo: bool = False, with_tray: bool = True) -> int:
    if not _TK_OK:
        print("tkinter 不可用（本机缺少 Tk 运行库/桌面环境），无法启动 GUI。", file=sys.stderr)
        return 1
    cfg_path = config_path or default_config_path()
    cfg = Config.load_or_default(cfg_path)
    lock = SingleInstance(os.path.join(os.path.dirname(os.path.abspath(cfg_path)), "gui.lock"))
    if not lock.acquire():
        print("已有 WildWork 设备签名客户端在运行（单实例）。", file=sys.stderr)
        return 0
    try:
        engine = build_engine(cfg, demo)
        root = tk.Tk()
        app = App(root, engine, cfg, cfg_path, demo)
        if with_tray:
            app._setup_tray()
        root.mainloop()
    finally:
        lock.release()
    return 0


def main(argv=None) -> int:
    p = argparse.ArgumentParser(description="WildWork 设备签名客户端（GUI）")
    p.add_argument("--demo", action="store_true", help="用内置假 ww + 假 Signer 离线演示")
    p.add_argument("--config", default=None, help="配置文件路径")
    p.add_argument("--no-tray", action="store_true", help="不启用系统托盘")
    a = p.parse_args(argv)
    return run_gui(a.config, a.demo, with_tray=not a.no_tray)


if __name__ == "__main__":
    sys.exit(main())
