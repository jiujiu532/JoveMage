"""一键巡检后果预估：本地缓存 + 渠道策略估算（离线 mock，不发网络）。"""

from __future__ import annotations

import os
import unittest
from types import SimpleNamespace
from unittest import mock

os.environ.setdefault("CHATGPT2API_AUTH_KEY", "test-auth")

from services.inspect_preview import (
    channel_display_name,
    estimate_inspect_preview,
    is_probe_available,
    policy_source,
)


def _acct(
    token: str,
    *,
    status: str = "正常",
    source_type: str = "web",
) -> dict:
    return {
        "access_token": token,
        "status": status,
        "source_type": source_type,
    }


class _FakeConfig:
    """可控的渠道策略配置替身。"""

    def __init__(
        self,
        *,
        sections: dict[str, dict] | None = None,
        auto_remove_invalid: dict[str, bool] | None = None,
        auto_remove_exhausted: dict[str, bool] | None = None,
    ) -> None:
        self._sections = sections or {}
        self._invalid = auto_remove_invalid or {}
        self._exhausted = auto_remove_exhausted or {}

    def _channel_section(self, channel_id: str) -> dict:
        return dict(self._sections.get(channel_id, {}))

    def channel_auto_remove_invalid(self, channel_id: str) -> bool:
        return bool(self._invalid.get(channel_id, True))

    def channel_auto_remove_exhausted(self, channel_id: str) -> bool:
        return bool(self._exhausted.get(channel_id, False))


class PolicySourceTests(unittest.TestCase):
    def test_explicit_channel_key_is_channel_else_global(self) -> None:
        cfg = _FakeConfig(
            sections={
                "vivify": {"auto_remove_invalid": True},
                "chatgpt": {},
            }
        )
        self.assertEqual(policy_source(cfg, "vivify", "auto_remove_invalid"), "channel")
        self.assertEqual(policy_source(cfg, "vivify", "auto_remove_exhausted"), "global")
        self.assertEqual(policy_source(cfg, "chatgpt", "auto_remove_invalid"), "global")


class ProbeAvailableTests(unittest.TestCase):
    def test_base_probe_and_stub_are_unavailable(self) -> None:
        from services.channels.probe import BaseProbe

        class RealProbe:
            def probe(self, account):
                return "ok"

        class StubProbe:
            is_stub = True

            def probe(self, account):
                return "unreachable"

        with mock.patch(
            "services.inspect_preview.get_probe",
            side_effect=lambda cid: {
                "chatgpt": RealProbe(),
                "firefly": StubProbe(),
                "empty": BaseProbe(),
                "none": None,
            }.get(cid),
        ):
            self.assertTrue(is_probe_available("chatgpt"))
            self.assertFalse(is_probe_available("firefly"))
            self.assertFalse(is_probe_available("empty"))
            self.assertFalse(is_probe_available("none"))


