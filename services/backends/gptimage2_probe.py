"""gptimage2 探活适配器：用 api_key 查余额归类四态。"""

from __future__ import annotations

from typing import Any

from services.backends.gptimage2_client import get_credits_with_key, resolve_account_api_key
from services.backends.gptimage2_constants import DEFAULT_BASE_URL
from services.backends.gptimage2_errors import (
    Gptimage2AuthError,
    Gptimage2CreditsExhausted,
    Gptimage2RequestError,
    Gptimage2UpstreamTemporary,
)
from services.backends.gptimage2_meter import gptimage2_meter
from services.channels.probe_dispatch import ProbeOutcome, register_probe


def _base_url() -> str:
    try:
        from services.config import config

        return str(getattr(config, "gptimage2_base_url", DEFAULT_BASE_URL) or DEFAULT_BASE_URL).rstrip("/")
    except Exception:
        return DEFAULT_BASE_URL


def _proxy_of(account: dict[str, Any]) -> str | None:
    text = str(account.get("proxy") or "").strip()
    return text or None


def probe_gptimage2_details(
    account: dict[str, Any] | None,
) -> tuple[ProbeOutcome, int | None, str]:
    """探活并返回 (outcome, remaining_credits|None, error)。"""
    if not isinstance(account, dict):
        return ProbeOutcome.INVALID, None, "account required"
    try:
        api_key = resolve_account_api_key(account)
    except Gptimage2AuthError as exc:
        return ProbeOutcome.INVALID, None, str(exc)

    try:
        remaining = int(
            get_credits_with_key(api_key, base_url=_base_url(), proxy=_proxy_of(account))
        )
    except Gptimage2AuthError as exc:
        return ProbeOutcome.INVALID, None, str(exc)
    except Gptimage2CreditsExhausted as exc:
        return ProbeOutcome.EXHAUSTED, 0, str(exc)
    except Gptimage2UpstreamTemporary as exc:
        return ProbeOutcome.UNREACHABLE, None, str(exc)
    except Gptimage2RequestError as exc:
        return ProbeOutcome.UNREACHABLE, None, str(exc)
    except Exception as exc:
        return ProbeOutcome.UNREACHABLE, None, str(exc)

    remaining = max(0, int(remaining))
    try:
        min_cost = int(gptimage2_meter.min_cost())
    except Exception:
        min_cost = 10
    if remaining >= min_cost:
        return ProbeOutcome.OK, remaining, ""
    return ProbeOutcome.EXHAUSTED, remaining, "insufficient credits"


class Gptimage2Probe:
    def probe(self, account: dict[str, Any]) -> ProbeOutcome:
        outcome, _remaining, _error = probe_gptimage2_details(account)
        return outcome


gptimage2_probe = Gptimage2Probe()

register_probe("gptimage2", gptimage2_probe)
