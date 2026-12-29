#!/usr/bin/env python3
"""device-client 端到端套件（用户视角，纯标准库，可复跑）。

测什么：真实 `device-client/wwdevice` 客户端模块（Api 走真 HTTP、Engine 调度、Config
落盘、viewmodel 文案、instance 单实例）经真 TCP 打一台**按 §7.3/§7.4 契约实现**的 ww
设备端点服务（内置假 ww），覆盖 spec 用户故事 13–21。

为什么假 ww：客户端 E2E 的边界是「客户端 ↔ ww 契约」。真 ww 由 Go 整机层
（scripts/e2e/device-fingerprint.sh）在假上游前锁定；本层用 Python 标准库按同一契约
起一台可编程 ww（可注入断网/拒绝/需重登），以覆盖客户端的重试/退避/状态机，且**绝不打
真上游**（AGENTS §0.1）。

用法：
  python3 scripts/e2e/device-client-e2e.py                 # 全部故事
  python3 scripts/e2e/device-client-e2e.py --ww-url URL --api-key KEY
        # 契约联调模式：打一台真实 ww（验证客户端与 Go 端线协议互通），只跑契约子集
"""
from __future__ import annotations

import argparse
import json
import logging
import os
import stat
import sys
import tempfile
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlparse

REPO = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
sys.path.insert(0, os.path.join(REPO, "device-client"))

from wwdevice.api import Api, ApiError  # noqa: E402
from wwdevice.config import Config  # noqa: E402
from wwdevice.engine import (  # noqa: E402
    STATUS_EXPIRING,
    STATUS_FAILED,
    STATUS_OK,
    STATUS_SESSION_DEAD,
    Engine,
)
from wwdevice.instance import SingleInstance  # noqa: E402
from wwdevice.signer import FakeSigner, SignResult, Signer  # noqa: E402
from wwdevice import viewmodel  # noqa: E402

GREEN, RED, DIM, RESET = "\033[32m", "\033[31m", "\033[2m", "\033[0m"


class Clock:
    def __init__(self, t: float = 1_000_000.0):
        self.t = t

    def __call__(self) -> float:
        return self.t


def mk_target(channel: str, uid: str, host: str, *, token_expires_at: int = 0,
              session_dead: bool = False, reason: str = "") -> dict:
    intl = channel == "workbuddyai"
    return {
        "channel": channel,
        "uid": uid,
        "nickname": "nick-" + uid,
        "variant": "overseas" if intl else "domestic",
        "channel_id": 400111 if intl else 109144,
        "product": "WorkBuddy AI" if intl else "WorkBuddy",
        "version": "5.12.5" if intl else "5.13.2",
        "tmf_url": "https://www.turingfraud.net",
        "profile": {"1": host, "2": "ABCD", "18": "x" * 47},
        "token_expires_at": token_expires_at,
        "session_dead": session_dead,
        "session_dead_reason": reason,
    }


