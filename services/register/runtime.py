"""注册机共享运行时：config / stats / log / proxy / mail。

每个运行中的注册任务持有一个实例（不再用模块级全局），
多渠道并行时各自计数，由编排器汇总展示。
"""

from __future__ import annotations

import random
import threading
import time
from contextlib import contextmanager
from typing import Any, Callable, Iterator

from utils.timezone import TIME_FORMAT, beijing_now_str

LogSink = Callable[[str, str], None]  # (text, color)

# 线程绑定的当前 runtime；worker 入口 bind，内部 step/log 走 get_runtime()
_tls = threading.local()
# 进程级默认 runtime（import 期 / CLI / 未 bind 时的回落）
_default_runtime: "SharedRegisterRuntime | None" = None


def set_default_runtime(runtime: "SharedRegisterRuntime") -> None:
    """设置未 bind 时的默认 runtime（openai_register 导入期 / 编排器启动时）。"""
    global _default_runtime
    _default_runtime = runtime


def get_default_runtime() -> "SharedRegisterRuntime | None":
    return _default_runtime


def get_runtime() -> "SharedRegisterRuntime":
    """取当前线程绑定的 runtime；无则回落默认；再无则惰性建 chatgpt 默认实例。"""
    bound = getattr(_tls, "runtime", None)
    if bound is not None:
        return bound
    if _default_runtime is not None:
        return _default_runtime
    runtime = SharedRegisterRuntime("chatgpt")
    set_default_runtime(runtime)
    return runtime


@contextmanager
def bind_runtime(runtime: "SharedRegisterRuntime") -> Iterator["SharedRegisterRuntime"]:
    """在当前线程绑定 runtime，供内部 step/log/mail/proxy 透明取用。"""
    prev = getattr(_tls, "runtime", None)
    _tls.runtime = runtime
    try:
        yield runtime
    finally:
        _tls.runtime = prev


def _truthy(value: object, fallback: bool = False) -> bool:
    if isinstance(value, bool):
        return value
    text = str(value).strip().lower()
    if text in {"1", "true", "yes", "on"}:
        return True
    if text in {"0", "false", "no", "off"}:
        return False
    return fallback


