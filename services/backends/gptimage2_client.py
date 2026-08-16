"""gptimage2.ai 客户端：Bearer key 生图 / 轮询 / 查积分 / 下载。

生成阶段全部走 Authorization: Bearer <api_key>；与 vivify 的 session cookie 区分。
"""

from __future__ import annotations

import base64
import time
from typing import Any

from curl_cffi import requests as curl_requests

from services.backends.gptimage2_constants import (
    DEFAULT_BASE_URL,
    IMPERSONATE,
    api_key_headers,
    auth_headers,
    browser_headers,
    proxy_kwargs,
)
from services.backends.gptimage2_errors import (
    Gptimage2AuthError,
    Gptimage2CreditsExhausted,
    Gptimage2RequestError,
    Gptimage2UpstreamTemporary,
    is_retryable_status,
)
from utils.diagnostics import redact_auth_diagnostic
from utils.log import logger


def _base(url: str | None) -> str:
    return str(url or DEFAULT_BASE_URL).rstrip("/")


def _truncate(text: str, n: int = 300) -> str:
    s = str(text or "")
    return s if len(s) <= n else s[:n] + "..."


def _raise_http(status: int, body: str, context: str) -> None:
    text = redact_auth_diagnostic(_truncate(body))
    low = text.lower()
    if status in {401, 403} or "auth_required" in low or "unauthorized" in low:
        raise Gptimage2AuthError(
            f"{context} status {status}: {text}", status_code=status
        )
    if status == 402 or "insufficient credit" in low or "not enough credit" in low:
        raise Gptimage2CreditsExhausted(
            f"{context}: {text}", status_code=429
        )
    if is_retryable_status(status):
        raise Gptimage2UpstreamTemporary(
            f"{context} status {status}: {text}", status_code=status
        )
    raise Gptimage2RequestError(
        f"{context} status {status}: {text}", status_code=status
    )


# ---------------------------------------------------------------------------
# Session 阶段（注册/建 key/查积分也可用 session）
# ---------------------------------------------------------------------------

def get_credits_with_session(
    session_token: str,
    *,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    timeout: float = 30.0,
) -> int:
    """GET /api/me/credits（session）→ remaining。"""
    token = str(session_token or "").strip()
    if not token:
        raise Gptimage2AuthError("session_token required", status_code=401)
    url = f"{_base(base_url)}/api/me/credits"
    headers = auth_headers(token, base_url=base_url, content_type=None)
    try:
        resp = curl_requests.get(
            url, headers=headers, timeout=timeout, impersonate=IMPERSONATE, **proxy_kwargs(proxy)
        )
    except Exception as exc:
        raise Gptimage2UpstreamTemporary(
            f"get credits network error: {exc}", error_type="network"
        ) from exc
    if resp.status_code >= 400:
        _raise_http(resp.status_code, resp.text or "", "get-credits")
    try:
        data = resp.json()
    except Exception as exc:
        raise Gptimage2RequestError(
            f"get-credits decode: {_truncate(resp.text or '', 200)}"
        ) from exc
    return _parse_credits(data)


def get_credits_with_browser_session(
    session: Any,
    *,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    timeout: float = 30.0,
) -> int:
    """GET /api/me/credits（复用注册时的浏览器 session cookie jar）。

    better-auth 的 session 校验要完整 cookie jar，手工拼 token cookie 会 401。
    注册流程里 session 已持有 sign-up/verify 的合法 cookie，直接复用。
    """
    if session is None:
        raise Gptimage2AuthError("browser session required", status_code=401)
    url = f"{_base(base_url)}/api/me/credits"
    try:
        resp = session.get(url, timeout=timeout, **proxy_kwargs(proxy))
    except Exception as exc:
        raise Gptimage2UpstreamTemporary(
            f"get credits network error: {exc}", error_type="network"
        ) from exc
    if resp.status_code >= 400:
        _raise_http(resp.status_code, resp.text or "", "get-credits")
    try:
        data = resp.json()
    except Exception as exc:
        raise Gptimage2RequestError(
            f"get-credits decode: {_truncate(resp.text or '', 200)}"
        ) from exc
    return _parse_credits(data)


