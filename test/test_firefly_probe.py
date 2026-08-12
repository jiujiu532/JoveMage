"""firefly 探活适配器离线单测：auth/余额/网络全 mock，不打上游。"""

from __future__ import annotations

import os
import unittest
from unittest import mock

os.environ.setdefault("CHATGPT2API_AUTH_KEY", "test-auth")

from services.backends.firefly_errors import (
    FireflyAuthError,
    FireflyQuotaExhausted,
    FireflyRequestError,
    FireflyUpstreamTemporary,
)
from services.backends.firefly_probe import firefly_probe, probe_firefly_details
from services.channels.probe_dispatch import ProbeOutcome


def _acct(**kw) -> dict:
    base = {
        "access_token": "ims-token-1",
        "account_id": "adobe-acc-1",
        "source_type": "firefly",
        "status": "正常",
        "proxy": "",
        "cookie": "aux_sid=abc",
    }
    base.update(kw)
    return base


class FireflyProbeTests(unittest.TestCase):
    @mock.patch("services.backends.firefly_probe.fetch_credits")
    def test_auth_error_is_invalid(self, fetch_credits) -> None:
        fetch_credits.side_effect = RuntimeError("credits request failed: 401 unauthorized")
        outcome, remaining, _ = probe_firefly_details(_acct())
        self.assertEqual(outcome, ProbeOutcome.INVALID)
        self.assertIsNone(remaining)
        self.assertEqual(firefly_probe.probe(_acct()), ProbeOutcome.INVALID)

    @mock.patch("services.backends.firefly_probe.fetch_credits")
    def test_typed_auth_error_is_invalid(self, fetch_credits) -> None:
        fetch_credits.side_effect = FireflyAuthError("token invalid", status_code=403)
        outcome, remaining, _ = probe_firefly_details(_acct())
        self.assertEqual(outcome, ProbeOutcome.INVALID)
        self.assertIsNone(remaining)

    @mock.patch("services.backends.firefly_probe.firefly_meter.min_cost", return_value=1)
    @mock.patch(
        "services.backends.firefly_probe.fetch_credits",
        return_value={"total": 100, "used": 20, "available": 12},
    )
    def test_balance_enough_is_ok(self, _fetch_credits, _min_cost) -> None:
        outcome, remaining, err = probe_firefly_details(_acct())
        self.assertEqual(outcome, ProbeOutcome.OK)
        self.assertEqual(remaining, 12)
        self.assertEqual(err, "")
        self.assertEqual(firefly_probe.probe(_acct()), ProbeOutcome.OK)

    @mock.patch("services.backends.firefly_probe.firefly_meter.min_cost", return_value=5)
    @mock.patch(
        "services.backends.firefly_probe.fetch_credits",
        return_value={"available": 2},
    )
    def test_balance_low_is_exhausted(self, _fetch_credits, _min_cost) -> None:
        outcome, remaining, _ = probe_firefly_details(_acct())
        self.assertEqual(outcome, ProbeOutcome.EXHAUSTED)
        self.assertEqual(remaining, 2)
        self.assertEqual(firefly_probe.probe(_acct()), ProbeOutcome.EXHAUSTED)

    @mock.patch("services.backends.firefly_probe.fetch_credits")
    def test_quota_exhausted_exception(self, fetch_credits) -> None:
        fetch_credits.side_effect = FireflyQuotaExhausted(
            "Adobe quota exhausted for this account",
            status_code=403,
        )
        outcome, remaining, _ = probe_firefly_details(_acct())
        self.assertEqual(outcome, ProbeOutcome.EXHAUSTED)
        self.assertEqual(remaining, 0)

    @mock.patch("services.backends.firefly_probe.fetch_credits")
    def test_network_error_is_unreachable(self, fetch_credits) -> None:
        fetch_credits.side_effect = RuntimeError(
            "credits request network error: Connection timed out"
        )
        outcome, remaining, _ = probe_firefly_details(_acct())
        self.assertEqual(outcome, ProbeOutcome.UNREACHABLE)
        self.assertIsNone(remaining)
        self.assertEqual(firefly_probe.probe(_acct()), ProbeOutcome.UNREACHABLE)

    @mock.patch("services.backends.firefly_probe.fetch_credits")
    def test_5xx_is_unreachable(self, fetch_credits) -> None:
        fetch_credits.side_effect = FireflyUpstreamTemporary(
            "upstream 503", status_code=503
        )
        outcome, remaining, _ = probe_firefly_details(_acct())
        self.assertEqual(outcome, ProbeOutcome.UNREACHABLE)
        self.assertIsNone(remaining)

    @mock.patch("services.backends.firefly_probe.fetch_credits")
    def test_other_4xx_is_unreachable(self, fetch_credits) -> None:
        fetch_credits.side_effect = RuntimeError("credits request failed: 400 bad request")
        outcome, _, _ = probe_firefly_details(_acct())
        self.assertEqual(outcome, ProbeOutcome.UNREACHABLE)

        fetch_credits.side_effect = FireflyRequestError("bad request", status_code=400)
        outcome, _, _ = probe_firefly_details(_acct())
        self.assertEqual(outcome, ProbeOutcome.UNREACHABLE)

    def test_missing_credentials_is_invalid(self) -> None:
        outcome, _, err = probe_firefly_details(
            {"source_type": "firefly", "status": "正常"}
        )
        self.assertEqual(outcome, ProbeOutcome.INVALID)
        self.assertIn("missing", err.lower())

    @mock.patch(
        "services.backends.firefly_probe.fetch_credits",
        return_value={"available": 9},
    )
    @mock.patch(
        "services.backends.firefly_probe.refresh_access_token",
        return_value={"access_token": "ims-from-cookie"},
    )
    def test_cookie_only_refreshes_then_ok(self, refresh, fetch) -> None:
        acct = _acct(access_token="", cookie="aux_sid=alive")
        outcome, remaining, err = probe_firefly_details(acct)
        self.assertEqual(outcome, ProbeOutcome.OK)
        self.assertEqual(remaining, 9)
        self.assertEqual(err, "")
        refresh.assert_called_once()
        fetch.assert_called_once()
        self.assertEqual(fetch.call_args.args[0], "ims-from-cookie")


if __name__ == "__main__":
    unittest.main()