class FakeWw:
    """按 §7.3/§7.4 契约的假 ww（真 HTTP，Bearer 鉴权，D3 校验，可按需注入故障）。"""

    def __init__(self, accounts: list[dict], api_key: str = "KEY-123", clock: Clock | None = None):
        self.accounts = [dict(a) for a in accounts]
        self.api_key = api_key
        self.clock = clock or time.time
        self.lock = threading.Lock()
        self.requests: list[dict] = []
        self.force_status: int | None = None
        self.reject_put: int | None = None
        self._srv = ThreadingHTTPServer(("127.0.0.1", 0), self._handler())
        self._thr = threading.Thread(target=self._srv.serve_forever, daemon=True)
        self._thr.start()

    @property
    def url(self) -> str:
        return f"http://127.0.0.1:{self._srv.server_address[1]}"

    def close(self) -> None:
        self._srv.shutdown()
        self._srv.server_close()
        self._thr.join(timeout=2)

    def public_targets(self, channel: str | None = None) -> list[dict]:
        out = []
        for a in self.accounts:
            if channel and a["channel"] != channel:
                continue
            out.append({k: v for k, v in a.items() if k != "token"})
        return out

    def set_force_status(self, code: int | None) -> None:
        with self.lock:
            self.force_status = code

    def _handler(self):
        ww = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *args):  # noqa: D401 —— 静音访问日志
                return

            def _auth_ok(self) -> bool:
                return self.headers.get("Authorization") == "Bearer " + ww.api_key

            def _send(self, code: int, obj: dict) -> None:
                body = json.dumps(obj).encode("utf-8")
                self.send_response(code)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def _reject(self, code: int, msg: str) -> None:
                self._send(code, {"error": msg})

            def do_GET(self):  # noqa: N802
                with ww.lock:
                    ww.requests.append({"method": "GET", "path": self.path,
                                        "auth": self.headers.get("Authorization")})
                    forced = ww.force_status
                if forced is not None:
                    return self._reject(forced, "forced")
                if not self._auth_ok():
                    return self._reject(401, "unauthorized")
                parsed = urlparse(self.path)
                if parsed.path != "/api/device/targets":
                    return self._reject(404, "not found")
                ch = parse_qs(parsed.query).get("channel", [""])[0] or None
                with ww.lock:
                    targets = ww.public_targets(ch)
                return self._send(200, {"targets": targets})

            def do_PUT(self):  # noqa: N802
                n = int(self.headers.get("Content-Length", "0") or "0")
                raw = self.rfile.read(n) if n else b""
                with ww.lock:
                    ww.requests.append({"method": "PUT", "path": self.path,
                                        "auth": self.headers.get("Authorization"),
                                        "body": raw.decode("utf-8", "replace")})
                    forced = ww.force_status
                    reject = ww.reject_put
                if forced is not None:
                    return self._reject(forced, "forced")
                if not self._auth_ok():
                    return self._reject(401, "unauthorized")
                if urlparse(self.path).path != "/api/device/token":
                    return self._reject(404, "not found")
                if reject is not None:
                    return self._reject(reject, "rejected")
                try:
                    body = json.loads(raw or b"{}")
                except ValueError:
                    return self._reject(400, "bad json")
                channel = str(body.get("channel", ""))
                uid = str(body.get("uid", ""))
                token = str(body.get("token", ""))
                if channel not in ("workbuddy", "workbuddyai"):
                    return self._reject(400, "invalid channel")
                if not token or len(token) > 131072 or any(not (0x21 <= ord(c) <= 0x7E) for c in token):
                    return self._reject(400, "invalid token form")
                ttl = int(body.get("ttl_seconds") or 600)
                ttl = 3600 if ttl > 3600 else ttl
                with ww.lock:
                    acct = next((a for a in ww.accounts
                                 if a["channel"] == channel and a["uid"] == uid), None)
                    if acct is None:
                        return self._reject(400, "uid not found in channel")
                    exp = int(ww.clock()) + ttl
                    acct["token"] = token
                    acct["token_expires_at"] = exp
                return self._send(200, {"updated": 1, "ttl": ttl, "expires_at": exp})

        return Handler


class StubSigner(Signer):
    """假签名器（客户端唯一 seam）：可编程失败/ttl/耗时，并检测并发重入。"""

    def __init__(self, ttl_by_host: dict | None = None, default_ttl: int = 600,
                 fail_hosts: set | None = None, sleep: float = 0.0):
        self.ttl_by_host = ttl_by_host or {}
        self.default_ttl = default_ttl
        self.fail_hosts = fail_hosts or set()
        self.sleep = sleep
        self.calls: list[tuple[dict, dict]] = []
        self.active = 0
        self.max_active = 0
        self.concurrent = False

    def sign(self, profile, variant):
        self.active += 1
        self.max_active = max(self.max_active, self.active)
        if self.active > 1:
            self.concurrent = True
        try:
            if self.sleep:
                time.sleep(self.sleep)
            self.calls.append((dict(profile), dict(variant)))
            host = profile.get("1")
            if host in self.fail_hosts:
                raise RuntimeError("stub signer boom for " + str(host))
            return SignResult(f"v3:stub-{host}", self.ttl_by_host.get(host, self.default_ttl))
        finally:
            self.active -= 1


def make_engine(ww: FakeWw, signer: Signer, clock: Clock, *, channels=("workbuddy", "workbuddyai"),
                api_key: str = "KEY-123", threshold: int = 120) -> Engine:
    api = Api(ww.url, api_key)
    return Engine(api, signer, list(channels), sign_threshold=threshold, clock=clock,
                  backoff_base=10.0, backoff_max=100.0)


