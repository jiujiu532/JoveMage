"""ELSS/ToksHub 渠道注册表 entry/bootstrap 与描述符集成单测。"""

from __future__ import annotations

import os
import unittest
from unittest import mock

os.environ.setdefault("CHATGPT2API_AUTH_KEY", "test-auth")

from services.account_service import account_service  # noqa: E402
from services.channels.registry import (  # noqa: E402
    get_channel,
    get_meter,
    get_probe,
    is_credits_channel,
    list_channel_entries,
)


class NewApiChannelEntryTests(unittest.TestCase):
    def test_entries_registered(self) -> None:
        for cid in ("elss", "tokshub"):
            entry = get_channel(cid)
            self.assertIsNotNone(entry)
            self.assertEqual(entry.id, cid)
            self.assertFalse(entry.is_default)
            self.assertTrue(entry.registerable)
            self.assertEqual(entry.meter_kind, "credits")
            self.assertIn("image", entry.capabilities)
            self.assertIn("edit", entry.capabilities)
            self.assertEqual(entry.config_ns, f"channels.{cid}")
            self.assertEqual(entry.credential_field, "access_token")
            self.assertEqual(entry.probe_module, "services.backends.newapi_probe")
            self.assertEqual(entry.meter_module, "services.backends.newapi_meter")

    def test_bootstrap_meter_probe(self) -> None:
        self.assertIsNotNone(get_meter("elss"))
        self.assertIsNotNone(get_meter("tokshub"))
        self.assertIsNotNone(get_probe("elss"))
        self.assertIsNotNone(get_probe("tokshub"))

    def test_is_credits_channel(self) -> None:
        self.assertTrue(is_credits_channel("elss"))
        self.assertTrue(is_credits_channel("tokshub"))

    def test_list_channel_entries_contains_both(self) -> None:
        ids = {e.id for e in list_channel_entries()}
        self.assertIn("elss", ids)
        self.assertIn("tokshub", ids)

    def test_register_module_wired(self) -> None:
        from services.register.registry import list_registerable_channels

        reg = {e.id: e for e in list_registerable_channels()}
        self.assertIn("elss", reg)
        self.assertIn("tokshub", reg)
        self.assertEqual(reg["elss"].family, "otp_credits")
        self.assertEqual(reg["tokshub"].pool_metric, "credits")


class NewApiDescriptorIntegrationTests(unittest.TestCase):
    def test_public_dict_has_min_cost(self) -> None:
        from services.channels.descriptors import build_channel_descriptor_by_id

        with mock.patch.object(account_service, "list_accounts", return_value=[]):
            desc = build_channel_descriptor_by_id("elss")
        self.assertIsNotNone(desc)
        self.assertEqual(desc["id"], "elss")
        self.assertEqual(desc["meter_kind"], "credits")
        self.assertEqual(desc["credential_field"], "access_token")
        self.assertIn("image", desc["capabilities"])
        self.assertIn("edit", desc["capabilities"])
        self.assertEqual(desc["min_cost"], 2)
        self.assertIn("circuit", desc)

    def test_credits_details_probes_registered(self) -> None:
        # probe_dispatch 的 credits details 表按 probe_<id>_details 约定收集；
        # 访问时惰性构建，模块导入期不做（避免 newapi_probe 循环导入漏渠道）。
        from services.channels import probe_dispatch

        table = probe_dispatch._get_credits_details_probes()
        self.assertIn("elss", table)
        self.assertIn("tokshub", table)
        self.assertIn("vivify", table)


if __name__ == "__main__":
    unittest.main()
