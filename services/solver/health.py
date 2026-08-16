"""Turnstile solver 健康检查与一键试解（供前端设置面板调用）。

- ``check_solver_health()``：遍历 ``turnstile.solver_urls``，对每个 solver 调
  ``GET /health`` + ``GET /health/stats``，聚合健康状态；单个不可达不拖垮整体。
- ``test_solve()``：对 Cloudflare 官方 demo 页真实试解一次，验证本地 solver 当前出口能否通过。

所有 HTTP 用 curl_cffi 同步请求，由路由层 ``run_in_threadpool`` 丢进线程池。
"""

from __future__ import annotations

import time

from curl_cffi import requests as curl_requests

from services.config import config
from services.solver.errors import TurnstileError
from services.solver.registry import DEFAULT_SOLVER_URLS, solve_turnstile
from utils.diagnostics import redact_auth_diagnostic

# 单节点探测超时（秒）：快速判死不可达节点，不拖垮整体
_HEALTH_HTTP_TIMEOUT = 5.0

# Cloudflare 官方 demo 页（无 action，仅验证本地 solver 当前出口）
_DEMO_PAGE_URL = "https://turnstile.zeroclover.io/"
_DEMO_SITE_KEY = "0x4AAAAAAAyPVWFXuP-NPeMP"


def _normalize_urls(value: object) -> list[str]:
    """solver_urls 归一化：list 或逗号分隔字符串 → 去空白去尾斜杠的 list。"""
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


def _probe_solver(url: str) -> dict[str, object]:
    """探测单个 solver：/health 判定 ok/status，/health/stats 取统计。

    任一请求失败仅降级为不可达，不抛异常；/health 非 2xx 不算 ok。
    """
    base = str(url or "").strip().rstrip("/")
    status = "unknown"
    try:
        resp = curl_requests.get(f"{base}/health", timeout=_HEALTH_HTTP_TIMEOUT)
        if resp.status_code < 200 or resp.status_code >= 300:
            return {"url": url, "ok": False, "status": f"http_{resp.status_code}", "stats": {}}
        data = resp.json()
        status = str(data.get("status") or "") if isinstance(data, dict) else ""
    except Exception:
        return {"url": url, "ok": False, "status": "unreachable", "stats": {}}

    stats: dict[str, object] = {}
    try:
        resp = curl_requests.get(f"{base}/health/stats", timeout=_HEALTH_HTTP_TIMEOUT)
        data = resp.json()
        if isinstance(data, dict):
            stats = {
                "success_rate": float(data.get("success_rate") or 0.0),
                "total": int(data.get("total") or 0),
                "successes": int(data.get("successes") or 0),
                "failures": int(data.get("failures") or 0),
            }
    except Exception:
        stats = {}
    return {"url": url, "ok": status == "ok", "status": status, "stats": stats}


def check_solver_health() -> list[dict[str, object]]:
    """遍历配置的 solver_urls，逐节点聚合健康状态。单个不可达不拖垮整体。"""
    urls = _normalize_urls(
        config.turnstile_config_value("solver_urls", DEFAULT_SOLVER_URLS)
    ) or list(DEFAULT_SOLVER_URLS)
    return [_probe_solver(url) for url in urls]


def test_solve() -> dict[str, object]:
    """对 Cloudflare 官方 demo 真实试解一次。

    返回 ``{ok, elapsed_ms, token_len, error?}``；``solve_turnstile`` 失败不抛，
    错误信息先过 ``redact_auth_diagnostic`` 再回传。
    """
    started = time.monotonic()
    try:
        # budget=45：前端 axios 默认 60s 超时前能返回，足够本地 solver 完成一轮。
        token = solve_turnstile(_DEMO_PAGE_URL, _DEMO_SITE_KEY, budget_seconds=45)
    except Exception as exc:
        return {
            "ok": False,
            "elapsed_ms": int((time.monotonic() - started) * 1000),
            "token_len": 0,
            "error": redact_auth_diagnostic(str(exc)),
        }
    return {
        "ok": True,
        "elapsed_ms": int((time.monotonic() - started) * 1000),
        "token_len": len(token),
    }
