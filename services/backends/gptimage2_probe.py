"""gptimage2 探活适配器：用 api_key 查余额归类四态。"""

from __future__ import annotations

from typing import Any

from services.backends.gptimage2_client import (
    get_credits_with_cookie,
    probe_api_key,
    resolve_account_api_key,
    resolve_account_cookie,
)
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

    判活用 key（空 body POST /api/generate，不耗积分）；
    余额用完整 cookie 查 /api/me/credits（注册落库的 lumen session jar）。
    """
    if not isinstance(account, dict):
        return ProbeOutcome.INVALID, None, "account required"
    try:
        api_key = resolve_account_api_key(account)
    except Gptimage2AuthError as exc:
        return ProbeOutcome.INVALID, None, str(exc)

    verdict = probe_api_key(api_key, base_url=_base_url(), proxy=_proxy_of(account))
    if verdict == "invalid":
        return ProbeOutcome.INVALID, None, "invalid_api_key"
    if verdict == "unreachable":
        return ProbeOutcome.UNREACHABLE, None, "upstream unreachable"

    # key 有效；有完整 cookie 时顺带查余额回写，缺 cookie 就只判活
    cookie = resolve_account_cookie(account)
    if cookie:
        try:
            remaining = int(get_credits_with_cookie(cookie, base_url=_base_url(), proxy=_proxy_of(account)))
            return ProbeOutcome.OK, max(0, remaining), ""
        except Gptimage2AuthError:
            # cookie 失效不回写余额，但 key 仍有效 → 账号判活，余额保持现状
            return ProbeOutcome.OK, None, "cookie expired"
        except Exception:
            return ProbeOutcome.OK, None, ""
    return ProbeOutcome.OK, None, ""


class Gptimage2Probe:
    def probe(self, account: dict[str, Any]) -> ProbeOutcome:
        outcome, _remaining, _error = probe_gptimage2_details(account)
        return outcome


gptimage2_probe = Gptimage2Probe()

register_probe("gptimage2", gptimage2_probe)
