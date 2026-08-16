"""本地 Cloudflare Turnstile solver 服务的 HTTP 客户端。

向独立运行的 solver 服务（默认 ``127.0.0.1:5072``）提交求解任务并轮询取 token。
与 ``utils/turnstile.py``（chatgpt.com Sentinel PoW 计算）是两套东西，**不要复用/混淆**。
"""

from __future__ import annotations

import threading
import time
from urllib.parse import quote, urlencode

from curl_cffi import requests as curl_requests

from services.solver.errors import (
    TurnstileError,
    TurnstileTimeoutError,
    UnsolvableError,
    is_unsolvable,
)

# 提交请求短超时：快速判定节点不可达（研究文档 §5.3）
_SUBMIT_TIMEOUT = 10.0
# 轮询单次 HTTP 超时
_POLL_TIMEOUT = 5.0


class _DirectToken(str):
    """标记 ``submit_solver`` 直接返回了 token（而非 task_id）的字符串子类。

    保持 ``submit_solver -> str`` 契约的同时，让调用方一眼区分「免轮询 token」与「taskId」。
    """


class _RaceCancelled(TurnstileError):
    """多 URL 竞速中其它节点已胜出，本节点被取消。仅内部使用。"""


def submit_solver(
    base_url: str,
    page_url: str,
    site_key: str,
    action: str | None = None,
    proxy: str | None = None,
) -> str:
    """向本地 solver 服务提交求解任务。

    ``GET {base}/turnstile?url=...&sitekey=...[&action=...][&proxy=...]``
    响应 ``{"taskId": ...}``（兼容 ``task_id``）→ 返回 task_id；
    若响应直接带 ``token`` → 返回 ``_DirectToken``（免轮询）。
    """
    params: dict[str, str] = {"url": page_url, "sitekey": site_key}
    if action:
        params["action"] = action
    if proxy:
        params["proxy"] = proxy
    url = f"{str(base_url).rstrip('/')}/turnstile?{urlencode(params)}"
    try:
        resp = curl_requests.get(url, timeout=_SUBMIT_TIMEOUT)
        data = resp.json()
    except Exception as exc:
        raise TurnstileError(f"solver 提交失败（{base_url}）: {exc}") from exc
    if not isinstance(data, dict):
        raise TurnstileError(f"solver 返回非对象响应: {str(data)[:200]}")
    if data.get("errorId", 0) != 0:
        desc = str(data.get("errorDescription") or data.get("errorCode") or "unknown")
        raise TurnstileError(f"solver 提交返回 errorId={data.get('errorId')}: {desc}")
    # 响应直接带 token → 免轮询
    direct_token = data.get("token")
    if not direct_token:
        solution = data.get("solution")
        if isinstance(solution, dict):
            direct_token = solution.get("token")
    if direct_token:
        return _DirectToken(str(direct_token))
    task_id = data.get("taskId") or data.get("task_id")
    if not task_id:
        raise TurnstileError(f"solver 响应既无 taskId 也无 token: {data}")
    return str(task_id)


def poll_result(base_url: str, task_id: str, timeout: float = _POLL_TIMEOUT) -> str | None:
    """轮询一次 ``GET {base}/result?id=``。

    - ``status=="processing"`` → ``None``（继续等）
    - ``errorId!=0`` 且描述含 ``not found``（负载均衡漂移）→ ``None``（继续等）
    - ``status=="CAPTCHA_FAIL"`` / 错误描述含不可解特征 → 抛 ``UnsolvableError``
    - ``solution.token`` / ``token`` / ``value`` 任一非空 → 返回 token
    - 网络 / JSON 解析失败 → ``None``（不中断轮询，由上层按未就绪处理）
    """
    url = f"{str(base_url).rstrip('/')}/result?id={quote(str(task_id))}"
    try:
        resp = curl_requests.get(url, timeout=timeout)
        data = resp.json()
    except Exception:
        return None
    if not isinstance(data, dict):
        return None
    error_id = data.get("errorId", 0)
    if error_id:
        desc = str(data.get("errorDescription") or data.get("errorCode") or "")
        if "not found" in desc.lower():
            return None
        if is_unsolvable(desc):
            raise UnsolvableError(desc or "solver 判定 CAPTCHA_FAIL")
        raise TurnstileError(f"solver 轮询错误 errorId={error_id}: {desc}")
    status = str(data.get("status") or "").upper()
    if status == "PROCESSING":
        return None
    if status == "CAPTCHA_FAIL":
        raise UnsolvableError("CAPTCHA_FAIL")
    solution = data.get("solution")
    if isinstance(solution, dict):
        token = solution.get("token") or solution.get("value")
        if token:
            return str(token)
    token = data.get("token") or data.get("value")
    if token:
        return str(token)
    # 状态就绪但缺 token → 视为未就绪，继续等
    return None


