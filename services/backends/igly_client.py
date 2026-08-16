"""igly.ai 客户端：tRPC credits.getBalance 查余额。

tRPC 约定（research/credits.md 实测）：
  GET /api/trpc/credits.getBalance?batch=1&input=<urlencoded {"0":{"json":{}}}>
  header: trpc-accept: application/json
  → [{"result":{"data":{"json":{"credits":N,"monthlyCredits":N,"onetimeCredits":N}}}}]
"""

from __future__ import annotations

import json
from typing import Any
from urllib.parse import urlencode

from curl_cffi import requests as curl_requests

from services.backends.igly_constants import (
    DEFAULT_BASE_URL,
    IMPERSONATE,
    browser_headers,
    proxy_kwargs,
)
from services.backends.igly_errors import (
    IglyAuthError,
    IglyRequestError,
    IglyUpstreamTemporary,
)
from utils.diagnostics import redact_auth_diagnostic


def _base(url: str | None) -> str:
    return str(url or DEFAULT_BASE_URL).rstrip("/")


def _trpc_url(procedure: str, payload: dict[str, Any] | None = None) -> str:
    """拼 tRPC 查询 URL：batch=1 + urlencoded input。

    input 必须是双引号 JSON 字符串（tRPC batch 协议，对齐 research/credits.md 实测形状）；
    直接传 dict 给 urlencode 会退化成 Python repr（单引号），服务端 JSON.parse 失败。
    """
    data = {"0": {"json": payload or {}}}
    encoded = urlencode(
        {"batch": "1", "input": json.dumps(data, separators=(",", ":"))}
    )
    return f"/api/trpc/{procedure}?{encoded}"


def _parse_balance(data: Any) -> int:
    """解析 tRPC 余额响应 → 总可用 credits。"""
    if isinstance(data, list) and data:
        first = data[0]
        if isinstance(first, dict):
            result = first.get("result")
            if isinstance(result, dict):
                node = result.get("data")
                if isinstance(node, dict):
                    inner = node.get("json")
                    if isinstance(inner, dict) and "credits" in inner:
                        try:
                            return max(0, int(inner.get("credits") or 0))
                        except (TypeError, ValueError):
                            pass
                    # 兼容直接返回对象
                    if isinstance(node, dict) and "credits" in node:
                        try:
                            return max(0, int(node.get("credits") or 0))
                        except (TypeError, ValueError):
                            pass
    # 兜底：裸对象 credits 字段 / 纯数字
    if isinstance(data, dict):
        for key in ("credits", "remainingCredits", "remaining_credits", "available", "balance"):
            if key in data:
                try:
                    return max(0, int(data.get(key) or 0))
                except (TypeError, ValueError):
                    continue
    try:
        return max(0, int(data or 0))
    except (TypeError, ValueError):
        return 0


def _raise_biz(status: int, body: str, context: str) -> None:
    text = redact_auth_diagnostic((body or "")[:300])
    low = text.lower()
    if status == 401 or "unauthorized" in low:
        raise IglyAuthError(
            f"{context} status {status}: {text}", status_code=status
        )
    if status == 403 or "challenge_failed" in low:
        raise IglyAuthError(
            f"{context} status {status}: {text}", status_code=status
        )
    raise IglyRequestError(
        f"{context} status {status}: {text}", status_code=status
    )


def get_balance(
    session: Any,
    *,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    timeout: float = 30.0,
) -> int:
    """GET /api/trpc/credits.getBalance（复用登录后的 session）→ 总可用 credits。"""
    if session is None:
        raise IglyAuthError("session required", status_code=401)
    url = f"{_base(base_url)}{_trpc_url('credits.getBalance')}"
    headers = browser_headers(base_url)
    headers["trpc-accept"] = "application/json"
    try:
        resp = session.get(
            url,
            headers=headers,
            timeout=timeout,
            impersonate=IMPERSONATE,
            **proxy_kwargs(proxy),
        )
    except Exception as exc:
        raise IglyUpstreamTemporary(
            f"get-balance network error: {exc}", error_type="network"
        ) from exc
    if resp.status_code >= 400:
        _raise_biz(resp.status_code, resp.text or "", "get-balance")
    try:
        data = resp.json()
    except Exception as exc:
        raise IglyRequestError(
            f"get-balance decode: {redact_auth_diagnostic((resp.text or '')[:200])}"
        ) from exc
    return _parse_balance(data)


def get_balance_with_cookie(
    cookie_header: str,
    *,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    timeout: float = 30.0,
) -> int:
    """GET 余额（完整 Cookie 头）。巡检/刷新余额用，不依赖浏览器 session。"""
    cookie = str(cookie_header or "").strip()
    if not cookie:
        raise IglyAuthError("cookie required", status_code=401)
    url = f"{_base(base_url)}{_trpc_url('credits.getBalance')}"
    headers = browser_headers(base_url)
    headers["trpc-accept"] = "application/json"
    headers["cookie"] = cookie
    try:
        resp = curl_requests.get(
            url,
            headers=headers,
            timeout=timeout,
            impersonate=IMPERSONATE,
            **proxy_kwargs(proxy),
        )
    except Exception as exc:
        raise IglyUpstreamTemporary(
            f"get-balance network error: {exc}", error_type="network"
        ) from exc
    if resp.status_code >= 400:
        _raise_biz(resp.status_code, resp.text or "", "get-balance")
    try:
        data = resp.json()
    except Exception as exc:
        raise IglyRequestError(
            f"get-balance decode: {redact_auth_diagnostic((resp.text or '')[:200])}"
        ) from exc
    return _parse_balance(data)
