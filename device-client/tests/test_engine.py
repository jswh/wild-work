import logging

from wwdevice.api import Api
from wwdevice.engine import Engine, STATUS_FAILED, STATUS_SESSION_DEAD
from wwdevice.signer import FakeSigner

from _support import FakeTransport, target_dict, put_bodies


class Clock:
    def __init__(self, t=1000.0):
        self.t = t

    def __call__(self):
        return self.t


def make_engine(targets, *, signer=None, channels=("workbuddy",), clock=None, threshold=120, api_key="k"):
    clock = clock or Clock()
    tr = FakeTransport(clock=clock)
    tr.targets = targets
    api = Api("http://ww", api_key, transport=tr)
    signer = signer or FakeSigner()
    eng = Engine(
        api, signer, list(channels),
        sign_threshold=threshold, clock=clock, backoff_base=10.0, backoff_max=100.0,
    )
    return eng, signer, tr, clock


def test_sign_only_when_needed():
    eng, signer, tr, _ = make_engine([
        target_dict("u1", token_expires_at=0),
        target_dict("u2", token_expires_at=1000 + 1000),
    ])
    res = eng.poll_once()
    acts = {r["uid"]: r["action"] for r in res}
    assert acts["u1"] == "signed"
    assert acts["u2"] == "skip"
    assert len(signer.calls) == 1
    bodies = put_bodies(tr)
    assert len(bodies) == 1
    assert bodies[0]["channel"] == "workbuddy" and bodies[0]["uid"] == "u1"
    assert bodies[0]["token"] == "v3:stub" and bodies[0]["ttl_seconds"] == 600


def test_expiring_boundary_within_threshold_signs():
    now = 1000
    # 100s(<120) 需签；200s(>120) 跳过。
    eng, signer, _, _ = make_engine([
        target_dict("u1", token_expires_at=now + 100),
        target_dict("u2", token_expires_at=now + 200),
    ])
    acts = {r["uid"]: r["action"] for r in eng.poll_once(now=now)}
    assert acts["u1"] == "signed"
    assert acts["u2"] == "skip"


def test_serial_no_concurrency():
    eng, signer, _, _ = make_engine([
        target_dict("u1"), target_dict("u2"), target_dict("u3"),
    ])
    res = eng.poll_once()
    assert [r["action"] for r in res] == ["signed", "signed", "signed"]
    assert signer.concurrent is False  # 从未并发重入
    assert len(signer.calls) == 3


def test_failure_backoff_does_not_block_others_and_recovers():
    signer = FakeSigner()
    signer.fail_profiles = {"PC-BAD"}
    eng, _, tr, _ = make_engine([
        target_dict("u1", host="PC-BAD"),
        target_dict("u2", host="PC-GOOD"),
    ], signer=signer)

    acts = {r["uid"]: r["action"] for r in eng.poll_once(now=1000)}
    assert acts["u1"] == "failed"
    assert acts["u2"] == "signed"  # 未被 u1 拖住
    st1 = eng.state[("workbuddy", "u1")]
    assert st1.status == STATUS_FAILED
    assert st1.backoff_until > 1000

    # 退避窗口内：u1 skip(backoff)，u2 已签（skip）
    acts2 = {r["uid"]: r["action"] for r in eng.poll_once(now=1001)}
    assert acts2["u1"] == "backoff"
    assert acts2["u2"] == "skip"

    # 退避结束 + 故障消除 ⇒ u1 重新签名成功
    signer.fail_profiles = set()
    acts3 = {r["uid"]: r["action"] for r in eng.poll_once(now=1011)}
    assert acts3["u1"] == "signed"
    assert signer.concurrent is False


def test_new_account_enters_and_removed_stops():
    eng, signer, tr, _ = make_engine([target_dict("u1")])
    eng.poll_once(now=1000)
    assert set(eng.state.keys()) == {("workbuddy", "u1")}

    tr.targets = [target_dict("u2")]  # u1 消失，u2 出现
    acts = {r["uid"]: r["action"] for r in eng.poll_once(now=1001)}
    assert set(eng.state.keys()) == {("workbuddy", "u2")}
    assert acts["u2"] == "signed"
    assert len(signer.calls) == 2  # u1 一次、u2 一次


def test_session_dead_account_still_supplies_token():
    eng, _, _, _ = make_engine([target_dict("u1", session_dead=True)])
    acts = {r["uid"]: r["action"] for r in eng.poll_once()}
    assert acts["u1"] == "signed"  # 仍供 token（重登后即可用）
    assert eng.state[("workbuddy", "u1")].status == STATUS_SESSION_DEAD


def test_api_key_never_logged(caplog):
    caplog.set_level(logging.WARNING)
    secret = "TOP-SECRET-API-KEY"
    signer = FakeSigner()
    signer.fail_profiles = {"PC-BAD"}
    eng, _, _, _ = make_engine([target_dict("u1", host="PC-BAD")], signer=signer, api_key=secret)
    eng.poll_once(now=1000)
    assert "sign failed" in caplog.text  # 确有条日志
    assert secret not in caplog.text  # 但绝不泄漏 api_key
