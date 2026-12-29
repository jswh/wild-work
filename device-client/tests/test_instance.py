import os

from wwdevice.instance import SingleInstance


def test_second_acquire_fails_then_release_allows(tmp_path):
    path = str(tmp_path / "gui.lock")
    a = SingleInstance(path)
    b = SingleInstance(path)
    assert a.acquire() is True
    assert os.path.exists(path)
    assert b.acquire() is False          # 第二个实例被拒
    a.release()
    assert not os.path.exists(path)
    assert b.acquire() is True           # 释放后可再获取
    b.release()


def test_acquire_is_idempotent(tmp_path):
    s = SingleInstance(str(tmp_path / "x.lock"))
    assert s.acquire() is True
    assert s.acquire() is True           # 同实例重复获取不报错
    s.release()
    s.release()                          # 重复释放安全
