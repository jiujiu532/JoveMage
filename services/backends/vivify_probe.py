"""vivify 硬积分渠道探活适配器。

只查远端余额并归类四态，**不写库、不删号**（写库由 probe_dispatch.apply 负责）。

归类对齐 vivify_client._raise_http 信号：
- VivifyAuthError（401/403/no auth）→ INVALID
- 拿到余额：>= min_cost → OK；< min_cost → EXHAUSTED
- VivifyCreditsExhausted / insufficient credit → EXHAUSTED
- VivifyUpstreamTemporary（5xx/超时/网络）→ UNREACHABLE
- 其它 VivifyRequestError → UNREACHABLE（保守，不误判废号）
"""

from __future__ import annotations

from typing import Any

from services.backends.vivify_client import get_credits
from services.backends.vivify_constants import DEFAULT_BASE_URL
from services.backends.vivify_errors import (
    VivifyAuthError,
    VivifyCreditsExhausted,
    VivifyRequestError,
    VivifyUpstreamTemporary,
)
from services.backends.vivify_meter import vivify_meter
from services.channels.probe_dispatch import ProbeOutcome, register_probe


def _session_token_of(account: dict[str, Any]) -> str:
    return str(
        account.get("session_token")
        or account.get("access_token")
        or ""
    ).strip()


def _base_url() -> str:
    try:
        from services.config import config

        return str(getattr(config, "vivify_base_url", DEFAULT_BASE_URL) or DEFAULT_BASE_URL).rstrip(
            "/"
        )
    except Exception:
        return DEFAULT_BASE_URL


def _proxy_of(account: dict[str, Any]) -> str | None:
    text = str(account.get("proxy") or "").strip()
    return text or None


def probe_vivify_details(
    account: dict[str, Any] | None,
) -> tuple[ProbeOutcome, int | None, str]:
    """探活并返回 (outcome, remaining_credits|None, error)。

    供刷新入口一次完成判活+余额；probe() 只取 outcome。
    """
    if not isinstance(account, dict):
        return ProbeOutcome.INVALID, None, "account required"
    token = _session_token_of(account)
    if not token:
        return ProbeOutcome.INVALID, None, "missing session_token"

    try:
        remaining = int(
            get_credits(
                token,
                base_url=_base_url(),
                proxy=_proxy_of(account),
            )
        )
    except VivifyAuthError as exc:
        return ProbeOutcome.INVALID, None, str(exc)
    except VivifyCreditsExhausted as exc:
        return ProbeOutcome.EXHAUSTED, 0, str(exc)
    except VivifyUpstreamTemporary as exc:
        return ProbeOutcome.UNREACHABLE, None, str(exc)
    except VivifyRequestError as exc:
        # 其它 4xx/业务失败：保守 UNREACHABLE，避免误删
        return ProbeOutcome.UNREACHABLE, None, str(exc)
    except Exception as exc:
        return ProbeOutcome.UNREACHABLE, None, str(exc)

    remaining = max(0, int(remaining))
    try:
        min_cost = int(vivify_meter.min_cost())
    except Exception:
        min_cost = 1
    if remaining >= min_cost:
        return ProbeOutcome.OK, remaining, ""
    return ProbeOutcome.EXHAUSTED, remaining, "insufficient credits"


class VivifyProbe:
    """vivify 探活适配器。"""

    def probe(self, account: dict[str, Any]) -> ProbeOutcome:
        outcome, _remaining, _error = probe_vivify_details(account)
        return outcome


vivify_probe = VivifyProbe()

# 模块加载即登记（与 vivify_meter 同风格）
register_probe("vivify", vivify_probe)
