"""探活分流 dispatch_probe / 巡检禁用号跳过 离线单测。"""

from __future__ import annotations

import os
import unittest
from types import SimpleNamespace
from unittest import mock

os.environ.setdefault("CHATGPT2API_AUTH_KEY", "test-auth")

from services.channels import probe_dispatch
from services.channels.probe_dispatch import (
    ProbeOutcome,
    channel_id_of_account,
    dispatch_probe,
    get_probe,
    is_chatgpt_channel,
    register_probe,
)


class _FakeProbe:
    def __init__(self, outcome: ProbeOutcome) -> None:
        self.outcome = outcome
        self.calls: list[dict] = []

    def probe(self, account: dict) -> ProbeOutcome:
        self.calls.append(dict(account or {}))
        return self.outcome


class DispatchProbeTests(unittest.TestCase):
    def setUp(self) -> None:
        # 隔离本地注册表，避免污染其它用例
        self._saved = dict(probe_dispatch._LOCAL_PROBE_REGISTRY)
        probe_dispatch._LOCAL_PROBE_REGISTRY.clear()

    def tearDown(self) -> None:
        probe_dispatch._LOCAL_PROBE_REGISTRY.clear()
        probe_dispatch._LOCAL_PROBE_REGISTRY.update(self._saved)

    def test_channel_id_of_account(self) -> None:
        self.assertEqual(channel_id_of_account({"source_type": "vivify"}), "vivify")
        self.assertEqual(channel_id_of_account({"source_type": "firefly"}), "firefly")
        self.assertEqual(channel_id_of_account({"source_type": "web"}), "chatgpt")
        self.assertEqual(channel_id_of_account({}), "chatgpt")

    def test_is_chatgpt_channel(self) -> None:
        self.assertTrue(is_chatgpt_channel("chatgpt"))
        self.assertTrue(is_chatgpt_channel("web"))
        self.assertTrue(is_chatgpt_channel("oauth_login"))
        self.assertFalse(is_chatgpt_channel("vivify"))
        self.assertFalse(is_chatgpt_channel("firefly"))

    def test_dispatch_routes_to_registered_probe(self) -> None:
        fake = _FakeProbe(ProbeOutcome.OK)
        register_probe("vivify", fake)
        outcome = dispatch_probe({"source_type": "vivify", "access_token": "t1"})
        self.assertEqual(outcome, ProbeOutcome.OK)
        self.assertEqual(len(fake.calls), 1)

    def test_dispatch_unknown_channel_fallback_unreachable(self) -> None:
        # 未知 source_type 归 chatgpt；若无 probe 则 UNREACHABLE，不误删
        with mock.patch.object(probe_dispatch, "get_probe", return_value=None):
            outcome = dispatch_probe(
                {"source_type": "some-unknown-channel", "access_token": "t"}
            )
        self.assertEqual(outcome, ProbeOutcome.UNREACHABLE)

    def test_dispatch_missing_probe_unreachable(self) -> None:
        # 显式 vivify 但没登记 → bootstrap 后若仍无，UNREACHABLE
        with mock.patch.object(probe_dispatch, "_bootstrap_probe", return_value=None):
            probe_dispatch._LOCAL_PROBE_REGISTRY.pop("vivify", None)
            with mock.patch("services.channels.registry.get_probe", return_value=None, create=True):
                # 强制 get_probe 走本地空表
                with mock.patch.object(probe_dispatch, "get_probe", return_value=None):
                    outcome = dispatch_probe({"source_type": "vivify", "access_token": "t"})
        self.assertEqual(outcome, ProbeOutcome.UNREACHABLE)

    def test_get_probe_bootstrap_vivify(self) -> None:
        # 真正引导 vivify_probe 模块
        probe = get_probe("vivify")
        self.assertIsNotNone(probe)
        self.assertTrue(hasattr(probe, "probe"))


class InspectSkipDisabledTests(unittest.TestCase):
    """禁用号在巡检中被跳过。"""

    def test_inspect_one_skips_disabled(self) -> None:
        from api import accounts as accounts_api

        disabled = {
            "access_token": "tok-disabled",
            "source_type": "vivify",
            "status": "禁用",
            "session_token": "sess",
        }
        with mock.patch.object(
            accounts_api.account_service,
            "get_account",
            return_value=disabled,
        ):
            result = accounts_api._inspect_one_account("tok-disabled")
        self.assertTrue(result.get("skipped"))
        self.assertEqual(result.get("channel_id"), "vivify")

    def test_inspect_one_chatgpt_calls_fetch_remote_info(self) -> None:
        from api import accounts as accounts_api

        acct = {
            "access_token": "tok-web",
            "source_type": "web",
            "status": "正常",
        }
        with mock.patch.object(
            accounts_api.account_service,
            "get_account",
            return_value=acct,
        ), mock.patch.object(
            accounts_api.account_service,
            "fetch_remote_info",
            return_value=acct,
        ) as fetch:
            result = accounts_api._inspect_one_account("tok-web")
        self.assertFalse(result.get("skipped"))
        self.assertFalse(result.get("raised"))
        fetch.assert_called_once()

    def test_inspect_one_vivify_routes_to_bypass(self) -> None:
        from api import accounts as accounts_api
        from services.channels.probe_dispatch import ProbeApplyResult, ProbeOutcome

        acct = {
            "access_token": "tok-v",
            "source_type": "vivify",
            "status": "正常",
            "session_token": "sess",
        }
        apply_result = ProbeApplyResult(
            channel_id="vivify",
            outcome=ProbeOutcome.OK,
            refreshed=True,
            remaining_credits=12,
        )
        with mock.patch.object(
            accounts_api.account_service,
            "get_account",
            return_value=acct,
        ), mock.patch(
            "api.accounts.refresh_bypass_account",
            create=True,
        ) as refresh_fn:
            # _inspect_one_account 从 probe_dispatch 导入，patch 该路径
            pass

        with mock.patch.object(
            accounts_api.account_service,
            "get_account",
            return_value=acct,
        ), mock.patch(
            "services.channels.probe_dispatch.refresh_bypass_account",
            return_value=apply_result,
        ) as refresh_fn:
            result = accounts_api._inspect_one_account("tok-v")
        self.assertFalse(result.get("skipped"))
        self.assertEqual(result.get("outcome"), "ok")
        self.assertEqual(result.get("channel_id"), "vivify")
        refresh_fn.assert_called_once()


if __name__ == "__main__":
    unittest.main()
