"""公共 Turnstile 求解入口：求解顺序 + 多 URL 竞速 + 云兜底 + action 两级回退。

求解来源可拔插（对齐 ``services/channels/registry.py`` 的注册表风格）：
- **本地**：独立 solver 服务（默认 ``127.0.0.1:5072``），多 URL 线程竞速，连败冷却；
- **云兜底**：CapSolver → YesCaptcha（串行，避免双倍计费）。

配置读 ``config.json`` 的 ``turnstile:`` 命名空间，见 ``services.config.turnstile_config_value``。
"""

from __future__ import annotations

import threading
import time

from curl_cffi import requests as curl_requests

from services.config import config
from services.solver.client import _DirectToken, _RaceCancelled, solve_one
from services.solver.errors import TurnstileError, TurnstileTimeoutError, UnsolvableError

# ---- 求解顺序四种语义 ----
LOCAL_THEN_CLOUD = "local_then_cloud"
CLOUD_THEN_LOCAL = "cloud_then_local"
LOCAL_ONLY = "local_only"
CLOUD_ONLY = "cloud_only"
_ORDERS = (LOCAL_THEN_CLOUD, CLOUD_THEN_LOCAL, LOCAL_ONLY, CLOUD_ONLY)

DEFAULT_SOLVE_ORDER = LOCAL_THEN_CLOUD
DEFAULT_SOLVER_URLS = ["http://127.0.0.1:5072"]

# ---- 本地 solver 健康追踪：连败 3 次冷却 2 分钟 ----
_MAX_FAIL_STREAK = 3
_COOLDOWN_SECONDS = 120.0
# 冷却中的节点延迟启动秒数（仍参与竞速）
_COOLDOWN_START_DELAY = 5.0

# attempt 之间 sleep 3s
_ATTEMPT_SLEEP_SECONDS = 3.0

_health_lock = threading.Lock()
# url -> [连续失败次数, 冷却截止时间戳]
_solver_health: dict[str, list[float]] = {}

# ---- 云兜底（CapSolver → YesCaptcha，串行） ----
_CAPSOLVER_CREATE_URL = "https://api.capsolver.com/createTask"
_CAPSOLVER_RESULT_URL = "https://api.capsolver.com/getTaskResult"
_YESCAPTCHA_CREATE_URL = "https://api.yescaptcha.com/createTask"
_YESCAPTCHA_RESULT_URL = "https://api.yescaptcha.com/getTaskResult"

# 云 API 单次请求超时
_CLOUD_HTTP_TIMEOUT = 10.0
# CapSolver 轮询：首等 5s，每 3s 一次，最多 40 次（约 120s）
_CAPSOLVER_FIRST_WAIT = 5.0
_CAPSOLVER_POLL_INTERVAL = 3.0
_CAPSOLVER_MAX_POLLS = 40
# YesCaptcha 轮询：首等 5s，每 3s 一次，最多 60 次
_YESCAPTCHA_FIRST_WAIT = 5.0
_YESCAPTCHA_POLL_INTERVAL = 3.0
_YESCAPTCHA_MAX_POLLS = 60


def normalize_order(order: object) -> str:
    """归一化求解顺序；未知/空值归一到默认 ``local_then_cloud``。"""
    text = str(order or "").strip().lower()
    return text if text in _ORDERS else LOCAL_THEN_CLOUD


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


# ---------- 本地多 URL 竞速 + 健康冷却 ----------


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
            rec[0] = 0.0  # 已进入冷却，计数清零；冷却结束重新累计


def _solve_local_one(
    url: str,
    page_url: str,
    site_key: str,
    action: str | None,
    proxy: str | None,
    stop_event: threading.Event | None = None,
    deadline: float | None = None,
) -> str:
    """单本地节点求解 + 健康追踪。冷却中的节点延迟启动但仍参与竞速。"""
    if deadline is not None and time.monotonic() >= deadline:
        raise TurnstileTimeoutError(f"solver {url} 求解超过墙钟预算")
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
        raise  # 竞速被胜出，不算 solver 失败，不记健康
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
    """多 URL 线程并行竞速，首个成功 token 胜出。

    单 URL 直接串行；多 URL 每 URL 一个线程，胜出后 set ``stop_event`` 取消其余
    （Python 线程不可强制 kill，靠轮询循环内的检查尽早退出）。
    """
    if not solver_urls:
        raise TurnstileError("no local solver configured")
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
            return  # 已被胜出取消，忽略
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
        # UnsolvableError 是「降级信号」，竞速里可能被更晚完成的超时掩盖 → 优先上抛
        for exc in errors.values():
            if isinstance(exc, UnsolvableError):
                raise exc
        raise next(reversed(list(errors.values())))
    raise TurnstileError("所有本地 solver 均无结果")