class SharedRegisterRuntime:
    """一个注册任务的共享运行时：config / stats / log / proxy / mail。"""

    def __init__(self, channel_id: str, log_sink: LogSink | None = None) -> None:
        self.channel_id = str(channel_id or "chatgpt").strip().lower() or "chatgpt"
        self.log_sink = log_sink
        self.stats_lock = threading.Lock()
        self.stats: dict[str, Any] = {"done": 0, "success": 0, "fail": 0, "start_time": 0.0}
        self._print_lock = threading.Lock()
        # 运行参数（编排器启动前写入）；保持 dict 以便 .update 兼容旧路径
        self.config: dict[str, Any] = {
            "mail": {
                "request_timeout": 30,
                "wait_timeout": 30,
                "wait_interval": 2,
                "api_use_register_proxy": True,
                "providers": [],
            },
            "proxy": "",
            "proxy_pool": [],
            "total": 1,
            "threads": 1,
            "mail_purpose": "daily",
        }

    # ---- 属性便捷访问（与设计字段对齐）----

    @property
    def mail(self) -> dict[str, Any]:
        mail = self.config.get("mail")
        return mail if isinstance(mail, dict) else {}

    @mail.setter
    def mail(self, value: dict[str, Any]) -> None:
        self.config["mail"] = value if isinstance(value, dict) else {}

    @property
    def proxy(self) -> str:
        return str(self.config.get("proxy") or "").strip()

    @proxy.setter
    def proxy(self, value: str) -> None:
        self.config["proxy"] = str(value or "").strip()

    @property
    def proxy_pool(self) -> list[str]:
        raw = self.config.get("proxy_pool")
        if not isinstance(raw, list):
            return []
        return [str(item).strip() for item in raw if str(item or "").strip()]

    @proxy_pool.setter
    def proxy_pool(self, value: list[str]) -> None:
        if isinstance(value, list):
            self.config["proxy_pool"] = [str(item).strip() for item in value if str(item or "").strip()]
        else:
            self.config["proxy_pool"] = []

    @property
    def total(self) -> int:
        try:
            return max(1, int(self.config.get("total") or 1))
        except (TypeError, ValueError):
            return 1

    @total.setter
    def total(self, value: int) -> None:
        self.config["total"] = max(1, int(value or 1))

    @property
    def threads(self) -> int:
        try:
            return max(1, int(self.config.get("threads") or 1))
        except (TypeError, ValueError):
            return 1

    @threads.setter
    def threads(self, value: int) -> None:
        self.config["threads"] = max(1, int(value or 1))

    @property
    def mail_purpose(self) -> str:
        purpose = str(self.config.get("mail_purpose") or "daily").strip().lower()
        return purpose if purpose in {"daily", "schedule"} else "daily"

    @mail_purpose.setter
    def mail_purpose(self, value: str) -> None:
        purpose = str(value or "daily").strip().lower()
        self.config["mail_purpose"] = purpose if purpose in {"daily", "schedule"} else "daily"

    # ---- 运行参数写入 ----

    def apply_run_params(self, payload: dict[str, Any]) -> None:
        """编排器同步线程数/选源 purpose/邮箱/代理等到本 runtime（单份，不再双写模块）。"""
        if not isinstance(payload, dict):
            return
        for key in ("mail", "proxy", "proxy_pool", "total", "threads", "mail_purpose"):
            if key not in payload:
                continue
            if key == "mail":
                self.mail = payload["mail"] if isinstance(payload["mail"], dict) else {}
            elif key == "proxy":
                self.proxy = str(payload.get("proxy") or "")
            elif key == "proxy_pool":
                self.proxy_pool = payload["proxy_pool"] if isinstance(payload["proxy_pool"], list) else []
            elif key == "total":
                try:
                    self.total = int(payload.get("total") or 1)
                except (TypeError, ValueError):
                    pass
            elif key == "threads":
                try:
                    self.threads = int(payload.get("threads") or 1)
                except (TypeError, ValueError):
                    pass
            elif key == "mail_purpose":
                self.mail_purpose = str(payload.get("mail_purpose") or "daily")

    def reset_stats(self, *, start: bool = False) -> None:
        """重置计数；start=True 时写入 start_time（进入 batch 时）。"""
        with self.stats_lock:
            self.stats.update(
                {
                    "done": 0,
                    "success": 0,
                    "fail": 0,
                    "start_time": time.time() if start else 0.0,
                }
            )

    # ---- 日志（迁移自 openai_register.log/step）----

    def log(self, text: str, color: str = "") -> None:
        colors = {"red": "\033[31m", "green": "\033[32m", "yellow": "\033[33m"}
        if self.log_sink:
            try:
                self.log_sink(text, color)
            except Exception:
                pass
        with self._print_lock:
            prefix = colors.get(color, "")
            suffix = "\033[0m" if prefix else ""
            print(f"{prefix}{beijing_now_str(TIME_FORMAT)} {text}{suffix}")

    def step(self, index: int, text: str, color: str = "") -> None:
        self.log(f"[任务{index}] {text}", color)

    # ---- 代理（迁移自 _pick_register_proxy：按已绑定账号最少选）----

    def pick_proxy(self) -> str:
        candidates = list(self.proxy_pool)
        if not candidates:
            return self.proxy

        # 延迟导入，避免 runtime ↔ account_service 循环
        from services.account_service import account_service

        bound_count = dict.fromkeys(candidates, 0)
        for account in account_service.list_accounts():
            bound_proxy = str(account.get("proxy") or "").strip()
            if bound_proxy in bound_count:
                bound_count[bound_proxy] += 1
        min_count = min(bound_count.values())
        least_bound = [proxy for proxy, count in bound_count.items() if count == min_count]
        return random.choice(least_bound)

    # ---- 邮箱配置（迁移自 _mail_config）----

    def mail_config(self, register_proxy: str = "") -> dict[str, Any]:
        mail = self.mail
        use_register_proxy = _truthy(mail.get("api_use_register_proxy"), True)
        proxy = str(register_proxy or "").strip() if use_register_proxy else ""
        return {**mail, "api_use_register_proxy": use_register_proxy, "proxy": proxy}

    # ---- 统计（线程安全自增）----

    def bump_done(self, ok: bool) -> float | None:
        """done+1；成功时 success+1 并返回全局均耗（秒），失败时 fail+1 返回 None。"""
        with self.stats_lock:
            self.stats["done"] = int(self.stats.get("done") or 0) + 1
            if ok:
                self.stats["success"] = int(self.stats.get("success") or 0) + 1
                success = int(self.stats["success"])
                start_time = float(self.stats.get("start_time") or 0.0)
                if success > 0 and start_time > 0:
                    return (time.time() - start_time) / success
                return 0.0
            self.stats["fail"] = int(self.stats.get("fail") or 0) + 1
            return None
