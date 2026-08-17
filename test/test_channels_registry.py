from __future__ import annotations

import os
import unittest
from unittest import mock

os.environ.setdefault("CHATGPT2API_AUTH_KEY", "test-auth")

from services.channels import (  # noqa: E402
    ChannelEntry,
    channel_for_model,
    get_channel,
    list_channel_entries,
    list_channels,
)
from services.channels.registry import DEFAULT_CHANNEL_ID  # noqa: E402
from utils.helper import image_model_channel, is_firefly_model  # noqa: E402


class ChannelsRegistryTests(unittest.TestCase):
    def test_all_entries_registered(self) -> None:
        entries = list_channel_entries()
        ids = [c.id for c in entries]
        self.assertEqual(
            ids,
            ["chatgpt", "firefly", "vivify", "gptimage2", "igly", "elss", "tokshub"],
        )
        for c in entries:
            self.assertIsInstance(c, ChannelEntry)

        # list_channels 返回公共 dict（无 callable 占位）
        public = list_channels()
        self.assertEqual(
            [item["id"] for item in public],
            ["chatgpt", "firefly", "vivify", "gptimage2", "igly", "elss", "tokshub"],
        )
        self.assertIsInstance(public[0], dict)

        chatgpt = get_channel("chatgpt")
        firefly = get_channel("firefly")
        vivify = get_channel("vivify")
        gptimage2 = get_channel("gptimage2")
        self.assertIsNotNone(chatgpt)
        self.assertIsNotNone(firefly)
        self.assertIsNotNone(vivify)
        self.assertIsNotNone(gptimage2)
        assert chatgpt is not None and firefly is not None and vivify is not None and gptimage2 is not None

        self.assertTrue(chatgpt.is_default)
        self.assertEqual(chatgpt.credential_type, "token")
        self.assertTrue(chatgpt.registerable)
        self.assertEqual(chatgpt.capabilities, ["chat", "image", "edit"])
        self.assertIsNone(chatgpt.color)
        self.assertEqual(chatgpt.meter_kind, "quota")
        self.assertTrue(chatgpt.enabled)

        self.assertFalse(firefly.is_default)
        self.assertEqual(firefly.credential_type, "cookie")
        self.assertFalse(firefly.registerable)
        self.assertIn("image", firefly.capabilities)
        self.assertIn("edit", firefly.capabilities)
        self.assertEqual(firefly.icon, "mdi:fire")
        self.assertEqual(firefly.meter_kind, "credits")
        self.assertEqual(firefly.config_ns, "channels.firefly")

        self.assertFalse(vivify.is_default)
        self.assertEqual(vivify.credential_type, "cookie")
        self.assertTrue(vivify.registerable)
        self.assertEqual(vivify.capabilities, ["image", "edit"])
        self.assertEqual(vivify.meter_kind, "credits")
        self.assertEqual(vivify.config_ns, "channels.vivify")
        self.assertEqual(vivify.color, "violet")

        for cid in ("elss", "tokshub"):
            entry = get_channel(cid)
            self.assertIsNotNone(entry)
            assert entry is not None
            self.assertFalse(entry.is_default)
            self.assertEqual(entry.credential_type, "token")
            self.assertTrue(entry.registerable)
            self.assertEqual(entry.meter_kind, "credits")
            self.assertEqual(entry.config_ns, f"channels.{cid}")

    def test_registerable_flags(self) -> None:
        self.assertTrue(get_channel("chatgpt").registerable)  # type: ignore[union-attr]
        self.assertFalse(get_channel("firefly").registerable)  # type: ignore[union-attr]
        self.assertTrue(get_channel("vivify").registerable)  # type: ignore[union-attr]

    def test_channel_for_model_routing(self) -> None:
        self.assertEqual(channel_for_model("firefly-nano-banana-pro"), "firefly")
        self.assertEqual(channel_for_model("firefly-sora2-4s-16x9"), "firefly")
        self.assertEqual(channel_for_model("FIREFLY-GPT-IMAGE-2"), "firefly")
        self.assertEqual(channel_for_model("vivify-gpt-image-2"), "vivify")
        self.assertEqual(channel_for_model("VIVIFY-GPT-IMAGE-2"), "vivify")
        self.assertEqual(channel_for_model("gpt-4o"), "chatgpt")
        self.assertEqual(channel_for_model("gpt-image-2"), "chatgpt")
        self.assertEqual(channel_for_model(""), DEFAULT_CHANNEL_ID)
        self.assertEqual(channel_for_model(None), DEFAULT_CHANNEL_ID)

    def test_helper_delegates_to_registry(self) -> None:
        """helper 的渠道判断应与注册表一致。"""
        self.assertTrue(is_firefly_model("firefly-nano-banana-pro"))
        self.assertFalse(is_firefly_model("gpt-4o"))
        self.assertEqual(image_model_channel("firefly-x"), "firefly")
        self.assertEqual(image_model_channel("gpt-4o"), "chatgpt")

    def test_firefly_enabled_from_config(self) -> None:
        with mock.patch("services.config.config") as cfg:
            cfg.firefly_enabled = True
            self.assertTrue(get_channel("firefly").enabled)  # type: ignore[union-attr]
            cfg.firefly_enabled = False
            self.assertFalse(get_channel("firefly").enabled)  # type: ignore[union-attr]

    def test_every_bypass_prefix_routes_to_its_entry(self) -> None:
        for entry in list_channel_entries():
            if not entry.is_default:
                self.assertEqual(channel_for_model(f"{entry.id.upper()}-model"), entry.id)

    def test_public_descriptor_exposes_plugin_metadata(self) -> None:
        public = {item["id"]: item for item in list_channels()}
        self.assertEqual(public["gptimage2"]["credential_field"], "api_key")
        self.assertEqual(public["firefly"]["import_mode"], "firefly_cookie")
        self.assertEqual(public["vivify"]["settings_panel"], "vivify")

    def test_unknown_channel(self) -> None:
        self.assertIsNone(get_channel("gemini"))
        self.assertIsNone(get_channel(""))


if __name__ == "__main__":
    unittest.main()
