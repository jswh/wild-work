"""单实例守卫：同一时刻只允许一份 GUI 运行（Windows/跨平台通用）。

用原子创建锁文件实现（O_CREAT|O_EXCL）；正常退出时删除。进程崩溃残留的锁文件
可在 acquire 前由调用方按需清理（此处不做过期判断，保持简单可测）。
"""

from __future__ import annotations

import os


class SingleInstance:
    def __init__(self, path: str):
        self.path = path
        self._acquired = False

    def acquire(self) -> bool:
        """尝试获得单实例锁；已存在（另一实例在跑）返回 False。"""
        if self._acquired:
            return True
        os.makedirs(os.path.dirname(os.path.abspath(self.path)), exist_ok=True)
        try:
            fd = os.open(self.path, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
        except FileExistsError:
            return False
        try:
            os.write(fd, str(os.getpid()).encode("ascii", "ignore"))
        finally:
            os.close(fd)
        self._acquired = True
        return True

    def release(self) -> None:
        if self._acquired:
            try:
                os.remove(self.path)
            except OSError:
                pass
            self._acquired = False

    def __enter__(self) -> "SingleInstance":
        self.acquire()
        return self

    def __exit__(self, *exc: object) -> None:
        self.release()
