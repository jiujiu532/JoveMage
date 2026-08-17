"""ELSS / ToksHub 共享 new-api 探活适配器。

用 api_key 走推理面 ``GET {api_base}/v1/token/balance``（Bearer，**不依赖控制面会话/JWT**），
把原始 quota 点换算成 integer cents 后归类四态。**不写库、不删号**
（写库/删号由 probe_dispatch.apply 负责）。

归类对齐 newapi_errors 语义：
- NewApiAuthError（401/403/no auth/invalid api key）→ INVALID
- NewApiCreditsExhausted（429/insufficient quota）→ EXHAUSTED
- NewApiUpstreamTemporary（5xx/网络/rate limit）→ UNREACHABLE
- 其它 NewApiRequestError → UNREACHABLE（保守，不误判废号）
"""

from __future__ import annotations

from typing import Any

from curl_cffi import requests as curl_requests

from services.backends.newapi_auth import (
    DEFAULT_USER_AGENT,
    IMPERSONATE,
    _proxy_kwargs,
    channel_config,
    quota_to_cents,
)
from services.backends.newapi_catalog import min_price_cents
from services.backends.newapi_errors import (
    NewApiAuthError,
    NewApiCreditsExhausted,
    NewApiRequestError,
    NewApiUpstreamTemporary,
    classify_biz_message,
    is_retryable_status,
)
from services.channels.probe_dispatch import ProbeOutcome, register_probe
from utils.diagnostics import redact_auth_diagnostic


def _api_key_of(account: dict[str, Any]) -> str:
    return str(account.get("access_token") or account.get("api_key") or "").strip()


def _proxy_of(account: dict[str, Any]) -> str | None:
    text = str(account.get("proxy") or "").strip()
    return text or None


def _raise_http_balance(status: int, body: str, context: str) -> None:
    """按状态/文案把 /v1/token/balance 响应归类为 new-api 异常。"""
    text = redact_auth_diagnostic(str(body or "")[:300])
    exc = classify_biz_message(text, code=status)
    low = text.lower()
    if isinstance(exc, NewApiRequestError):
        if status in {401, 403} or "unauthorized" in low or "no auth" in low or "invalid api key" in low:
            exc = NewApiAuthError(f"{context} status {status}: {text}", status_code=status)
        elif is_retryable_status(status):
            exc = NewApiUpstreamTemporary(
                f"{context} status {status}: {text}", status_code=status
            )
        elif "insufficient" in low and ("quota" in low or "credit" in low):
            exc = NewApiCreditsExhausted(
                f"{context} status {status}: {text}", status_code=status
            )
    raise exc


def fetch_balance_points(
    api_key: str,
    channel_cfg: dict[str, Any],
    *,
    proxy: str | None = None,
) -> int:
    """GET ``{api_base}/v1/token/balance`` → 原始 quota 点。

    解析优先级：``data.effective.available_quota`` > ``data.api_key.remain_quota``
    > ``data.account.quota``。
    """
    token = str(api_key or "").strip()
    if not token:
        raise NewApiAuthError("fetch_balance: api_key required", status_code=401)
    base = str(channel_cfg.get("api_base") or "").rstrip("/")
    url = f"{base}/v1/token/balance"
    origin = str(channel_cfg.get("site_origin") or "").rstrip("/")
    headers: dict[str, str] = {
        "user-agent": DEFAULT_USER_AGENT,
        "accept": "application/json, text/plain, */*",
        "accept-language": "en-US,en;q=0.9",
        "authorization": f"Bearer {token}",
    }
    if origin:
        headers["origin"] = origin
        headers["referer"] = f"{origin}/"
    try:
        resp = curl_requests.get(
            url,
            headers=headers,
            timeout=float(channel_cfg.get("timeout") or 30.0),
            impersonate=IMPERSONATE,
            **_proxy_kwargs(proxy, channel_cfg),
        )
    except Exception as exc:
        raise NewApiUpstreamTemporary(
            f"{url} network error: {redact_auth_diagnostic(str(exc))[:300]}",
            error_type="network",
        ) from exc
    if resp.status_code >= 400:
        _raise_http_balance(resp.status_code, resp.text or "", url)
    try:
        payload = resp.json()
    except Exception as exc:
        raise NewApiRequestError(
            f"{url} decode: {redact_auth_diagnostic((resp.text or '')[:200])}"
        ) from exc
    if not isinstance(payload, dict):
        raise NewApiRequestError(f"{url} non-object response", status_code=resp.status_code)
    if "error" in payload:
        err = payload.get("error")
        if isinstance(err, dict):
            err_text = str(err.get("message") or err or "")
        else:
            err_text = str(err or "")
        _raise_http_balance(resp.status_code or 400, err_text, url)
    data = payload.get("data")
    if not isinstance(data, dict):
        raise NewApiRequestError(f"{url} missing data", status_code=resp.status_code)
    effective = data.get("effective")
    api_key_obj = data.get("api_key")
    account = data.get("account")
    quota: object = None
    if isinstance(effective, dict):
        quota = effective.get("available_quota")
    if quota is None and isinstance(api_key_obj, dict):
        quota = api_key_obj.get("remain_quota")
    if quota is None and isinstance(account, dict):
        quota = account.get("quota")
    try:
        return max(0, int(float(quota)))
    except (TypeError, ValueError, OverflowError):
        raise NewApiRequestError(f"{url} missing quota", status_code=resp.status_code)


