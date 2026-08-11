"""vivify 探活适配器离线单测：auth/余额/5xx 全 mock，不打上游。"""

from __future__ import annotations

import os
import unittest
from unittest import mock

os.environ.setdefault("CHATGPT2API_AUTH_KEY", "test-auth")

from services.backends.vivify_errors import (
    VivifyAuthError,
    VivifyCreditsExhausted,
    VivifyRequestError,
    VivifyUpstreamTemporary,
)
from services.backends.vivify_probe import probe_vivify_details, vivify_probe
from services.channels.probe_dispatch import ProbeOutcome


def _acct(**kw) -> dict:
    base = {
        "access_token": "sess-token-1",
        "session_token": "sess-token-1",
        "source_type": "vivify",
        "status": "正常",
        "proxy": "",
    }
    base.update(kw)
    return base


class VivifyProbeTests(unittest.TestCase):
    @mock.patch("services.backends.vivify_probe.get_credits")
    def test_auth_error_is_invalid(self, get_credits) -> None:
        get_credits.side_effect = VivifyAuthError("no auth", status_code=401)
        outcome, remaining, _ = probe_vivify_details(_acct())
        self.assertEqual(outcome, ProbeOutcome.INVALID)
        self.assertIsNone(remaining)
        self.assertEqual(vivify_probe.probe(_acct()), ProbeOutcome.INVALID)

    @mock.patch("services.backends.vivify_probe.vivify_meter.min_cost", return_value=6)
    @mock.patch("services.backends.vivify_probe.get_credits", return_value=12)
    def test_balance_enough_is_ok(self, _get_credits, _min_cost) -> None:
        outcome, remaining, err = probe_vivify_details(_acct())
        self.assertEqual(outcome, ProbeOutcome.OK)
        self.assertEqual(remaining, 12)
        self.assertEqual(err, "")
        self.assertEqual(vivify_probe.probe(_acct()), ProbeOutcome.OK)

    @mock.patch("services.backends.vivify_probe.vivify_meter.min_cost", return_value=6)
    @mock.patch("services.backends.vivify_probe.get_credits", return_value=2)
    def test_balance_low_is_exhausted(self, _get_credits, _min_cost) -> None:
        outcome, remaining, _ = probe_vivify_details(_acct())
        self.assertEqual(outcome, ProbeOutcome.EXHAUSTED)
        self.assertEqual(remaining, 2)
        self.assertEqual(vivify_probe.probe(_acct()), ProbeOutcome.EXHAUSTED)

    @mock.patch("services.backends.vivify_probe.get_credits")
    def test_credits_exhausted_exception(self, get_credits) -> None:
        get_credits.side_effect = VivifyCreditsExhausted("insufficient credit")
        outcome, remaining, _ = probe_vivify_details(_acct())
        self.assertEqual(outcome, ProbeOutcome.EXHAUSTED)
        self.assertEqual(remaining, 0)

    @mock.patch("services.backends.vivify_probe.get_credits")
    def test_5xx_is_unreachable(self, get_credits) -> None:
        get_credits.side_effect = VivifyUpstreamTemporary("status 503", status_code=503)
        outcome, remaining, _ = probe_vivify_details(_acct())
        self.assertEqual(outcome, ProbeOutcome.UNREACHABLE)
        self.assertIsNone(remaining)
        self.assertEqual(vivify_probe.probe(_acct()), ProbeOutcome.UNREACHABLE)

    @mock.patch("services.backends.vivify_probe.get_credits")
    def test_other_request_error_is_unreachable(self, get_credits) -> None:
        get_credits.side_effect = VivifyRequestError("bad request", status_code=400)
        outcome, _, _ = probe_vivify_details(_acct())
        self.assertEqual(outcome, ProbeOutcome.UNREACHABLE)

    def test_missing_token_is_invalid(self) -> None:
        outcome, _, _ = probe_vivify_details({"source_type": "vivify"})
        self.assertEqual(outcome, ProbeOutcome.INVALID)


if __name__ == "__main__":
    unittest.main()