def solve_one(
    base_url: str,
    page_url: str,
    site_key: str,
    action: str | None = None,
    proxy: str | None = None,
    max_polls: int = 30,
    poll_interval: float = 2.0,
    stop_event: threading.Event | None = None,
    deadline: float | None = None,
) -> str:
    """单节点求解：提交 + 轮询循环，返回 token。

    - 首等 ``poll_interval``（浏览器启动 + 页面加载通常 2-3s）
    - 最多 ``max_polls`` 次轮询，间隔 ``poll_interval``
    - ``stop_event``：多 URL 竞速时其它节点胜出后取消本节点
    - ``deadline``：墙钟绝对截止（``time.monotonic()`` 刻度）；到点即抛
      ``TurnstileTimeoutError``，避免在途轮询超出整体预算
    """
    task_or_token = submit_solver(base_url, page_url, site_key, action=action, proxy=proxy)
    if isinstance(task_or_token, _DirectToken):
        return str(task_or_token)
    if deadline is not None and time.monotonic() >= deadline:
        raise TurnstileTimeoutError(f"solver {base_url} 求解超过墙钟预算")
    time.sleep(poll_interval)
    for _ in range(max_polls):
        if deadline is not None and time.monotonic() >= deadline:
            raise TurnstileTimeoutError(f"solver {base_url} 求解超过墙钟预算")
        if stop_event is not None and stop_event.is_set():
            raise _RaceCancelled("竞速已被其它节点胜出，取消本节点")
        token = poll_result(base_url, task_or_token)
        if token is not None:
            return token
        time.sleep(poll_interval)
    raise TurnstileTimeoutError(f"solver {base_url} 求解超时（{max_polls} 次轮询）")


# ---- execute：浏览器会话内解题并直接调上游 API ----

# 异步提交短超时（与 /turnstile 一致，快速判定节点不可达）
_EXECUTE_SUBMIT_TIMEOUT = 10.0
# 同步模式需覆盖解题（≤60s）+ API 调用（≤30s）+ 余量（研究文档 §8.5）
_EXECUTE_SYNC_TIMEOUT = 120.0


def execute_submit(
    base_url: str,
    turnstile_params: dict,
    request_spec: dict,
    sync: bool = False,
) -> str | dict:
    """提交 execute 任务：``POST {base}/execute``。

    ``turnstile_params`` 扁平放在请求体顶层（``url``/``sitekey``/``action``/
    ``cdata``/``proxy`` 等，与 ``/turnstile`` 同名同义）；``request_spec`` 嵌套为
    ``request`` 对象，描述上游 API 请求（``url``/``method``/``headers``/``body``/
    ``body_type``/``token_field``/``token_in``）。

    - 异步（默认）：返回 taskId（str）
    - 同步（``sync=True``）：solver 阻塞到完成，返回最终结果 dict（含
      ``status``/``solution``）；若未就绪仍只返回 taskId（str）
    """
    payload: dict = {"request": request_spec or {}}
    for key, value in (turnstile_params or {}).items():
        if value is not None:
            payload[key] = value
    if sync:
        payload["sync"] = True
    url = f"{str(base_url).rstrip('/')}/execute"
    timeout = _EXECUTE_SYNC_TIMEOUT if sync else _EXECUTE_SUBMIT_TIMEOUT
    try:
        resp = curl_requests.post(url, json=payload, timeout=timeout)
        data = resp.json()
    except Exception as exc:
        raise TurnstileError(f"execute 提交失败（{base_url}）: {exc}") from exc
    if not isinstance(data, dict):
        raise TurnstileError(f"execute 返回非对象响应: {str(data)[:200]}")
    if data.get("errorId", 0) != 0:
        desc = str(data.get("errorDescription") or data.get("errorCode") or "unknown")
        raise TurnstileError(f"execute 提交返回 errorId={data.get('errorId')}: {desc}")
    if sync and (data.get("status") == "ready" or "solution" in data):
        return data
    task_id = data.get("taskId") or data.get("task_id")
    if not task_id:
        raise TurnstileError(f"execute 响应无 taskId: {data}")
    return str(task_id)