def get_credits_with_cookie(
    cookie_header: str,
    *,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    timeout: float = 30.0,
) -> int:
    """GET /api/me/credits（完整 Cookie 头）→ remaining。巡检/刷新余额用。"""
    cookie = str(cookie_header or "").strip()
    if not cookie:
        raise Gptimage2AuthError("cookie required", status_code=401)
    url = f"{_base(base_url)}/api/me/credits"
    headers = browser_headers(base_url)
    headers["cookie"] = cookie
    try:
        resp = curl_requests.get(
            url, headers=headers, timeout=timeout, impersonate=IMPERSONATE, **proxy_kwargs(proxy)
        )
    except Exception as exc:
        raise Gptimage2UpstreamTemporary(
            f"get credits network error: {exc}", error_type="network"
        ) from exc
    if resp.status_code >= 400:
        _raise_http(resp.status_code, resp.text or "", "get-credits")
    try:
        data = resp.json()
    except Exception as exc:
        raise Gptimage2RequestError(
            f"get-credits decode: {_truncate(resp.text or '', 200)}"
        ) from exc
    return _parse_credits(data)


def _parse_credits(data: Any) -> int:
    """解析 /api/me/credits。实测结构：{plan,paidCredits,freeImagesRemaining,totalImages}。

    余额优先 paidCredits；无则 freeImagesRemaining*10；再无则常见字段兜底。
    """
    if isinstance(data, dict):
        if "paidCredits" in data:
            try:
                return max(0, int(data.get("paidCredits") or 0))
            except (TypeError, ValueError):
                pass
        if "freeImagesRemaining" in data:
            try:
                return max(0, int(data.get("freeImagesRemaining") or 0)) * 10
            except (TypeError, ValueError):
                pass
        for key in ("remainingCredits", "remaining_credits", "credits", "available", "balance"):
            if key in data:
                try:
                    return int(data.get(key) or 0)
                except (TypeError, ValueError):
                    continue
        nested = data.get("data")
        if isinstance(nested, dict):
            return _parse_credits(nested)
    try:
        return int(data or 0)
    except (TypeError, ValueError):
        return 0


# ---------------------------------------------------------------------------
# API key 阶段（生成）
# ---------------------------------------------------------------------------

def probe_api_key(
    api_key: str,
    *,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    timeout: float = 20.0,
) -> str:
    """用空 body POST /api/generate 轻量探活，不消耗积分。

    返回：\"ok\" | \"invalid\" | \"unreachable\"。
    实测：有效 key → 400 {\"error\":\"prompt_required\"}；无效 key → 401 {\"error\":\"invalid_api_key\"}。
    """
    key = str(api_key or "").strip()
    if not key:
        return "invalid"
    url = f"{_base(base_url)}/api/generate"
    try:
        resp = curl_requests.post(
            url,
            headers=api_key_headers(key, base_url=base_url),
            json={},
            timeout=timeout,
            impersonate=IMPERSONATE,
            **proxy_kwargs(proxy),
        )
    except Exception:
        return "unreachable"
    if resp.status_code == 401:
        return "invalid"
    # 参数级 4xx（prompt_required / unsupported_model 等）说明 key 本身有效
    if resp.status_code in {400, 404, 409, 422}:
        return "ok"
    if is_retryable_status(resp.status_code):
        return "unreachable"
    if resp.status_code < 400:
        return "ok"
    return "unreachable"


