import re

from wwdevice.engine import (
    AccountState,
    STATUS_EXPIRING,
    STATUS_FAILED,
    STATUS_OK,
    STATUS_SESSION_DEAD,
    STATUS_SIGNING,
)
from wwdevice.viewmodel import (
    account_row,
    account_rows,
    can_operate,
    connection_status,
    format_last_sign,
    format_remaining,
    mask_key,
    settings_view,
    status_label,
    summary,
)
from wwdevice.config import Config


def test_status_label_all_states():
    assert status_label(STATUS_OK) == "正常"
    assert status_label(STATUS_EXPIRING) == "即将过期"
    assert status_label(STATUS_SESSION_DEAD) == "需重登"
    assert status_label(STATUS_SIGNING) == "签名中"
    assert status_label(STATUS_FAILED) == "签名失败"
    assert status_label("weird") == "weird"  # 未知原样透出


def test_format_remaining():
    now = 1000.0
    assert format_remaining(0, now) == "—"           # 无 token
    assert format_remaining(995, now) == "已过期"      # 已过期
    assert format_remaining(1090, now) == "01:30"     # 90s
    assert format_remaining(1125, now) == "02:05"     # 125s


def test_format_last_sign():
    assert format_last_sign(0) == "—"
    assert re.fullmatch(r"\d{2}:\d{2}:\d{2}", format_last_sign(1_700_000_000.0))


def test_account_row_fields():
    st = AccountState(
        channel="workbuddy", uid="u1", token_expires_at=1090, status=STATUS_EXPIRING,
        last_error="boom", last_sign_at=1_700_000_000.0,
    )
    row = account_row(st, now=1000.0)
    assert row["channel"] == "workbuddy" and row["uid"] == "u1"
    assert row["status"] == "即将过期" and row["status_raw"] == STATUS_EXPIRING
    assert row["remaining"] == "01:30"
    assert row["last_error"] == "boom"
    assert re.fullmatch(r"\d{2}:\d{2}:\d{2}", row["last_sign"])


def test_account_rows_sorted_and_empty():
    states = [
        AccountState(channel="workbuddyai", uid="b"),
        AccountState(channel="workbuddy", uid="a"),
        AccountState(channel="workbuddy", uid="z"),
    ]
    rows = account_rows(states, now=0)
    assert [r["uid"] for r in rows] == ["a", "z", "b"]  # 先按渠道再按 uid
    assert account_rows([], now=0) == []


def test_summary_counts():
    states = [
        AccountState(channel="workbuddy", uid="1", status=STATUS_OK),
        AccountState(channel="workbuddy", uid="2", status=STATUS_OK),
        AccountState(channel="workbuddy", uid="3", status=STATUS_FAILED),
        AccountState(channel="workbuddy", uid="4", status=STATUS_SESSION_DEAD),
    ]
    s = summary(states)
    assert s["正常"] == 2 and s["签名失败"] == 1 and s["需重登"] == 1
    assert s["即将过期"] == 0


def test_connection_and_can_operate():
    assert connection_status(False, False) == "未配置"
    assert connection_status(True, True) == "已连接"
    assert connection_status(True, False) == "离线"
    assert can_operate(True, True) is True
    assert can_operate(True, False) is False
    assert can_operate(False, True) is False


def test_mask_key():
    assert mask_key("") == ""
    assert mask_key("abc") == "****"                       # 短 key 全遮
    assert mask_key("abcdefgh") == "****"                   # 边界 8 全遮
    assert mask_key("abcdefghijklmnop") == "abcd****mnop"   # 长 key 露首尾各 4


def test_settings_view_masks_by_default_and_reveal():
    cfg = Config(ww_url="http://ww:7863", api_key="SECRET-API-KEY-1234",
                 channels=("workbuddy", "workbuddyai"), poll_seconds=60)
    masked = settings_view(cfg)
    assert masked["api_key"] == "SECR****1234"
    assert masked["api_key_masked"] is True
    assert masked["channels"] == ["workbuddy", "workbuddyai"]
    assert "SECRET-API-KEY-1234" not in str(masked)  # 默认视图不含明文
    revealed = settings_view(cfg, reveal_key=True)
    assert revealed["api_key"] == "SECRET-API-KEY-1234"
    assert revealed["api_key_masked"] is False