# ---------- 云兜底（CapSolver → YesCaptcha，串行） ----------


def _cloud_task_id(data: object, provider: str) -> str:
    """校验云 createTask 响应并取 taskId；errorId!=0 / 缺 taskId 一律抛 TurnstileError。"""
    if not isinstance(data, dict):
        raise TurnstileError(f"{provider} 响应非对象: {str(data)[:200]}")
    if data.get("errorId", 0) != 0:
        raise TurnstileError(
            f"{provider} 创建任务失败: {data.get('errorDescription') or data.get('errorCode') or data}"
        )
    task_id = data.get("taskId")
    if not task_id:
        raise TurnstileError(f"{provider} 响应无 taskId: {data}")
    return str(task_id)


def _solve_capsolver(
    client_key: str,
    page_url: str,
    site_key: str,
    action: str | None,
    proxy: str | None,
    deadline: float | None = None,
) -> str:
    """CapSolver AntiTurnstileTaskProxyLess；action 放 ``task.metadata.action``。"""
    task: dict[str, object] = {
        "type": "AntiTurnstileTaskProxyLess",
        "websiteURL": page_url,
        "websiteKey": site_key,
    }
    if action:
        task["metadata"] = {"action": action}
    try:
        resp = curl_requests.post(
            _CAPSOLVER_CREATE_URL,
            json={"clientKey": client_key, "task": task},
            timeout=_CLOUD_HTTP_TIMEOUT,
        )
        data = resp.json()
    except Exception as exc:
        raise TurnstileError(f"CapSolver createTask 网络异常: {exc}") from exc
    task_id = _cloud_task_id(data, "CapSolver")
    if deadline is not None and time.monotonic() >= deadline:
        raise TurnstileTimeoutError("CapSolver 求解超过墙钟预算")
    time.sleep(_CAPSOLVER_FIRST_WAIT)
    for _ in range(_CAPSOLVER_MAX_POLLS):
        if deadline is not None and time.monotonic() >= deadline:
            raise TurnstileTimeoutError("CapSolver 求解超过墙钟预算")
        try:
            resp = curl_requests.post(
                _CAPSOLVER_RESULT_URL,
                json={"clientKey": client_key, "taskId": task_id},
                timeout=_CLOUD_HTTP_TIMEOUT,
            )
            data = resp.json()
        except Exception as exc:
            raise TurnstileError(f"CapSolver getTaskResult 网络异常: {exc}") from exc
        if data.get("errorId", 0) != 0:
            raise TurnstileError(
                f"CapSolver getTaskResult 失败: {data.get('errorDescription') or data.get('errorCode') or data}"
            )
        if data.get("status") == "ready":
            solution = data.get("solution")
            if isinstance(solution, dict) and solution.get("token"):
                return str(solution["token"])
        time.sleep(_CAPSOLVER_POLL_INTERVAL)
    raise TurnstileTimeoutError("CapSolver 求解超时")


