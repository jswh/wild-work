import os
import stat

import pytest

from wwdevice.config import Config, default_config_path


def test_roundtrip(tmp_path):
    p = str(tmp_path / "config.json")
    cfg = Config(
        ww_url="http://h:1",
        api_key="secret-key",
        channels=["workbuddy"],
        poll_seconds=30,
        autostart=True,
        sdk_paths={"workbuddy": "C:/sdk"},
    )
    cfg.save(p)
    back = Config.load(p)
    assert back.ww_url == "http://h:1"
    assert back.api_key == "secret-key"
    assert back.channels == ["workbuddy"]
    assert back.poll_seconds == 30
    assert back.autostart is True
    assert back.sdk_paths == {"workbuddy": "C:/sdk"}


def test_load_or_default_missing(tmp_path):
    cfg = Config.load_or_default(str(tmp_path / "nope.json"))
    assert cfg.channels == ["workbuddy", "workbuddyai"]
    assert cfg.poll_seconds == 60
    assert cfg.autostart is False


def test_api_key_never_in_repr_or_redacted():
    cfg = Config(api_key="super-secret-token")
    assert "super-secret-token" not in repr(cfg)
    assert "super-secret-token" not in str(cfg)
    assert "***" in repr(cfg)
    # redacted() 供需要打印结构时使用，也必须脱敏
    assert cfg.redacted()["api_key"] == "***"


def test_normalized_dedups_and_fixes_poll(tmp_path):
    p = str(tmp_path / "c.json")
    cfg = Config(channels=["workbuddy", "workbuddy", "workbuddyai"], poll_seconds=0, ww_url="http://h/")
    cfg.save(p)
    back = Config.load(p)
    assert back.channels == ["workbuddy", "workbuddyai"]
    assert back.poll_seconds == 60
    assert back.ww_url == "http://h"


def test_save_restricts_perms(tmp_path):
    if os.name != "posix":
        pytest.skip("posix only")
    p = str(tmp_path / "c.json")
    Config(api_key="k").save(p)
    mode = stat.S_IMODE(os.stat(p).st_mode)
    assert mode == 0o600


def test_default_config_path_under_appdata(monkeypatch):
    monkeypatch.setenv("APPDATA", "/tmp/appdata-x")
    assert default_config_path().startswith("/tmp/appdata-x")
    assert default_config_path().endswith("wildwork-device-client/config.json")