# ---------------------------------------------------------------------------
# 故事（每条 = 一个用户视角场景）
# ---------------------------------------------------------------------------

def run_stories() -> int:
    results: list[tuple[str, str, list, bool]] = []

    def story(sid, title, fn):
        checks: list[tuple[str, bool, str]] = []

        def check(label, cond, detail=""):
            checks.append((label, bool(cond), str(detail)))

        err = None
        try:
            fn(check)
        except Exception as e:  # noqa: BLE001
            err = e
        ok = err is None and all(c[1] for c in checks)
        results.append((sid, title, checks, ok))
        bad = [c for c in checks if not c[1]]
        tail = f"{len(checks) - len(bad)}/{len(checks)}"
        print(f"{GREEN + '✅' if ok else RED + '❌'} {sid}  {title}  {DIM}{tail}{RESET}")
        if err is not None:
            print(f"   {RED}✗ scenario threw: {err!r}{RESET}")
        for label, _, detail in bad:
            print(f"   {RED}✗ {label}{'  ← ' + detail if detail else ''}{RESET}")

    # ---- US-13 客户端能配置 ww 地址 + api_key 并连上 -------------------------
    def us13(check):
        clock = Clock()
        ww = FakeWw([mk_target("workbuddy", "cn-1", "PC-CN01"),
                     mk_target("workbuddyai", "ai-1", "PC-AI01")], api_key="K-13", clock=clock)
        try:
            with tempfile.TemporaryDirectory() as td:
                cfg_path = os.path.join(td, "config.json")
                cfg = Config(ww_url=ww.url, api_key="K-13", channels=["workbuddy", "workbuddyai"],
                             poll_seconds=30)
                cfg.save(cfg_path)
                back = Config.load(cfg_path)
                check("配置真落盘回读", back.ww_url == ww.url and back.api_key == "K-13"
                      and back.channels == ["workbuddy", "workbuddyai"] and back.poll_seconds == 30)
                api = Api(back.ww_url, back.api_key)
                targets = api.get_targets()
                check("真 HTTP 拉到 2 个账号", len(targets) == 2, f"got {len(targets)}")
                check("Bearer api_key 鉴权被服务端收到",
                      any(r.get("auth") == "Bearer K-13" for r in ww.requests))
                ai = next(t for t in targets if t.uid == "ai-1")
                check("变体/画像/昵称解析正确",
                      ai.variant == "overseas" and ai.channel_id == 400111
                      and ai.nickname == "nick-ai-1" and ai.profile.get("1") == "PC-AI01")
                check("连接状态：已连接", viewmodel.connection_status(True, True) == "已连接")
                check("未配置 → 操作禁用", viewmodel.can_operate(True, False) is False)
        finally:
            ww.close()

    story("US-13", "填 ww 地址 + api_key 即连通（配置落盘 + 真 HTTP + 鉴权）", us13)

    # ---- US-14 账号列表三态（正常 / 即将过期 / 需重登） ---------------------
    def us14(check):
        clock = Clock()
        ww = FakeWw([
            mk_target("workbuddy", "a-ok", "PC-OK"),
            mk_target("workbuddy", "b-exp", "PC-EXP"),
            mk_target("workbuddyai", "c-dead", "PC-DEAD", token_expires_at=int(clock()) + 600,
                      session_dead=True, reason="12153 需重登"),
        ], clock=clock)
        try:
            signer = StubSigner(ttl_by_host={"PC-OK": 600, "PC-EXP": 90})
            eng = make_engine(ww, signer, clock)
            eng.poll_once(now=clock())
            labels = {st.uid: st.status for st in eng.state.values()}
            check("正常账号 → 正常", labels.get("a-ok") == STATUS_OK, labels.get("a-ok"))
            check("剩余<120s → 即将过期", labels.get("b-exp") == STATUS_EXPIRING, labels.get("b-exp"))
            check("上游 12153 → 需重登", labels.get("c-dead") == STATUS_SESSION_DEAD, labels.get("c-dead"))
            rows = {r["uid"]: r for r in viewmodel.account_rows(eng.state.values(), now=clock())}
            check("中文标签映射齐全",
                  rows["a-ok"]["status"] == "正常" and rows["b-exp"]["status"] == "即将过期"
                  and rows["c-dead"]["status"] == "需重登")
            check("剩余时间格式化为 mm:ss", rows["a-ok"]["remaining"] != "—" and ":" in rows["a-ok"]["remaining"])
            s = viewmodel.summary(eng.state.values())
            check("汇总计数", s["正常"] == 1 and s["即将过期"] == 1 and s["需重登"] == 1, s)
            # 客户端也解析了 targets 的只读状态（US12 的客户端一半）
            t = Api(ww.url, "KEY-123").get_targets(channel="workbuddyai")[0]
            check("客户端解析 session_dead/reason/nickname",
                  t.session_dead and "12153" in t.session_dead_reason and t.nickname == "nick-c-dead")
        finally:
            ww.close()
        # session_dead 的号仍持续供 token（重登后即可用），但 GUI 状态维持「需重登」。
        clock2 = Clock()
        ww2 = FakeWw([mk_target("workbuddy", "d-dead", "PC-DEAD2", token_expires_at=0,
                                 session_dead=True, reason="12153")], clock=clock2)
        try:
            signer2 = StubSigner(default_ttl=600)
            eng2 = make_engine(ww2, signer2, clock2, channels=("workbuddy",))
            acts = eng2.poll_once(now=clock2())
            check("需重登号仍持续供 token", acts and acts[0]["action"] == "signed", acts)
            check("但状态仍标需重登",
                  eng2.state[("workbuddy", "d-dead")].status == STATUS_SESSION_DEAD)
        finally:
            ww2.close()

    story("US-14", "账号列表一眼看出状态：正常 / 即将过期 / 需重登", us14)

    # ---- US-15 自动按节奏只给「需要」的号换 token（+ 新号/删号跟随）---------
    def us15(check):
        clock = Clock()
        ww = FakeWw([
            mk_target("workbuddy", "a", "PC-A", token_expires_at=0),
            mk_target("workbuddy", "b", "PC-B", token_expires_at=int(clock()) + 1000),
        ], clock=clock)
        try:
            signer = StubSigner(default_ttl=600)
            eng = make_engine(ww, signer, clock, channels=("workbuddy",))
            acts = {r["uid"]: r["action"] for r in eng.poll_once(now=clock())}
            check("无 token 的号被签", acts["a"] == "signed", acts)
            check("有充足余量的号不签", acts["b"] == "skip", acts)
            check("签名次数=1", len(signer.calls) == 1, len(signer.calls))

            acts2 = {r["uid"]: r["action"] for r in eng.poll_once(now=clock())}
            check("下一轮不再重复签", len(signer.calls) == 1 and acts2["a"] == "skip", acts2)

            clock.t += 500  # a 剩余 100s < 120s 阈值
            acts3 = {r["uid"]: r["action"] for r in eng.poll_once(now=clock())}
            check("临近过期才重签", acts3["a"] == "signed" and len(signer.calls) == 2, acts3)

            # 新号纳入 / 删号自动停
            ww.accounts = [mk_target("workbuddy", "c", "PC-C", token_expires_at=0)]
            acts4 = {r["uid"]: r["action"] for r in eng.poll_once(now=clock())}
            check("新号自动纳入并签", acts4.get("c") == "signed", acts4)
            check("删号自动停并从状态移除",
                  set(eng.state.keys()) == {("workbuddy", "c")}, list(eng.state.keys()))
        finally:
            ww.close()

    story("US-15", "自动按节奏为需要的号换 token（仅需要才签 / 新号纳入 / 删号停）", us15)

    # ---- US-16 无真 SDK 也能被单测覆盖（假 Signer seam） --------------------
    def us16(check):
        check("FakeSigner 实现 Signer 接口", isinstance(FakeSigner(), Signer))
        check("StubSigner 实现 Signer 接口", isinstance(StubSigner(), Signer))
        clock = Clock()
        ww = FakeWw([mk_target("workbuddy", "a", "PC-A")], clock=clock)
        try:
            fs = FakeSigner(token="v3:fixes", ttl=600)
            eng = make_engine(ww, fs, clock)
            eng.poll_once(now=clock())
            check("引擎只依赖 Signer 接口（假签名器可用）",
                  len(fs.calls) == 1 and ww.accounts[0].get("token") == "v3:fixes",
                  ww.accounts[0].get("token"))
        finally:
            ww.close()

    story("US-16", "假 Signer seam：调度/推送可在无真 SDK 的 CI 里跑", us16)

    # ---- US-17 真 SDK seam 声明存在（真签 token 属 owner 真机验收）---------
    def us17(check):
        p = os.path.join(REPO, "device-client", "wwdevice", "frida_signer.py")
        check("真 Signer 模块存在", os.path.isfile(p), p)
        src = open(p, encoding="utf-8").read() if os.path.isfile(p) else ""
        check("声明 FridaSigner + 变体常量", "class FridaSigner" in src and "domestic" in src and "overseas" in src)
        check("依赖注入 TokenRunner（不把执行 SDK 耦合进调度）", "class TokenRunner" in src or "TokenRunner" in src)

    story("US-17", "真 SDK 接线存在（真签 token 属 owner 真机，不在本层执行）", us17)

    # ---- US-18 配置持久化 + api_key 受保护（不落日志/不明文展示）-----------
    def us18(check):
        with tempfile.TemporaryDirectory() as td:
            p = os.path.join(td, "config.json")
            secret = "SUPER-SECRET-API-KEY-9"
            cfg = Config(ww_url="http://ww:7863", api_key=secret, channels=["workbuddy"],
                         poll_seconds=45, autostart=False)
            cfg.save(p)
            back = Config.load(p)
            check("配置回读一致", back.ww_url == "http://ww:7863" and back.api_key == secret
                  and back.poll_seconds == 45 and back.channels == ["workbuddy"])
            if os.name == "posix":
                mode = stat.S_IMODE(os.stat(p).st_mode)
                check("配置文件权限仅属主可读写(0600)", mode == 0o600, oct(mode))
            check("repr/str 不含 api_key 明文", secret not in repr(cfg) and secret not in str(cfg))
            check("redacted() 脱敏 api_key", cfg.redacted()["api_key"] == "***")
            masked = viewmodel.settings_view(cfg)
            check("设置页默认脱敏", secret not in str(masked) and masked["api_key_masked"] is True)
            check("点眼睛才出明文", viewmodel.settings_view(cfg, reveal_key=True)["api_key"] == secret)

            # 跑一轮失败签名，抓日志确认 api_key 不落日志
            clock = Clock()
            ww = FakeWw([mk_target("workbuddy", "a", "PC-BAD")], api_key=secret, clock=clock)
            try:
                signer = StubSigner(fail_hosts={"PC-BAD"})
                eng = make_engine(ww, signer, clock, api_key=secret)
                records: list[str] = []

                class Cap(logging.Handler):
                    def emit(self, rec):  # noqa: D401
                        records.append(self.format(rec))

                lg = logging.getLogger("wwdevice.engine")
                h = Cap()
                lg.addHandler(h)
                lg.setLevel(logging.WARNING)
                try:
                    eng.poll_once(now=clock())
                finally:
                    lg.removeHandler(h)
                check("有失败日志（不是静默）", any("sign failed" in r for r in records), records)
                check("日志不含 api_key", all(secret not in r for r in records))
            finally:
                ww.close()

    story("US-18", "配置保存本机且 api_key 受保护（0600 / 不明文 / 不进日志）", us18)

    # ---- US-19 托盘/单实例/开机自启默认关 -----------------------------------
    def us19(check):
        cfg = Config()
        check("开机自启默认关", cfg.autostart is False)
        check("默认轮询 60s", cfg.poll_seconds == 60)
        with tempfile.TemporaryDirectory() as td:
            p = os.path.join(td, "c.json")
            Config(autostart=True).save(p)
            check("开机自启可开启并持久化", Config.load(p).autostart is True)
            lock = os.path.join(td, "gui.lock")
            s1, s2 = SingleInstance(lock), SingleInstance(lock)
            check("单实例守卫：第二个实例被拒后才可重入",
                  s1.acquire() is True and s2.acquire() is False)
            s1.release()
            check("释放后可再获取", s2.acquire() is True)
            s2.release()
        import wwdevice.gui as gui
        check("GUI 模块无显示环境也可导入", isinstance(gui._TK_OK, bool))
        if not gui._TK_OK:
            check("无 tkinter 时 GUI 优雅拒绝启动（不抛异常）",
                  gui.run_gui(demo=True, with_tray=False) == 1)

    story("US-19", "GUI 壳：开机自启默认关、单实例守卫、无显示环境安全导入", us19)

    # ---- US-20 ww 不可达 / 单号签名失败：可见错误 + 自动重试不阻塞 --------
    def us20(check):
        clock = Clock()
        # (a) 单号签名失败：标红 + 退避，不阻塞其它号，故障恢复后可再签
        ww = FakeWw([
            mk_target("workbuddy", "bad", "PC-BAD"),
            mk_target("workbuddy", "good", "PC-GOOD"),
        ], clock=clock)
        try:
            signer = StubSigner(fail_hosts={"PC-BAD"})
            eng = make_engine(ww, signer, clock, channels=("workbuddy",))
            acts = {r["uid"]: r["action"] for r in eng.poll_once(now=clock())}
            check("坏号失败可见(failed)", acts["bad"] == "failed", acts)
            check("好号不被坏号阻塞(signed)", acts["good"] == "signed", acts)
            st_bad = eng.state[("workbuddy", "bad")]
            check("坏号有可见错误与状态", st_bad.status == STATUS_FAILED and bool(st_bad.last_error))
            check("坏号进入退避", st_bad.backoff_until > clock())
            rows = {r["uid"]: r for r in viewmodel.account_rows(eng.state.values(), now=clock())}
            check("GUI 行显示签名失败+错误备注",
                  rows["bad"]["status"] == "签名失败" and rows["bad"]["last_error"] != "")

            acts2 = {r["uid"]: r["action"] for r in eng.poll_once(now=clock())}
            check("退避窗口内不重打坏号", acts2["bad"] == "backoff", acts2)
            signer.fail_hosts = set()
            clock.t += 11  # 越过 backoff_base=10
            acts3 = {r["uid"]: r["action"] for r in eng.poll_once(now=clock())}
            check("退避结束且故障消除后重签成功", acts3["bad"] == "signed", acts3)
        finally:
            ww.close()

        # (b) ww 不可达：不是静默失败；后台循环自动重试直至恢复
        clock2 = Clock()
        ww2 = FakeWw([mk_target("workbuddy", "a", "PC-A")], clock=clock2)
        try:
            ww2.set_force_status(500)
            signer2 = StubSigner()
            eng2 = make_engine(ww2, signer2, clock2, channels=("workbuddy",))
            raised = False
            try:
                eng2.poll_once(now=clock2())
            except ApiError:
                raised = True
            check("ww 故障时轮次显式报错（非静默）", raised)

            stop = threading.Event()
            eng2.poll_seconds = 0.05
            # run_forever 用真实时钟调 poll_once()；改用一个稳定的 future clock 让 token 生效。
            clock2.t = time.time()
            thr = threading.Thread(target=eng2.run_forever, args=(stop,), daemon=True)
            thr.start()
            time.sleep(0.12)  # 至少跑一轮失败（被捕获并记录）
            ww2.set_force_status(None)
            deadline = time.time() + 2.5
            while time.time() < deadline and not eng2.state:
                time.sleep(0.03)
            stop.set()
            thr.join(timeout=2)
            check("故障恢复后自动重试并签出 token", bool(eng2.state) and len(signer2.calls) >= 1,
                  f"state={list(eng2.state)} calls={len(signer2.calls)}")
        finally:
            ww2.close()

    story("US-20", "ww 不可达 / 签名失败：可见错误 + 自动重试，不静默不阻塞他号", us20)

    # ---- US-21 签名串行（不并发争抢 SDK）------------------------------------
    def us21(check):
        clock = Clock()
        ww = FakeWw([mk_target("workbuddy", f"u{i}", f"PC-{i}") for i in range(4)], clock=clock)
        try:
            signer = StubSigner(sleep=0.02)
            eng = make_engine(ww, signer, clock, channels=("workbuddy",))
            res = eng.poll_once(now=clock())
            check("4 个号都签出", all(r["action"] == "signed" for r in res),
                  [r["action"] for r in res])
            check("从未并发重入签名函数", signer.concurrent is False and signer.max_active == 1,
                  f"max_active={signer.max_active}")
        finally:
            ww.close()

    story("US-21", "签名串行进行（单后台线程、不并发争抢 SDK）", us21)

    # ---- US-07/08/12 客户端推 token 的线协议形状（客户端侧）-----------------
    def us22w(check):
        clock = Clock()
        ww = FakeWw([
            mk_target("workbuddy", "cn-1", "PC-CN"),
            mk_target("workbuddyai", "ai-1", "PC-AI"),
        ], clock=clock)
        try:
            signer = StubSigner(default_ttl=600)
            eng = make_engine(ww, signer, clock)
            eng.poll_once(now=clock())
            puts = [r for r in ww.requests if r["method"] == "PUT"]
            bodies = [json.loads(r["body"]) for r in puts]
            by_ch = {b["channel"]: b for b in bodies}
            check("两渠道各推一次（渠道化）", set(by_ch) == {"workbuddy", "workbuddyai"}, list(by_ch))
            check("推送体含 channel/uid/token/ttl_seconds",
                  all(set(b) == {"channel", "uid", "token", "ttl_seconds"} for b in bodies))
            check("推送 token 满足 D3 可见 ASCII 形态",
                  all(0x21 <= ord(c) <= 0x7E for b in bodies for c in b["token"]))
            # 服务端拒绝推送 → 该号失败退避（不是装作成功）
            ww.reject_put = 400
            ww.accounts.append(mk_target("workbuddy", "cn-2", "PC-CN2"))
            acts = {r["uid"]: r["action"] for r in eng.poll_once(now=clock())}
            check("推送被拒 → 该号失败可见", acts.get("cn-2") == "failed", acts)
        finally:
            ww.close()

    story("US-07/08", "客户端回推 token 的线协议形状与推送失败处置", us22w)

    for sid, title, checks, ok in results:
        bad = [c for c in checks if not c[1]]
        if not ok and bad:
            for label, _, detail in bad:
                print(f"   {DIM}↳ {sid}: {label} {detail}{RESET}")
    total_checks = sum(len(c) for _, _, c, _ in results)
    failed = sum(1 for _, _, _, ok in results if not ok)
    print(f"\n{'✅' if failed == 0 else '❌'} {len(results)} stories, {total_checks} assertions, "
          f"{failed} failed")
    return 0 if failed == 0 else 1


