"""渠道探活公共骨架 + ChatGPT 适配 + 配置读取（离线 mock，不发网络）。"""

from __future__ import annotations

import os
import unittest
from contextlib import contextmanager
from unittest.mock import MagicMock, patch

os.environ.setdefault("CHATGPT2API_AUTH_KEY", "test-auth")

from services.backends.chatgpt_probe import ChatGPTProbe
from services.channels.probe import BaseProbe, ProbeOutcome
from services.channels.registry import get_probe, register_probe
from services.config import config
from services.image_failure import InvalidAccessTokenError


class ProbeOutcomeTests(unittest.TestCase):
    def test_four_states_exist(self) -> None:
        self.assertEqual(ProbeOutcome.OK, "ok")
        self.assertEqual(ProbeOutcome.INVALID, "invalid")
        self.assertEqual(ProbeOutcome.EXHAUSTED, "exhausted")
        self.assertEqual(ProbeOutcome.UNREACHABLE, "unreachable")
        self.assertEqual(
            set(ProbeOutcome.ALL),
            {"ok", "invalid", "exhausted", "unreachable"},
        )


class BaseProbeTests(unittest.TestCase):
    def test_default_returns_unreachable(self) -> None:
        self.assertEqual(BaseProbe().probe({}), ProbeOutcome.UNREACHABLE)
        self.assertEqual(BaseProbe().probe({"access_token": "x"}), ProbeOutcome.UNREACHABLE)


class RegistryProbeBootstrapTests(unittest.TestCase):
    def test_get_probe_bootstraps_chatgpt(self) -> None:
        probe = get_probe("chatgpt")
        self.assertIsNotNone(probe)
        self.assertTrue(hasattr(probe, "probe"))
        # 再取一次应命中注册表，不重复引导
        self.assertIs(get_probe("chatgpt"), probe)

    def test_register_probe_custom(self) -> None:
        class Dummy(BaseProbe):
            def probe(self, account):
                return ProbeOutcome.OK

        dummy = Dummy()
        register_probe("probe-test-dummy", dummy)
        self.assertIs(get_probe("probe-test-dummy"), dummy)


class _FakeBackend:
    """可注入的 backend 上下文管理器。"""

    def __init__(self, get_user_info):
        self._get_user_info = get_user_info

    def __enter__(self):
        return self

    def __exit__(self, *args):
        return False

    def get_user_info(self):
        return self._get_user_info()


class ChatGPTProbeTests(unittest.TestCase):
    def _probe_with(
        self,
        *,
        get_user_info_side_effect=None,
        get_user_info_return=None,
        refresh_return: str | None = None,
        expires_in: int | None = 3600,
    ) -> ChatGPTProbe:
        svc = MagicMock()
        svc._ACCESS_TOKEN_REFRESH_SKEW_SECONDS = 300
        svc._token_expires_in.return_value = expires_in
        svc.refresh_access_token.return_value = refresh_return or ""

        calls = {"n": 0}

        def factory(token: str):
            def _get():
                calls["n"] += 1
                if get_user_info_side_effect is not None:
                    # 支持列表：按调用次数抛/返
                    if isinstance(get_user_info_side_effect, list):
                        item = get_user_info_side_effect[calls["n"] - 1]
                        if isinstance(item, BaseException):
                            raise item
                        return item
                    if callable(get_user_info_side_effect):
                        return get_user_info_side_effect()
                    raise get_user_info_side_effect
                return get_user_info_return

            return _FakeBackend(_get)

        return ChatGPTProbe(account_service=svc, backend_factory=factory)

    def test_ok_when_user_info_normal(self) -> None:
        probe = self._probe_with(
            get_user_info_return={
                "status": "正常",
                "quota": 5,
                "image_quota_unknown": False,
            }
        )
        outcome = probe.probe({"access_token": "tok-ok"})
        self.assertEqual(outcome, ProbeOutcome.OK)

    def test_invalid_when_token_bad_and_refresh_fails(self) -> None:
        probe = self._probe_with(
            get_user_info_side_effect=InvalidAccessTokenError("bad"),
            refresh_return="",  # force refresh 失败
        )
        outcome = probe.probe({"access_token": "tok-bad"})
        self.assertEqual(outcome, ProbeOutcome.INVALID)

    def test_invalid_when_retry_still_invalid(self) -> None:
        probe = self._probe_with(
            get_user_info_side_effect=[
                InvalidAccessTokenError("bad1"),
                InvalidAccessTokenError("bad2"),
            ],
            refresh_return="tok-new",
        )
        outcome = probe.probe({"access_token": "tok-old"})
        self.assertEqual(outcome, ProbeOutcome.INVALID)

    def test_exhausted_when_quota_zero(self) -> None:
        probe = self._probe_with(
            get_user_info_return={
                "status": "限流",
                "quota": 0,
                "image_quota_unknown": False,
            }
        )
        outcome = probe.probe({"access_token": "tok-empty"})
        self.assertEqual(outcome, ProbeOutcome.EXHAUSTED)

    def test_exhausted_when_quota_zero_without_status(self) -> None:
        probe = self._probe_with(
            get_user_info_return={"quota": 0, "image_quota_unknown": False}
        )
        outcome = probe.probe({"access_token": "tok-empty2"})
        self.assertEqual(outcome, ProbeOutcome.EXHAUSTED)

    def test_ok_when_quota_unknown_even_if_zero(self) -> None:
        # image_quota_unknown 时不误判 exhausted
        probe = self._probe_with(
            get_user_info_return={
                "status": "正常",
                "quota": 0,
                "image_quota_unknown": True,
            }
        )
        outcome = probe.probe({"access_token": "tok-unknown"})
        self.assertEqual(outcome, ProbeOutcome.OK)

    def test_unreachable_on_network_error(self) -> None:
        probe = self._probe_with(get_user_info_side_effect=ConnectionError("tls reset"))
        outcome = probe.probe({"access_token": "tok-net"})
        self.assertEqual(outcome, ProbeOutcome.UNREACHABLE)

    def test_missing_token_is_invalid(self) -> None:
        probe = self._probe_with(get_user_info_return={"quota": 1})
        self.assertEqual(probe.probe({}), ProbeOutcome.INVALID)
        self.assertEqual(probe.probe({"access_token": ""}), ProbeOutcome.INVALID)

    def test_probe_does_not_call_handle_invalid_token(self) -> None:
        svc = MagicMock()
        svc._ACCESS_TOKEN_REFRESH_SKEW_SECONDS = 300
        svc._token_expires_in.return_value = 3600
        svc.refresh_access_token.return_value = ""

        def factory(token: str):
            return _FakeBackend(lambda: (_ for _ in ()).throw(InvalidAccessTokenError("x")))

        probe = ChatGPTProbe(account_service=svc, backend_factory=factory)
        self.assertEqual(probe.probe({"access_token": "t"}), ProbeOutcome.INVALID)
        svc.handle_invalid_token.assert_not_called()
        svc.delete_accounts.assert_not_called()
        svc.update_account.assert_not_called()


