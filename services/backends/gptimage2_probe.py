"""gptimage2 探活适配器：用 api_key 查余额归类四态。"""

from __future__ import annotations

from typing import Any

from services.backends.gptimage2_client import probe_api_key, resolve_account_api_key
from services.backends.gptimage2_constants import DEFAULT_BASE_URL
from services.backends.gptimage2_errors import Gptimage2AuthError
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
    """探活并返回 (outcome, remaining_credits|None, error)。

    用空 body POST /api/generate 判活（不消耗积分）；Bearer key 无法查余额，
    remaining 恒为 None（巡检不改余额，余额由注册时写入/后续真实生成回写）。
    """
    if not isinstance(account, dict):
        return ProbeOutcome.INVALID, None, "account required"
    try:
        api_key = resolve_account_api_key(account)
    except Gptimage2AuthError as exc:
        return ProbeOutcome.INVALID, None, str(exc)

    verdict = probe_api_key(api_key, base_url=_base_url(), proxy=_proxy_of(account))
    if verdict == "ok":
        return ProbeOutcome.OK, None, ""
    if verdict == "invalid":
        return ProbeOutcome.INVALID, None, "invalid_api_key"
    return ProbeOutcome.UNREACHABLE, None, "upstream unreachable"


class Gptimage2Probe:
    def probe(self, account: dict[str, Any]) -> ProbeOutcome:
        outcome, _remaining, _error = probe_gptimage2_details(account)
        return outcome


gptimage2_probe = Gptimage2Probe()

register_probe("gptimage2", gptimage2_probe)