def get_credits_with_key(
    api_key: str,
    *,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    timeout: float = 30.0,
) -> int:
    """GET /api/me/credits（Bearer key）→ remaining。若上游不允许 key 查积分，由 probe 兜底。"""
    key = str(api_key or "").strip()
    if not key:
        raise Gptimage2AuthError("api_key required", status_code=401)
    url = f"{_base(base_url)}/api/me/credits"
    headers = api_key_headers(key, base_url=base_url, content_type=None)
    try:
        resp = curl_requests.get(
            url, headers=headers, timeout=timeout, impersonate=IMPERSONATE, **proxy_kwargs(proxy)
        )
    except Exception as exc:
        raise Gptimage2UpstreamTemporary(
            f"get credits network error: {exc}", error_type="network"
        ) from exc
    if resp.status_code >= 400:
        _raise_http(resp.status_code, resp.text or "", "get-credits")
    try:
        data = resp.json()
    except Exception as exc:
        raise Gptimage2RequestError(
            f"get-credits decode: {_truncate(resp.text or '', 200)}"
        ) from exc
    return _parse_credits(data)


def generate(
    api_key: str,
    payload: dict[str, Any],
    *,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    timeout: float = 60.0,
) -> dict[str, Any]:
    """POST /api/generate（Bearer key）→ {jobId,status,...}。"""
    key = str(api_key or "").strip()
    if not key:
        raise Gptimage2AuthError("api_key required", status_code=401)
    url = f"{_base(base_url)}/api/generate"
    headers = api_key_headers(key, base_url=base_url)
    try:
        resp = curl_requests.post(
            url, headers=headers, json=payload, timeout=timeout,
            impersonate=IMPERSONATE, **proxy_kwargs(proxy),
        )
    except Exception as exc:
        raise Gptimage2UpstreamTemporary(
            f"generate network error: {exc}", error_type="network"
        ) from exc
    raw = resp.text or ""
    if resp.status_code >= 400:
        _raise_http(resp.status_code, raw, "generate")
    try:
        data = resp.json()
    except Exception as exc:
        raise Gptimage2RequestError(
            f"generate decode: {_truncate(raw, 200)}"
        ) from exc
    if not isinstance(data, dict):
        raise Gptimage2RequestError("generate returned empty task")
    return data


def query_task(
    api_key: str,
    job_id: str,
    *,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    timeout: float = 60.0,
) -> dict[str, Any]:
    """GET /api/generate/{jobId}（Bearer key）→ 任务状态。"""
    key = str(api_key or "").strip()
    jid = str(job_id or "").strip()
    if not key or not jid:
        raise Gptimage2RequestError("api_key and job_id are required")
    url = f"{_base(base_url)}/api/generate/{jid}"
    headers = api_key_headers(key, base_url=base_url, content_type=None)
    try:
        resp = curl_requests.get(
            url, headers=headers, timeout=timeout, impersonate=IMPERSONATE, **proxy_kwargs(proxy)
        )
    except Exception as exc:
        raise Gptimage2UpstreamTemporary(
            f"query network error: {exc}", error_type="network"
        ) from exc
    raw = resp.text or ""
    # 202 = pending，返回当前进度
    if resp.status_code == 202:
        try:
            data = resp.json()
            if isinstance(data, dict):
                data.setdefault("status", "pending")
                return data
        except Exception:
            pass
        return {"status": "pending", "id": jid}
    if resp.status_code >= 400:
        _raise_http(resp.status_code, raw, "query")
    try:
        data = resp.json()
    except Exception as exc:
        raise Gptimage2RequestError(
            f"query decode: {_truncate(raw, 200)}"
        ) from exc
    if not isinstance(data, dict):
        raise Gptimage2RequestError("query returned empty task")
    return data


def wait_task(
    api_key: str,
    job_id: str,
    *,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    poll_interval: float = 2.0,
    poll_timeout: float = 180.0,
    cancel_check: Any | None = None,
) -> dict[str, Any]:
    """轮询至终态（succeeded/failed）。"""
    deadline = time.time() + max(5.0, float(poll_timeout or 180.0))
    interval = max(0.5, float(poll_interval or 2.0))
    last: dict[str, Any] | None = None
    while True:
        if callable(cancel_check):
            cancel_check()
        last = query_task(api_key, job_id, base_url=base_url, proxy=proxy)
        status = str(last.get("status") or "").strip().lower()
        if status in {"succeeded", "success", "completed", "done", "failed", "canceled", "cancelled", "error"}:
            return last
        if time.time() >= deadline:
            raise Gptimage2UpstreamTemporary(
                f"poll timeout after {poll_timeout}s (last status={status})",
                status_code=504,
                upstream_id=job_id,
            )
        time.sleep(interval)


