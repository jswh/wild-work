import json
from urllib.parse import urlparse

import pytest

from wwdevice.api import Api, ApiError

from _support import FakeTransport, target_dict


def _api(transport):
    return Api("http://ww:7863/", "key-123", transport=transport)


def test_get_targets_auth_and_parse():
    tr = FakeTransport()
    tr.targets = [target_dict("u1", channel="workbuddy")]
    targets = _api(tr).get_targets()
    assert len(targets) == 1
    t = targets[0]
    assert t.channel == "workbuddy" and t.uid == "u1" and t.variant == "domestic"
    assert t.profile["1"] == "PC-AAAA"
    # 请求形状 + 鉴权
    req = tr.requests[-1]
    assert req["method"] == "GET"
    assert urlparse(req["url"]).path == "/api/device/targets"
    assert req["headers"]["Authorization"] == "Bearer key-123"


def test_get_targets_channel_filter():
    tr = FakeTransport()
    _api(tr).get_targets(channel="workbuddyai")
    assert "channel=workbuddyai" in tr.requests[-1]["url"]


def test_put_token_body_and_auth():
    tr = FakeTransport()
    _api(tr).put_token("workbuddy", "u1", "v3:abc", 600)
    req = tr.requests[-1]
    assert req["method"] == "PUT"
    assert urlparse(req["url"]).path == "/api/device/token"
    assert req["headers"]["Authorization"] == "Bearer key-123"
    body = json.loads(req["data"].decode())
    assert body == {"channel": "workbuddy", "uid": "u1", "token": "v3:abc", "ttl_seconds": 600}


def test_non_200_raises():
    tr = FakeTransport()
    tr.status_override = 400
    with pytest.raises(ApiError) as ei:
        _api(tr).put_token("workbuddy", "u1", "v3:abc", 600)
    assert ei.value.status == 400