def probe_newapi_details(
    channel_id: str,
    account: dict[str, Any] | None,
) -> tuple[ProbeOutcome, int | None, str]:
    """探活并返回 ``(outcome, remaining_credits|None, error)``。

    供刷新入口一次完成判活+余额；probe() 只取 outcome。
    """
    if not isinstance(account, dict):
        return ProbeOutcome.INVALID, None, "account required"
    api_key = _api_key_of(account)
    if not api_key:
        return ProbeOutcome.INVALID, None, "missing api_key"
    try:
        cfg = channel_config(channel_id)
    except Exception as exc:
        return ProbeOutcome.UNREACHABLE, None, str(exc)
    try:
        points = fetch_balance_points(api_key, cfg, proxy=_proxy_of(account))
    except NewApiAuthError as exc:
        return ProbeOutcome.INVALID, None, str(exc)
    except NewApiCreditsExhausted as exc:
        return ProbeOutcome.EXHAUSTED, 0, str(exc)
    except NewApiUpstreamTemporary as exc:
        return ProbeOutcome.UNREACHABLE, None, str(exc)
    except NewApiRequestError as exc:
        # 其它 4xx/业务失败：保守 UNREACHABLE，避免误删
        return ProbeOutcome.UNREACHABLE, None, str(exc)
    except Exception as exc:
        return ProbeOutcome.UNREACHABLE, None, str(exc)

    divisor = int(cfg.get("quota_divisor") or cfg.get("quota_per_unit") or 500_000)
    remaining = quota_to_cents(points, divisor)
    try:
        min_cost = int(min_price_cents(channel_id))
    except Exception:
        min_cost = 1
    if remaining >= min_cost:
        return ProbeOutcome.OK, remaining, ""
    return ProbeOutcome.EXHAUSTED, remaining, "insufficient credits"


def probe_elss_details(account: dict[str, Any] | None):
    return probe_newapi_details("elss", account)


def probe_tokshub_details(account: dict[str, Any] | None):
    return probe_newapi_details("tokshub", account)


class NewApiProbe:
    """new-api 探活适配器（按渠道实例化）。"""

    def __init__(self, channel_id: str) -> None:
        self._cid = str(channel_id or "").strip().lower()

    def probe(self, account: dict[str, Any]) -> ProbeOutcome:
        outcome, _remaining, _error = probe_newapi_details(self._cid, account)
        return outcome


elss_probe = NewApiProbe("elss")
tokshub_probe = NewApiProbe("tokshub")

# 模块加载即登记（惰性：仅当 get_probe 引导到本模块时执行）
register_probe("elss", elss_probe)
register_probe("tokshub", tokshub_probe)