class EstimateInspectPreviewTests(unittest.TestCase):
    def test_mixed_channels_status_and_policy(self) -> None:
        """混合渠道：正常/限流/异常/禁用；渠道覆盖与全局回落；禁用不计。"""
        accounts = [
            # chatgpt：异常 + invalid 关 → mark；限流 + exhausted 关 → mark；正常 → ok；禁用 → skip
            _acct("cg-ok", status="正常", source_type="web"),
            _acct("cg-bad", status="异常", source_type="oauth"),
            _acct("cg-lim", status="限流", source_type="web"),
            _acct("cg-off", status="禁用", source_type="web"),
            # vivify：渠道级开删；异常/限流 → delete；正常 → ok
            _acct("vv-ok", status="正常", source_type="vivify"),
            _acct("vv-bad", status="异常", source_type="vivify"),
            _acct("vv-lim", status="限流", source_type="vivify"),
            # firefly：invalid 开删，exhausted 关 → 限流 mark
            _acct("ff-bad", status="异常", source_type="firefly"),
            _acct("ff-lim", status="限流", source_type="firefly"),
        ]
        cfg = _FakeConfig(
            sections={
                "vivify": {
                    "auto_remove_invalid": True,
                    "auto_remove_exhausted": True,
                },
                "firefly": {
                    "auto_remove_invalid": True,
                    # exhausted 未配 → global
                },
            },
            auto_remove_invalid={
                "chatgpt": False,
                "vivify": True,
                "firefly": True,
            },
            auto_remove_exhausted={
                "chatgpt": False,
                "vivify": True,
                "firefly": False,
            },
        )

        with mock.patch(
            "services.inspect_preview.is_probe_available",
            side_effect=lambda cid: cid in {"chatgpt", "vivify"},
        ), mock.patch(
            "services.inspect_preview.channel_display_name",
            side_effect=lambda cid: {
                "chatgpt": "ChatGPT",
                "vivify": "Vivify",
                "firefly": "Firefly",
            }.get(cid, cid),
        ):
            result = estimate_inspect_preview(accounts, config_obj=cfg)

        # 禁用号不计入：共 9 条 - 1 禁用 = 8
        self.assertEqual(result["total"], 8)
        # delete: vv-bad, vv-lim, ff-bad = 3
        self.assertEqual(result["estimated_delete"], 3)
        # mark: cg-bad, cg-lim, ff-lim = 3
        self.assertEqual(result["estimated_mark"], 3)
        # ok: cg-ok, vv-ok = 2
        self.assertEqual(result["estimated_ok"], 2)

        by_id = {ch["id"]: ch for ch in result["channels"]}
        self.assertEqual(set(by_id), {"chatgpt", "vivify", "firefly"})

        cg = by_id["chatgpt"]
        self.assertEqual(cg["name"], "ChatGPT")
        self.assertEqual(cg["count"], 3)  # 禁用不计
        self.assertTrue(cg["probe_available"])
        self.assertFalse(cg["auto_remove_invalid"])
        self.assertEqual(cg["auto_remove_invalid_source"], "global")
        self.assertFalse(cg["auto_remove_exhausted"])
        self.assertEqual(cg["auto_remove_exhausted_source"], "global")
        self.assertEqual(cg["estimated_delete"], 0)
        self.assertEqual(cg["estimated_mark"], 2)
        self.assertEqual(cg["estimated_ok"], 1)

        vv = by_id["vivify"]
        self.assertEqual(vv["name"], "Vivify")
        self.assertEqual(vv["count"], 3)
        self.assertTrue(vv["probe_available"])
        self.assertTrue(vv["auto_remove_invalid"])
        self.assertEqual(vv["auto_remove_invalid_source"], "channel")
        self.assertTrue(vv["auto_remove_exhausted"])
        self.assertEqual(vv["auto_remove_exhausted_source"], "channel")
        self.assertEqual(vv["estimated_delete"], 2)
        self.assertEqual(vv["estimated_mark"], 0)
        self.assertEqual(vv["estimated_ok"], 1)

        ff = by_id["firefly"]
        self.assertEqual(ff["name"], "Firefly")
        self.assertEqual(ff["count"], 2)
        self.assertFalse(ff["probe_available"])
        self.assertTrue(ff["auto_remove_invalid"])
        self.assertEqual(ff["auto_remove_invalid_source"], "channel")
        self.assertFalse(ff["auto_remove_exhausted"])
        self.assertEqual(ff["auto_remove_exhausted_source"], "global")
        self.assertEqual(ff["estimated_delete"], 1)
        self.assertEqual(ff["estimated_mark"], 1)
        self.assertEqual(ff["estimated_ok"], 0)

    def test_empty_accounts(self) -> None:
        result = estimate_inspect_preview([], config_obj=_FakeConfig())
        self.assertEqual(
            result,
            {
                "total": 0,
                "estimated_delete": 0,
                "estimated_mark": 0,
                "estimated_ok": 0,
                "channels": [],
            },
        )


class InspectPreviewRouteWiringTests(unittest.TestCase):
    def test_resolve_scope_and_estimate_wiring(self) -> None:
        """路由侧：scope 收敛 + 筛选 + 纯函数串联（不启 ASGI）。"""
        from api import accounts as accounts_api

        items = [
            _acct("a", status="异常", source_type="vivify"),
            _acct("b", status="正常", source_type="web"),
            _acct("c", status="限流", source_type="vivify"),
            _acct("d", status="禁用", source_type="vivify"),
        ]
        params = accounts_api._resolve_inspect_filter_params(
            "channel",
            keyword="ignored",
            status="normal",
            group_id="g1",
            source_type="vivify",
        )
        self.assertEqual(
            params,
            {"keyword": "", "status": "all", "group_id": "all", "source_type": "vivify"},
        )
        filtered = accounts_api._filter_accounts(
            keyword=params["keyword"],
            status=params["status"],
            group_id=params["group_id"],
            source_type=params["source_type"],
            exclude_demo=True,
            items=items,
        )
        tokens = [a["access_token"] for a in filtered]
        self.assertEqual(sorted(tokens), ["a", "c", "d"])

        cfg = _FakeConfig(
            sections={"vivify": {"auto_remove_invalid": True, "auto_remove_exhausted": True}},
            auto_remove_invalid={"vivify": True},
            auto_remove_exhausted={"vivify": True},
        )
        with mock.patch(
            "services.inspect_preview.is_probe_available",
            return_value=True,
        ), mock.patch(
            "services.inspect_preview.channel_display_name",
            return_value="Vivify",
        ):
            preview = estimate_inspect_preview(filtered, config_obj=cfg)

        # 禁用 d 不计 → total=2；异常+限流均开删
        self.assertEqual(preview["total"], 2)
        self.assertEqual(preview["estimated_delete"], 2)
        self.assertEqual(preview["estimated_mark"], 0)
        self.assertEqual(preview["estimated_ok"], 0)
        self.assertEqual(len(preview["channels"]), 1)
        self.assertEqual(preview["channels"][0]["id"], "vivify")
        self.assertEqual(preview["channels"][0]["estimated_delete"], 2)


class ChannelDisplayNameTests(unittest.TestCase):
    def test_short_names(self) -> None:
        self.assertEqual(channel_display_name("firefly"), "Firefly")
        self.assertEqual(channel_display_name("vivify"), "Vivify")
        entry = SimpleNamespace(name="ChatGPT")
        with mock.patch("services.inspect_preview.get_channel", return_value=entry):
            self.assertEqual(channel_display_name("chatgpt"), "ChatGPT")


if __name__ == "__main__":
    unittest.main()
