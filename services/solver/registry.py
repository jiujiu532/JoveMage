"""公共 Turnstile 求解入口：仅本地 solver、多 URL 竞速与 action 回退。

所有需要 Turnstile 的注册任务都把本次选中的注册代理显式传入
``solve_turnstile``。本地 solver 浏览器继承该代理，确保解题与后续注册请求
使用同一出口 IP。云端 ProxyLess 打码不具备这一保证，因此不在本模块提供。
"""

from __future__ import annotations

import threading
import time

from services.config import config
from services.solver.client import _RaceCancelled, solve_one
from services.solver.errors import TurnstileError, TurnstileTimeoutError, UnsolvableError

DEFAULT_SOLVER_URLS = ["http://127.0.0.1:5072"]

# ---- 本地 solver 健康追踪：连败 3 次冷却 2 分钟 ----
_MAX_FAIL_STREAK = 3
_COOLDOWN_SECONDS = 120.0
# 冷却中的节点延迟启动秒数（仍参与竞速）
_COOLDOWN_START_DELAY = 5.0
# 尝试之间的等待秒数
_ATTEMPT_SLEEP_SECONDS = 3.0

_health_lock = threading.Lock()
# url -> [连续失败次数, 冷却截止时间戳]
_solver_health: dict[str, list[float]] = {}


def _normalize_urls(value: object) -> list[str]:
    """solver_urls 归一化：支持 list 或逗号分隔字符串，去空白去尾斜杠。"""
    if value is None:
        return []
    if isinstance(value, str):
        raw: object = value.split(",")
    elif isinstance(value, (list, tuple)):
        raw = value
    else:
        return []
    urls: list[str] = []
    for item in raw:
        url = str(item or "").strip().rstrip("/")
        if url:
            urls.append(url)
    return urls


def _note_success(url: str) -> None:
    """成功即清零失败计数并结束冷却。"""
    with _health_lock:
        _solver_health[url] = [0.0, 0.0]


def _note_failure(url: str) -> None:
    """连续失败累计；连败达到阈值进入 2 分钟冷却。"""
    with _health_lock:
        rec = _solver_health.get(url)
        if rec is None:
            rec = [0.0, 0.0]
            _solver_health[url] = rec
        rec[0] += 1
        if rec[0] >= _MAX_FAIL_STREAK:
            rec[1] = time.time() + _COOLDOWN_SECONDS
            rec[0] = 0.0


def _solve_local_one(
    url: str,
    page_url: str,
    site_key: str,
    action: str | None,
    proxy: str | None,
    stop_event: threading.Event | None = None,
    deadline: float | None = None,
) -> str:
    """单本地节点求解与健康追踪。冷却节点延迟启动但仍参与竞速。"""
    if deadline is not None and time.monotonic() >= deadline:
        raise TurnstileTimeoutError(f"本地 solver {url} 求解超过墙钟预算")
    with _health_lock:
        rec = _solver_health.get(url)
        cooldown_until = rec[1] if rec else 0.0
    if cooldown_until > time.time():
        wait = min(_COOLDOWN_START_DELAY, max(0.0, cooldown_until - time.time()))
        time.sleep(wait)
    try:
        token = solve_one(
            url,
            page_url,
            site_key,
            action=action,
            proxy=proxy,
            stop_event=stop_event,
            deadline=deadline,
        )
    except _RaceCancelled:
        raise
    except Exception:
        _note_failure(url)
        raise
    _note_success(url)
    return token


def _race_local_solvers(
    page_url: str,
    site_key: str,
    action: str | None,
    proxy: str | None,
    solver_urls: list[str],
    deadline: float | None = None,
) -> str:
    """多 URL 并行竞速，返回最先成功的 token。"""
    if not solver_urls:
        raise TurnstileError("未配置本地 Turnstile solver 地址")
    if len(solver_urls) == 1:
        return _solve_local_one(solver_urls[0], page_url, site_key, action, proxy, deadline=deadline)

    stop_event = threading.Event()
    winner: dict[str, str] = {}
    errors: dict[str, BaseException] = {}
    lock = threading.Lock()

    def _worker(url: str) -> None:
        try:
            token = _solve_local_one(
                url, page_url, site_key, action, proxy, stop_event=stop_event, deadline=deadline
            )
        except _RaceCancelled:
            return
        except Exception as exc:
            with lock:
                errors[url] = exc
            return
        with lock:
            if not winner:
                winner["url"] = url
                winner["token"] = token
                stop_event.set()

    threads = [threading.Thread(target=_worker, args=(url,), daemon=True) for url in solver_urls]
    for thread in threads:
        thread.start()
    for thread in threads:
        thread.join()
    if "token" in winner:
        return winner["token"]
    if errors:
        for exc in errors.values():
            if isinstance(exc, UnsolvableError):
                raise exc
        raise next(reversed(list(errors.values())))
    raise TurnstileError("所有本地 Turnstile solver 均无结果")


def _run_attempts(run_once, attempts: int, deadline: float) -> str:
    """执行本地 solver 重试，所有轮次共享墙钟预算。"""
    last_err: BaseException | None = None
    for index in range(attempts):
        if time.monotonic() >= deadline:
            raise TurnstileTimeoutError("本地 Turnstile solver 求解超过墙钟预算")
        try:
            return run_once()
        except UnsolvableError:
            raise
        except Exception as exc:
            last_err = exc
        if index < attempts - 1:
            time.sleep(min(_ATTEMPT_SLEEP_SECONDS, max(0.0, deadline - time.monotonic())))
    if last_err is not None:
        raise last_err
    raise TurnstileError("本地 Turnstile solver 求解失败")


def solve_turnstile(
    page_url: str,
    site_key: str,
    action: str | None = None,
    proxy: str | None = None,
    max_attempts: int = 3,
    budget_seconds: float = 180.0,
) -> str:
    """只通过本地 solver 求解 Cloudflare Turnstile。

    注册业务必须传入本次任务选中的 ``proxy``，该值会原样传给 solver 浏览器，
    保证解题和注册请求同出口。未传代理的独立诊断走 solver 自身直连出口。

    ``action`` 被判定不可解时会回退为不带 action 的请求；超时、不可达等其它错误
    只在本地 solver 内重试，绝不降级至云端服务。
    """
    if not site_key:
        return ""
    solver_urls = _normalize_urls(config.turnstile_config_value("solver_urls", DEFAULT_SOLVER_URLS))
    if not solver_urls:
        raise TurnstileError("未配置本地 Turnstile solver 地址")

    try:
        attempts = max(1, int(max_attempts))
    except (TypeError, ValueError):
        attempts = 3
    try:
        budget = float(budget_seconds)
        if budget <= 0:
            budget = 180.0
    except (TypeError, ValueError):
        budget = 180.0
    deadline = time.monotonic() + budget
    effective_proxy = str(proxy or "").strip() or None

    def run_once(current_action: str | None) -> str:
        return _race_local_solvers(
            page_url,
            site_key,
            current_action,
            effective_proxy,
            solver_urls,
            deadline,
        )

    if action:
        try:
            return _run_attempts(lambda: run_once(action), attempts=2, deadline=deadline)
        except UnsolvableError:
            return _run_attempts(lambda: run_once(None), attempts=attempts, deadline=deadline)
    return _run_attempts(lambda: run_once(None), attempts=attempts, deadline=deadline)