def _solve_yescaptcha(
    client_key: str,
    page_url: str,
    site_key: str,
    action: str | None,
    proxy: str | None,
    deadline: float | None = None,
) -> str:
    """YesCaptcha TurnstileTaskProxyless；action 放 ``task.action``。"""
    task: dict[str, object] = {
        "type": "TurnstileTaskProxyless",
        "websiteURL": page_url,
        "websiteKey": site_key,
    }
    if action:
        task["action"] = action
    try:
        resp = curl_requests.post(
            _YESCAPTCHA_CREATE_URL,
            json={"clientKey": client_key, "task": task},
            timeout=_CLOUD_HTTP_TIMEOUT,
        )
        data = resp.json()
    except Exception as exc:
        raise TurnstileError(f"YesCaptcha createTask 网络异常: {exc}") from exc
    task_id = _cloud_task_id(data, "YesCaptcha")
    if deadline is not None and time.monotonic() >= deadline:
        raise TurnstileTimeoutError("YesCaptcha 求解超过墙钟预算")
    time.sleep(_YESCAPTCHA_FIRST_WAIT)
    for _ in range(_YESCAPTCHA_MAX_POLLS):
        if deadline is not None and time.monotonic() >= deadline:
            raise TurnstileTimeoutError("YesCaptcha 求解超过墙钟预算")
        try:
            resp = curl_requests.post(
                _YESCAPTCHA_RESULT_URL,
                json={"clientKey": client_key, "taskId": task_id},
                timeout=_CLOUD_HTTP_TIMEOUT,
            )
            data = resp.json()
        except Exception as exc:
            raise TurnstileError(f"YesCaptcha getTaskResult 网络异常: {exc}") from exc
        if data.get("errorId", 0) != 0:
            raise TurnstileError(
                f"YesCaptcha getTaskResult 失败: {data.get('errorDescription') or data.get('errorCode') or data}"
            )
        if data.get("status") == "ready":
            solution = data.get("solution")
            if isinstance(solution, dict) and solution.get("token"):
                return str(solution["token"])
        time.sleep(_YESCAPTCHA_POLL_INTERVAL)
    raise TurnstileTimeoutError("YesCaptcha 求解超时")


def _solve_cloud(
    page_url: str,
    site_key: str,
    action: str | None,
    proxy: str | None,
    capsolver_key: str,
    yescaptcha_key: str,
    deadline: float | None = None,
) -> str:
    """云兜底串行链：CapSolver 先、YesCaptcha 后。

    必须串行而非并行：并行竞速会让两家 createTask 同时计费 = 双倍烧钱。
    CapSolver 真失败（任意异常）才打 YesCaptcha。
    """
    errors: list[BaseException] = []
    if capsolver_key:
        try:
            return _solve_capsolver(capsolver_key, page_url, site_key, action, proxy, deadline)
        except Exception as exc:
            errors.append(exc)
    if yescaptcha_key:
        try:
            return _solve_yescaptcha(yescaptcha_key, page_url, site_key, action, proxy, deadline)
        except Exception as exc:
            errors.append(exc)
    if errors:
        raise errors[-1]
    raise TurnstileError("no cloud solver configured")


# ---------- 顶层入口 ----------


def _solve_stages(
    page_url: str,
    site_key: str,
    action: str | None,
    proxy: str | None,
    order: str,
    solver_urls: list[str],
    capsolver_key: str,
    yescaptcha_key: str,
    deadline: float | None = None,
) -> str:
    """按 order 级联 local / cloud 两个 stage。

    - ``UnsolvableError`` 是「降级信号」：在 stage 间**不吞**，向上抛由 action 层处理
      （本地判不可解不上云 / 云判不可解不回本地——反正大概率都不可解，避免白烧钱）；
    - 其它 ``TurnstileError``（超时/连不上）才走下一 stage 兜底。
    """
    has_local = bool(solver_urls)
    has_cloud = bool(capsolver_key or yescaptcha_key)

    if order == LOCAL_ONLY:
        if not has_local:
            raise TurnstileError("no local solver configured")
        return _race_local_solvers(page_url, site_key, action, proxy, solver_urls, deadline)

    if order == CLOUD_ONLY:
        if not has_cloud:
            raise TurnstileError("no cloud solver configured")
        return _solve_cloud(page_url, site_key, action, proxy, capsolver_key, yescaptcha_key, deadline)

    if order == CLOUD_THEN_LOCAL:
        if has_cloud:
            try:
                return _solve_cloud(page_url, site_key, action, proxy, capsolver_key, yescaptcha_key, deadline)
            except UnsolvableError:
                raise
            except TurnstileError:
                if not has_local:
                    raise
        if not has_local:
            raise TurnstileError("no local solver configured")
        return _race_local_solvers(page_url, site_key, action, proxy, solver_urls, deadline)

    # local_then_cloud（默认）
    if has_local:
        try:
            return _race_local_solvers(page_url, site_key, action, proxy, solver_urls, deadline)
        except UnsolvableError:
            raise
        except TurnstileError:
            if not has_cloud:
                raise
    if not has_cloud:
        raise TurnstileError("no cloud solver configured")
    return _solve_cloud(page_url, site_key, action, proxy, capsolver_key, yescaptcha_key, deadline)