def run_external_contract(base_url: str, api_key: str) -> int:
    """契约联调模式：打一台真实 ww，验证客户端 ↔ Go 端线协议互通。"""
    checks: list[tuple[str, bool, str]] = []

    def check(label, cond, detail=""):
        checks.append((label, bool(cond), str(detail)))

    try:
        api = Api(base_url, api_key)
        targets = api.get_targets()
        check("真 ww targets 可解析", len(targets) >= 1, len(targets))
        check("profile 为键 1..23 的字符串表",
              bool(targets) and all(k in targets[0].profile for k in ("1", "16", "23")))
        signer = StubSigner(default_ttl=600)
        eng = Engine(api, signer, ["workbuddy", "workbuddyai"],
                     sign_threshold=10**9, clock=time.time, backoff_base=1.0, backoff_max=2.0)
        # sign_threshold 极大 ⇒ 本轮所有号都需要签，保证跨语言 PUT 至少落到真实 ww 一次。
        res = eng.poll_once()
        signed = [r for r in res if r["action"] == "signed"]
        check("客户端向真 ww 成功回推 token", len(signed) >= 1, res)
    except Exception as e:  # noqa: BLE001
        check("联调无异常", False, repr(e))
    ok = all(c[1] for c in checks)
    for label, good, detail in checks:
        print(f"{'  ✓' if good else '  ✗'} {label}{'  ← ' + str(detail) if not good and detail != '' else ''}")
    print(json.dumps({"ok": ok, "assertions": len(checks),
                      "failed": sum(1 for c in checks if not c[1])}))
    return 0 if ok else 1


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--ww-url", default="")
    ap.add_argument("--api-key", default="")
    args = ap.parse_args()
    if args.ww_url and args.api_key:
        return run_external_contract(args.ww_url, args.api_key)
    return run_stories()


if __name__ == "__main__":
    raise SystemExit(main())
