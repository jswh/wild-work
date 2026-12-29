"""T10 验收工具回归：判据/连续发压/汇总（假 transport，无需真网关）。"""

import json

from tools import acceptance_chat as ac


class FakeT:
    def __init__(self, seq):
        self.seq = list(seq)
        self.calls = []

    def __call__(self, url, headers, data, timeout):
        self.calls.append((url, headers, data, timeout))
        return self.seq.pop(0)


def test_evaluate_success_and_failures():
    assert ac.evaluate(200, b'{"choices":[]}') == (True, [])
    ok, hits = ac.evaluate(401, b"")
    assert ok is False and hits == []          # 非 200 直接判失败（状态另记）
    ok, hits = ac.evaluate(401, b"unauthorized")
    assert ok is False and "unauthorized" in hits
    ok2, hits2 = ac.evaluate(200, b'{"error":"12153 re-login"}')
    assert ok2 is False and "12153" in hits2
    assert ac.evaluate(200, b"no_healthy_account") == (False, ["no_healthy_account"])


def test_run_all_ok_and_request_shape():
    t = FakeT([(200, b"{}")] * 3)
    results, passed = ac.run("http://ww:7863/", "KEY", "workbuddy/m1", count=3, transport=t)
    assert passed == 3 and len(results) == 3
    url, headers, data, _timeout = t.calls[0]
    assert url == "http://ww:7863/v1/chat/completions"          # 拼接不重复斜杠
    assert headers["Authorization"] == "Bearer KEY"
    body = json.loads(data.decode())
    assert body["model"] == "workbuddy/m1" and body["stream"] is False
    assert body["messages"][0]["role"] == "user"


def test_run_mixed_counts_failures():
    t = FakeT([
        (200, b"{}"),
        (401, b"unauthorized"),          # HTTP 401
        (200, b'{"code":"12153"}'),      # 200 但流内失败标记
        (200, b"{}"),
    ])
    results, passed = ac.run("http://ww", "k", "m", count=4, transport=t)
    assert passed == 2
    assert [r["ok"] for r in results] == [True, False, False, True]
    assert results[1]["status"] == 401
    assert "unauthorized" in results[1]["markers"]
    assert results[2]["markers"] == ["12153"]


def test_summarize():
    s = ac.summarize([{"ok": True}, {"ok": False}, {"ok": True}])
    assert s == {"total": 3, "passed": 2, "failed": 1}


def test_fail_markers_cover_key_codes():
    assert "12153" in ac.FAIL_MARKERS and "401" in ac.FAIL_MARKERS
    assert "no_healthy_account" in ac.FAIL_MARKERS