def _run_attempts(
    run_once,
    action: str | None,
    attempts: int,
    deadline: float,
) -> str:
    """attempt 循环：每次失败 sleep 3s（受墙钟预算约束）。

    ``UnsolvableError`` 立即抛出不重试——它是降级信号，交由 action 层决定
    降级（带 action 时）或终判失败（无 action / 已降级后）。
    """
    last_err: BaseException | None = None
    for index in range(attempts):
        if time.monotonic() >= deadline:
            raise TurnstileTimeoutError("Turnstile 求解超过墙钟预算")
        try:
            return run_once(action)
        except UnsolvableError:
            raise
        except Exception as exc:
            last_err = exc
        if index < attempts - 1:
            sleep_for = min(_ATTEMPT_SLEEP_SECONDS, max(0.0, deadline - time.monotonic()))
            time.sleep(sleep_for)
    if last_err is not None:
        raise last_err
    raise TurnstileError("Turnstile 求解失败")


def solve_turnstile(
    page_url: str,
    site_key: str,
    action: str | None = None,
    proxy: str | None = None,
    max_attempts: int = 3,
    budget_seconds: float = 180.0,
) -> str:
    """公共 Turnstile 求解入口（配置读 ``config.json`` 的 ``turnstile:`` 命名空间）。

    - 空 sitekey → 直接返回空串，不上 solver；
    - 按 ``solve_order`` 级联 local / cloud；
    - action 两级回退：带 action 时最多试 2 次，任一 attempt 抛 ``UnsolvableError``
      即降级为不带 action 再试（最多 3 次）；其余错误（超时等）跑满 2 次后直接失败不降级；
    - 多次 attempt 与各轮询循环共享同一墙钟 ``budget_seconds`` 预算，到点即抛
      ``TurnstileTimeoutError``，不会在途轮询拖过预算；
    - 代理三态：显式 ``proxy`` > ``turnstile.solver_proxy`` 配置 > 直连（None）。
    """
    if not site_key:
        return ""
    order = normalize_order(config.turnstile_config_value("solve_order", DEFAULT_SOLVE_ORDER))
    solver_urls = _normalize_urls(config.turnstile_config_value("solver_urls", DEFAULT_SOLVER_URLS))
    capsolver_key = str(config.turnstile_config_value("capsolver_key", "") or "").strip()
    yescaptcha_key = str(config.turnstile_config_value("yescaptcha_key", "") or "").strip()
    solver_proxy = str(config.turnstile_config_value("solver_proxy", "") or "").strip()
    effective_proxy = (proxy or "").strip() or solver_proxy or None

    # fail fast：配置明显不可求解时直接报错，不白等 attempt
    if order == LOCAL_ONLY and not solver_urls:
        raise TurnstileError("no local solver configured")
    if order == CLOUD_ONLY and not capsolver_key and not yescaptcha_key:
        raise TurnstileError("no cloud solver configured")

    try:
        max_attempts = max(1, int(max_attempts))
    except (TypeError, ValueError):
        max_attempts = 3
    try:
        budget = float(budget_seconds)
        if budget <= 0:
            budget = 180.0
    except (TypeError, ValueError):
        budget = 180.0
    deadline = time.monotonic() + budget

    def run_once(current_action: str | None) -> str:
        return _solve_stages(
            page_url,
            site_key,
            current_action,
            effective_proxy,
            order,
            solver_urls,
            capsolver_key,
            yescaptcha_key,
            deadline,
        )

    # 第一级：带 action（如有）；仅 UnsolvableError 才降级不带 action 再试
    if action:
        try:
            return _run_attempts(run_once, action, attempts=2, deadline=deadline)
        except UnsolvableError:
            return _run_attempts(run_once, None, attempts=3, deadline=deadline)
    return _run_attempts(run_once, None, attempts=max_attempts, deadline=deadline)
