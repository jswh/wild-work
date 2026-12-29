"""GUI 层回归：模块 import 安全（无 tkinter 也能导入）+ 离线演示（假 ww/假 Signer）。"""

import wwdevice.gui as gui
from wwdevice import demo


def test_gui_module_imports_without_display():
    # 关键：无 libtk/无 DISPLAY 时模块仍可导入（tkinter 被 try 包裹）。
    assert hasattr(gui, "run_gui") and hasattr(gui, "App")
    assert isinstance(gui._TK_OK, bool)


def test_demo_offline_runs_and_yields_states():
    engine, signer, transport = demo.build_demo_engine(clock=lambda: 1000.0)
    engine.poll_once(now=1000.0)
    # 无 token 与即将过期的两号被签，需重登号持有有效 token 仅跳过
    assert len(signer.calls) == 2
    from wwdevice.viewmodel import account_rows, summary

    rows = account_rows(engine.state.values(), now=1000.0)
    assert len(rows) == 3
    labels = {r["status"] for r in rows}
    assert "正常" in labels and "需重登" in labels  # 多状态齐备（离线演示可见）
    assert summary(engine.state.values())["需重登"] == 1


def test_run_gui_refuses_without_tk():
    # 无 tkinter 环境下 run_gui 应优雅拒绝（返回 1），不抛异常。
    if not gui._TK_OK:
        assert gui.run_gui(demo=True, with_tray=False) == 1


def test_locate_sdk_placeholder():
    assert gui.locate_sdk("workbuddy") == ""