def extract_image_urls(task: dict[str, Any] | None) -> list[str]:
    """从终态任务抽 image url。兼容 results[].imageUrl / images[] / output 等。"""
    if not isinstance(task, dict):
        return []
    out: list[str] = []

    def _looks_url(s: str) -> bool:
        return s.startswith("http://") or s.startswith("https://")

    def _collect(value: Any) -> None:
        if value is None:
            return
        if isinstance(value, str):
            if _looks_url(value.strip()):
                out.append(value.strip())
            return
        if isinstance(value, list):
            for item in value:
                _collect(item)
            return
        if isinstance(value, dict):
            for key in ("imageUrl", "image_url", "url", "uri", "src"):
                s = value.get(key)
                if isinstance(s, str) and _looks_url(s.strip()):
                    out.append(s.strip())
                    return
            for key in ("results", "images", "output", "data"):
                if key in value:
                    _collect(value[key])

    _collect(task.get("results"))
    _collect(task.get("images"))
    _collect(task.get("output"))
    _collect(task.get("data"))
    # 去重保序
    seen: set[str] = set()
    unique: list[str] = []
    for u in out:
        if u and u not in seen:
            seen.add(u)
            unique.append(u)
    return unique


def extract_remaining_credits(task: dict[str, Any] | None) -> int | None:
    """从生成/轮询响应抽余额。实测余额在 balance.paidCredits。"""
    if not isinstance(task, dict):
        return None
    # 嵌套 balance.paidCredits（实测结构）
    balance = task.get("balance")
    if isinstance(balance, dict):
        return _parse_credits(balance)
    for key in ("paidCredits", "remainingCredits", "remaining_credits", "credits"):
        if key in task:
            try:
                return max(0, int(task.get(key) or 0))
            except (TypeError, ValueError):
                continue
    return None


def fetch_bytes(
    url: str,
    *,
    proxy: str | None = None,
    timeout: float = 60.0,
) -> bytes:
    target = str(url or "").strip()
    if not target:
        raise Gptimage2RequestError("fetch url is required")
    headers = browser_headers()
    try:
        resp = curl_requests.get(
            target, headers=headers, timeout=timeout,
            impersonate=IMPERSONATE, **proxy_kwargs(proxy),
        )
    except Exception as exc:
        raise Gptimage2UpstreamTemporary(
            f"fetch image network error: {exc}", error_type="network"
        ) from exc
    if resp.status_code >= 400:
        raise Gptimage2UpstreamTemporary(
            f"fetch image status {resp.status_code}", status_code=resp.status_code
        )
    content = resp.content or b""
    if not content:
        raise Gptimage2RequestError("fetch image empty body")
    return bytes(content)


def resolve_account_cookie(account: dict[str, Any]) -> str:
    """从账号记录重建完整 Cookie 头（落库的 cookie dict）。"""
    if not isinstance(account, dict):
        return ""
    raw = account.get("cookie")
    if isinstance(raw, dict):
        from services.backends.gptimage2_auth import build_cookie_header

        return build_cookie_header(raw)
    if isinstance(raw, str) and raw.strip():
        return raw.strip()
    return ""


def resolve_account_api_key(account: dict[str, Any]) -> str:
    """从账号记录取 api_key（落库时同时写入 api_key 与 access_token）。"""
    if not isinstance(account, dict):
        raise Gptimage2AuthError("account required")
    key = str(
        account.get("api_key")
        or account.get("access_token")
        or ""
    ).strip()
    if not key:
        raise Gptimage2AuthError("account missing api_key", status_code=401)
    return key