class ChannelProbeConfigTests(unittest.TestCase):
    def setUp(self) -> None:
        # 备份并隔离 config.data 相关键
        self._backup = dict(config.data)

    def tearDown(self) -> None:
        config.data.clear()
        config.data.update(self._backup)

    def test_unreachable_threshold_default_3(self) -> None:
        config.data.pop("unreachable_threshold", None)
        self.assertEqual(config.unreachable_threshold, 3)
        public = config.get()
        self.assertEqual(public.get("unreachable_threshold"), 3)

    def test_unreachable_threshold_custom(self) -> None:
        config.data["unreachable_threshold"] = 5
        self.assertEqual(config.unreachable_threshold, 5)

    def test_channel_override_beats_global_invalid(self) -> None:
        config.data["auto_remove_invalid_accounts"] = True
        config.data["channels"] = {
            "chatgpt": {"auto_remove_invalid": False},
        }
        self.assertFalse(config.channel_auto_remove_invalid("chatgpt"))
        self.assertTrue(config.auto_remove_invalid_accounts)

    def test_channel_override_beats_global_exhausted(self) -> None:
        config.data["auto_remove_rate_limited_accounts"] = False
        config.data["channels"] = {
            "vivify": {"auto_remove_exhausted": True},
        }
        self.assertTrue(config.channel_auto_remove_exhausted("vivify"))
        self.assertFalse(config.auto_remove_rate_limited_accounts)

    def test_fallback_to_global_when_channel_unset(self) -> None:
        config.data["auto_remove_invalid_accounts"] = False
        config.data["auto_remove_rate_limited_accounts"] = True
        config.data.pop("channels", None)
        self.assertFalse(config.channel_auto_remove_invalid("chatgpt"))
        self.assertTrue(config.channel_auto_remove_exhausted("chatgpt"))

    def test_nature_defaults_when_neither_set(self) -> None:
        config.data.pop("auto_remove_invalid_accounts", None)
        config.data.pop("auto_remove_rate_limited_accounts", None)
        config.data.pop("channels", None)
        # chatgpt：invalid 默认 True，exhausted 默认 False
        self.assertTrue(config.channel_auto_remove_invalid("chatgpt"))
        self.assertFalse(config.channel_auto_remove_exhausted("chatgpt"))
        # credits：两者默认 True
        self.assertTrue(config.channel_auto_remove_invalid("vivify"))
        self.assertTrue(config.channel_auto_remove_exhausted("vivify"))
        self.assertTrue(config.channel_auto_remove_invalid("firefly"))
        self.assertTrue(config.channel_auto_remove_exhausted("firefly"))

    def test_probe_interval_chatgpt_falls_back_to_refresh(self) -> None:
        config.data["refresh_account_interval_minute"] = 7
        config.data.pop("channels", None)
        self.assertEqual(config.channel_probe_interval_minutes("chatgpt"), 7)

    def test_probe_interval_other_default_30(self) -> None:
        config.data.pop("channels", None)
        self.assertEqual(config.channel_probe_interval_minutes("vivify"), 30)
        self.assertEqual(config.channel_probe_interval_minutes("firefly"), 30)

    def test_probe_interval_channel_override(self) -> None:
        config.data["channels"] = {"vivify": {"probe_interval_minutes": 15}}
        self.assertEqual(config.channel_probe_interval_minutes("vivify"), 15)


if __name__ == "__main__":
    unittest.main()
