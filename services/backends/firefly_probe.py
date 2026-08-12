"""firefly 硬积分渠道探活适配器。

只查远端余额并归类四态，**不写库、不删号**（写库由 probe_dispatch.apply 负责）。

远端读取复用对账同路径：
- 凭据：账号 access_token；缺失时若有 cookie 则经 refresh_access_token 刷 IMS token
- 余额：firefly_auth.fetch_credits（GET firefly.adobe.io/v1/credits/balance）

归类：
- 缺凭据 / 401/403 / Cookie 失效 → INVALID
- 拿到余额：>= min_cost → OK；< min_cost → EXHAUSTED
- FireflyQuotaExhausted / taste_exhausted → EXHAUSTED
- 5xx / 网络 / 超时 / 其它 4xx → UNREACHABLE（保守，不误判废号）
"""

from __future__ import annotations

import re
from typing import Any

from services.backends.firefly_auth import (
    decode_jwt_account_id,
    fetch_credits,
    refresh_access_token,
)
from services.backends.firefly_errors import (
    FireflyAuthError,
    FireflyQuotaExhausted,
    FireflyRequestError,
    FireflyUpstreamTemporary,
)
from services.backends.firefly_meter import firefly_meter
from services.channels.probe_dispatch import ProbeOutcome, register_probe

_STATUS_RE = re.compile(r"request failed:\s*(\d{3})\b", re.IGNORECASE)


def _proxy_of(account: dict[str, Any]) -> str | None:
    text = str(account.get("proxy") or "").strip()
    return text or None


def _access_token_of(account: dict[str, Any]) -> str:
    return str(account.get("access_token") or "").strip()


def _cookie_of(account: dict[str, Any]) -> str:
    return str(account.get("cookie") or "").strip()


def _adobe_account_id(account: dict[str, Any], access_token: str) -> str:
    for field in ("account_id", "adobe_account_id", "user_id"):
        value = str(account.get(field) or "").strip()
        if value:
            return value
    return str(decode_jwt_account_id(access_token) or "").strip()


def _status_from_message(message: str) -> int | None:
    match = _STATUS_RE.search(str(message or ""))
    if not match:
        return None
    try:
        return int(match.group(1))
    except (TypeError, ValueError):
        return None


def _map_failure(exc: BaseException) -> tuple[ProbeOutcome, int | None, str]:
    """把 firefly_auth / 异常类型映射到探活四态。"""
    if isinstance(exc, FireflyAuthError):
        return ProbeOutcome.INVALID, None, str(exc)
    if isinstance(exc, FireflyQuotaExhausted):
        return ProbeOutcome.EXHAUSTED, 0, str(exc)
    if isinstance(exc, FireflyUpstreamTemporary):
        return ProbeOutcome.UNREACHABLE, None, str(exc)
    if isinstance(exc, FireflyRequestError):
        return ProbeOutcome.UNREACHABLE, None, str(exc)
    if isinstance(exc, ValueError):
        # refresh_access_token / normalize 对空 cookie 抛 ValueError
        return ProbeOutcome.INVALID, None, str(exc)

    msg = str(exc or "").strip() or exc.__class__.__name__
    lower = msg.lower()

    # 凭据缺失类（fetch_credits 显式 RuntimeError）
    if "empty access token" in lower or "missing account id" in lower:
        return ProbeOutcome.INVALID, None, msg
    if "cookie is required" in lower:
        return ProbeOutcome.INVALID, None, msg
    if "missing access_token" in lower:
        return ProbeOutcome.INVALID, None, msg

    # 业务额度耗尽（若上游 body/header 文案落进 RuntimeError）
    if "taste_exhausted" in lower or "quota exhausted" in lower:
        return ProbeOutcome.EXHAUSTED, 0, msg

    status = _status_from_message(msg)
    if status in (401, 403):
        return ProbeOutcome.INVALID, None, msg
    # 网络 / 5xx / 其它 4xx：一律 UNREACHABLE，避免误删
    return ProbeOutcome.UNREACHABLE, None, msg


def _ensure_access_token(
    account: dict[str, Any],
) -> tuple[str | None, tuple[ProbeOutcome, int | None, str] | None]:
    """返回 (access_token, error_tuple)。error_tuple 非空表示已失败。"""
    token = _access_token_of(account)
    if token:
        return token, None

    cookie = _cookie_of(account)
    if not cookie:
        return None, (ProbeOutcome.INVALID, None, "missing access_token")

    try:
        refreshed = refresh_access_token(cookie, proxy=_proxy_of(account))
        token = str((refreshed or {}).get("access_token") or "").strip()
    except Exception as exc:
        return None, _map_failure(exc)

    if not token:
        return None, (ProbeOutcome.INVALID, None, "refresh returned empty access_token")
    return token, None


def probe_firefly_details(
    account: dict[str, Any] | None,
) -> tuple[ProbeOutcome, int | None, str]:
    """探活并返回 (outcome, remaining_credits|None, error)。

    供刷新入口一次完成判活+余额；probe() 只取 outcome。
    """
    if not isinstance(account, dict):
        return ProbeOutcome.INVALID, None, "account required"

    token, err = _ensure_access_token(account)
    if err is not None:
        return err
    assert token is not None

    adobe_id = _adobe_account_id(account, token)
    try:
        remote = fetch_credits(token, adobe_id, proxy=_proxy_of(account)) or {}
    except Exception as exc:
        return _map_failure(exc)

    if not isinstance(remote, dict):
        return ProbeOutcome.UNREACHABLE, None, "credits response invalid"

    available = remote.get("available")
    if available is None or available == "":
        return ProbeOutcome.UNREACHABLE, None, "credits missing available"
    try:
        remaining = max(0, int(float(available)))
    except (OverflowError, TypeError, ValueError):
        return ProbeOutcome.UNREACHABLE, None, "credits available not numeric"

    try:
        min_cost = int(firefly_meter.min_cost())
    except Exception:
        min_cost = 1
    if remaining >= min_cost:
        return ProbeOutcome.OK, remaining, ""
    return ProbeOutcome.EXHAUSTED, remaining, "insufficient credits"


class FireflyProbe:
    """Firefly 探活适配器：Cookie/IMS + Credits 远端判活。"""

    # inspect-preview / 前端用：真探活落地前标 stub，避免误显示为可用
    is_stub = True

    def probe(self, account: dict[str, Any]) -> ProbeOutcome:
        outcome, _remaining, _error = probe_firefly_details(account)
        return outcome


firefly_probe = FireflyProbe()

# 模块加载即登记（与 vivify_probe / firefly_meter 同风格）
register_probe("firefly", firefly_probe)