def execute_poll(base_url: str, task_id: str, timeout: float = _POLL_TIMEOUT) -> dict | None:
    """轮询一次 execute 任务：``GET {base}/result?id=``。

    沿用 ``poll_result`` 的 error/processing 语义：
    - ``status=="processing"`` → ``None``（继续等）
    - ``errorId!=0`` 且描述含 ``not found``（负载均衡漂移）→ ``None``
    - 错误描述含不可解特征 → 抛 ``UnsolvableError``
    - 其它 ``errorId!=0`` → 抛 ``TurnstileError``
    - 就绪 → 返回 ``{"token": ..., "api": ...}``（api 缺失时为 None）
    - 网络 / JSON 解析失败 → ``None``（不中断轮询，由上层按未就绪处理）
    """
    url = f"{str(base_url).rstrip('/')}/result?id={quote(str(task_id))}"
    try:
        resp = curl_requests.get(url, timeout=timeout)
        data = resp.json()
    except Exception:
        return None
    if not isinstance(data, dict):
        return None
    error_id = data.get("errorId", 0)
    if error_id:
        desc = str(data.get("errorDescription") or data.get("errorCode") or "")
        if "not found" in desc.lower():
            return None
        if is_unsolvable(desc):
            raise UnsolvableError(desc or "solver 判定 CAPTCHA_FAIL")
        raise TurnstileError(f"solver 轮询错误 errorId={error_id}: {desc}")
    status = str(data.get("status") or "").upper()
    if status == "PROCESSING":
        return None
    if status == "CAPTCHA_FAIL":
        raise UnsolvableError("CAPTCHA_FAIL")
    solution = data.get("solution")
    if isinstance(solution, dict):
        token = solution.get("token") or solution.get("value")
        if token:
            api = solution.get("api")
            return {"token": str(token), "api": api if isinstance(api, dict) else None}
    token = data.get("token") or data.get("value")
    if token:
        api = data.get("api")
        return {"token": str(token), "api": api if isinstance(api, dict) else None}
    # 状态就绪但缺 token → 视为未就绪，继续等
    return None


def _extract_execute_result(data: dict) -> dict:
    """从 execute 直返结果（同步响应）提取 ``{"token", "api"}``。"""
    solution = data.get("solution")
    if isinstance(solution, dict):
        token = solution.get("token") or solution.get("value")
        if token:
            api = solution.get("api")
            return {"token": str(token), "api": api if isinstance(api, dict) else None}
    token = data.get("token") or data.get("value")
    if token:
        api = data.get("api")
        return {"token": str(token), "api": api if isinstance(api, dict) else None}
    raise TurnstileError(f"execute 结果缺 token: {data}")


def execute_one(
    base_url: str,
    page_url: str,
    site_key: str,
    action: str | None = None,
    proxy: str | None = None,
    request_spec: dict | None = None,
    max_polls: int = 30,
    poll_interval: float = 2.0,
    stop_event: threading.Event | None = None,
    deadline: float | None = None,
) -> dict:
    """单节点执行 execute：提交 + 轮询循环，返回 ``{"token", "api"}``。

    参数与 ``solve_one`` 对齐（``page_url``/``site_key``/``action``/``proxy``），
    另加 ``request_spec`` 描述上游 API 请求。

    契约镜像 ``solve_one``：
    - 首等 ``poll_interval``（浏览器启动 + 页面加载 + 解题 + API 调用）
    - 最多 ``max_polls`` 次轮询，间隔 ``poll_interval``
    - ``stop_event``：并发时其它节点胜出后取消本节点
    - ``deadline``：墙钟绝对截止（``time.monotonic()`` 刻度）；到点即抛
      ``TurnstileTimeoutError``，避免在途轮询超出整体预算
    """
    turnstile_params: dict = {"url": page_url, "sitekey": site_key}
    if action:
        turnstile_params["action"] = action
    if proxy:
        turnstile_params["proxy"] = proxy
    submitted = execute_submit(base_url, turnstile_params, request_spec or {}, sync=False)
    if isinstance(submitted, dict):
        return _extract_execute_result(submitted)
    task_id = submitted
    if deadline is not None and time.monotonic() >= deadline:
        raise TurnstileTimeoutError(f"solver {base_url} execute 超过墙钟预算")
    time.sleep(poll_interval)
    for _ in range(max_polls):
        if deadline is not None and time.monotonic() >= deadline:
            raise TurnstileTimeoutError(f"solver {base_url} execute 超过墙钟预算")
        if stop_event is not None and stop_event.is_set():
            raise _RaceCancelled("竞速已被其它节点胜出，取消本节点")
        result = execute_poll(base_url, task_id)
        if result is not None:
            return result
        time.sleep(poll_interval)
    raise TurnstileTimeoutError(f"solver {base_url} execute 超时（{max_polls} 次轮询）")
