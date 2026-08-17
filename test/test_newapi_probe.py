"""new-api 探活（ELSS/ToksHub）单测：四态归类 + /v1/token/balance 解析。

全部 mock curl_cffi，不打真实上游。
"""

from __future__ import annotations

import json
import os
import unittest
from unittest import mock

os.environ.setdefault("CHATGPT2API_AUTH_KEY", "test-auth")

from services.backends import newapi_auth as na  # noqa: E402
from services.backends import newapi_probe as np  # noqa: E402
from services.channels.probe_dispatch import ProbeOutcome  # noqa: E402


class _FakeResponse:
    def __init__(self, status_code: int = 200, text: str = "", json_data: object = None) -> None:
        self.status_code = status_code
        self.text = text
        self._json_data = json_data

    def json(self):
        if self._json_data is not None:
            return self._json_data
        return json.loads(self.text)


class NewApiProbeTests(unittest.TestCase):
    def _account(self, api_key: str = "sk-test", **extra) -> dict:
        acc = {"access_token": api_key}
        acc.update(extra)
        return acc

    def test_ok_balance_sufficient(self) -> None:
        # 100000 点 = 20¢；elss min_cost 2¢ → OK
        with mock.patch.object(
            np.curl_requests,
            "get",
            return_value=_FakeResponse(
                json_data={"success": True, "data": {"effective": {"available_quota": 100000}}}
            ),
        ):
            outcome, remaining, error = np.probe_elss_details(self._account())
        self.assertEqual(outcome, ProbeOutcome.OK)
        self.assertEqual(remaining, 20)
        self.assertEqual(error, "")

    def test_exhausted_when_below_min_cost(self) -> None:
        # 5000 点 = 1¢ < 2¢ → EXHAUSTED
        with mock.patch.object(
            np.curl_requests,
            "get",
            return_value=_FakeResponse(
                json_data={"success": True, "data": {"effective": {"available_quota": 5000}}}
            ),
        ):
            outcome, remaining, error = np.probe_elss_details(self._account())
        self.assertEqual(outcome, ProbeOutcome.EXHAUSTED)
        self.assertEqual(remaining, 1)

    def test_invalid_on_401(self) -> None:
        with mock.patch.object(
            np.curl_requests,
            "get",
            return_value=_FakeResponse(status_code=401, text="unauthorized"),
        ):
            outcome, _remaining, _error = np.probe_tokshub_details(self._account())
        self.assertEqual(outcome, ProbeOutcome.INVALID)

    def test_exhausted_on_insufficient_quota(self) -> None:
        with mock.patch.object(
            np.curl_requests,
            "get",
            return_value=_FakeResponse(status_code=429, text="insufficient quota"),
        ):
            outcome, _remaining, _error = np.probe_tokshub_details(self._account())
        self.assertEqual(outcome, ProbeOutcome.EXHAUSTED)

    def test_unreachable_on_5xx(self) -> None:
        with mock.patch.object(
            np.curl_requests,
            "get",
            return_value=_FakeResponse(status_code=503, text="service busy"),
        ):
            outcome, _remaining, _error = np.probe_tokshub_details(self._account())
        self.assertEqual(outcome, ProbeOutcome.UNREACHABLE)

    def test_network_error_unreachable(self) -> None:
        with mock.patch.object(
            np.curl_requests,
            "get",
            side_effect=RuntimeError("boom"),
        ):
            outcome, _remaining, _error = np.probe_elss_details(self._account())
        self.assertEqual(outcome, ProbeOutcome.UNREACHABLE)

    def test_missing_key_invalid(self) -> None:
        outcome, _remaining, _error = np.probe_elss_details(self._account(api_key=""))
        self.assertEqual(outcome, ProbeOutcome.INVALID)

    def test_fetch_balance_uses_bearer_and_url(self) -> None:
        calls: list = []

        def _get(*args, **kwargs):
            calls.append({"args": args, "kwargs": kwargs})
            return _FakeResponse(
                json_data={"success": True, "data": {"effective": {"available_quota": 50000}}}
            )

        with mock.patch.object(np.curl_requests, "get", side_effect=_get):
            points = np.fetch_balance_points("sk-key", na.channel_config("elss"))
        self.assertEqual(points, 50000)
        self.assertIn("/v1/token/balance", calls[0]["args"][0])
        self.assertEqual(calls[0]["kwargs"]["headers"]["authorization"], "Bearer sk-key")

    def test_fetch_balance_falls_back_api_key_remain(self) -> None:
        with mock.patch.object(
            np.curl_requests,
            "get",
            return_value=_FakeResponse(
                json_data={"success": True, "data": {"api_key": {"remain_quota": 999}}}
            ),
        ):
            self.assertEqual(np.fetch_balance_points("sk", na.channel_config("elss")), 999)

    def test_fetch_balance_missing_quota_raises(self) -> None:
        with mock.patch.object(
            np.curl_requests,
            "get",
            return_value=_FakeResponse(json_data={"success": True, "data": {}}),
        ):
            from services.backends import newapi_errors as ne

            with self.assertRaises(ne.NewApiRequestError):
                np.fetch_balance_points("sk", na.channel_config("elss"))

    def test_probe_class_ok(self) -> None:
        with mock.patch.object(
            np.curl_requests,
            "get",
            return_value=_FakeResponse(
                json_data={"data": {"effective": {"available_quota": 100000}}}
            ),
        ):
            self.assertEqual(np.elss_probe.probe(self._account()), ProbeOutcome.OK)

    def test_http_error_redacts_sensitive_text(self) -> None:
        # 响应体带 Bearer/JWT 时，异常文案应经 redact_auth_diagnostic 脱敏
        jwt = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.abc.def"
        with mock.patch.object(
            np.curl_requests,
            "get",
            return_value=_FakeResponse(
                status_code=401,
                text=f'{{"error": {{"message": "Bearer {jwt} invalid"}}}}',
            ),
        ):
            outcome, _remaining, error = np.probe_tokshub_details(self._account())
        self.assertEqual(outcome, ProbeOutcome.INVALID)
        self.assertNotIn(jwt, error)
        self.assertIn("[REDACTED]", error)

    def test_decode_error_redacts_sensitive_text(self) -> None:
        # 非 JSON 响应体带 JWT 时，decode 异常文案同样脱敏
        jwt = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.abc.def"
        from services.backends import newapi_errors as ne

        with mock.patch.object(
            np.curl_requests,
            "get",
            return_value=_FakeResponse(status_code=200, text=f"not json {jwt}"),
        ):
            with self.assertRaises(ne.NewApiRequestError) as ctx:
                np.fetch_balance_points("sk", na.channel_config("elss"))
        self.assertNotIn(jwt, str(ctx.exception))
        self.assertIn("[REDACTED]", str(ctx.exception))


if __name__ == "__main__":
    unittest.main()
