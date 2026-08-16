from __future__ import annotations

import os
import unittest
from unittest import mock

os.environ.setdefault("CHATGPT2API_AUTH_KEY", "test-auth")

from services.channels import (  # noqa: E402
    ChannelEntry,
    channel_for_model,
    get_channel,
    get_turnstile_requirement,
    list_channel_entries,
    list_channels,
)
from services.channels.registry import DEFAULT_CHANNEL_ID  # noqa: E402
from utils.helper import image_model_channel, is_firefly_model  # noqa: E402


class ChannelsRegistryTests(unittest.TestCase):
    def test_two_entries_registered(self) -> None:
        entries = list_channel_entries()
        ids = [c.id for c in entries]
        self.assertEqual(ids, ["chatgpt", "firefly", "vivify", "gptimage2", "igly", "piccreator"])
        for c in entries:
            self.assertIsInstance(c, ChannelEntry)

        # list_channels 返回公共 dict（无 callable 占位）
        public = list_channels()
        self.assertEqual(
            [item["id"] for item in public],
            ["chatgpt", "firefly", "vivify", "gptimage2", "igly", "piccreator"],
        )
        self.assertIsInstance(public[0], dict)

        chatgpt = get_channel("chatgpt")
        firefly = get_channel("firefly")
        vivify = get_channel("vivify")
        gptimage2 = get_channel("gptimage2")
        igly = get_channel("igly")
        piccreator = get_channel("piccreator")
        self.assertIsNotNone(chatgpt)
        self.assertIsNotNone(firefly)
        self.assertIsNotNone(vivify)
        self.assertIsNotNone(gptimage2)
        self.assertIsNotNone(igly)
        self.assertIsNotNone(piccreator)
        assert (
            chatgpt is not None
            and firefly is not None
            and vivify is not None
            and gptimage2 is not None
            and igly is not None
            and piccreator is not None
        )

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

        # piccreator：旁路注册渠道，cookie/session_token 凭证 + credits 计量
        self.assertFalse(piccreator.is_default)
        self.assertEqual(piccreator.credential_type, "cookie")
        self.assertTrue(piccreator.registerable)
        self.assertEqual(piccreator.capabilities, ["image"])
        self.assertEqual(piccreator.meter_kind, "credits")
        self.assertEqual(piccreator.config_ns, "channels.piccreator")
        self.assertEqual(piccreator.credential_field, "session_token")
        self.assertEqual(piccreator.register_module, "services.register.piccreator_register")

    def test_registerable_flags(self) -> None:
        self.assertTrue(get_channel("chatgpt").registerable)  # type: ignore[union-attr]
        self.assertFalse(get_channel("firefly").registerable)  # type: ignore[union-attr]
        self.assertTrue(get_channel("vivify").registerable)  # type: ignore[union-attr]
        self.assertTrue(get_channel("igly").registerable)  # type: ignore[union-attr]
        self.assertTrue(get_channel("piccreator").registerable)  # type: ignore[union-attr]

    def test_turnstile_declarations(self) -> None:
        """Turnstile 声明字段：仅需过 CF 质询的渠道声明 sitekey/action/token_field。"""
        # igly：注册/登录强校验（sitekey/action 见 igly research/auth.md 实测）
        igly = get_channel("igly")
        assert igly is not None
        self.assertTrue(igly.needs_turnstile)
        self.assertEqual(igly.turnstile_sitekey, "0x4AAAAAAD9joh5IYgpZtFVH")
        self.assertEqual(igly.turnstile_action, "auth-signup")

        # vivify：注册被 CF 挡，sitekey 已确认，action 待实证留空
        vivify = get_channel("vivify")
        assert vivify is not None
        self.assertTrue(vivify.needs_turnstile)
        self.assertEqual(vivify.turnstile_sitekey, "0x4AAAAAAEOphfuI-BwV_UfQ")
        self.assertEqual(vivify.turnstile_action, "")

        # piccreator：注册被 CF 挡，sitekey/action/token_field 见 research/turnstile-config.md（已实测）
        piccreator = get_channel("piccreator")
        assert piccreator is not None
        self.assertTrue(piccreator.needs_turnstile)
        self.assertEqual(piccreator.turnstile_sitekey, "0x4AAAAAADzSCIP_MZPfySr2")
        self.assertEqual(piccreator.turnstile_action, "signup")
        self.assertEqual(piccreator.turnstile_token_field, "X-Turnstile-Token")

        # 其余渠道不过 CF Turnstile
        for cid in ("chatgpt", "firefly", "gptimage2"):
            entry = get_channel(cid)
            assert entry is not None
            self.assertFalse(entry.needs_turnstile, cid)
            self.assertEqual(entry.turnstile_sitekey, "", cid)
            self.assertEqual(entry.turnstile_action, "", cid)
            self.assertEqual(entry.turnstile_token_field, "", cid)

        # to_public_dict 暴露四个字段
        public = {item["id"]: item for item in list_channels()}
        self.assertIn("needs_turnstile", public["igly"])
        self.assertIn("turnstile_sitekey", public["igly"])
        self.assertIn("turnstile_action", public["igly"])
        self.assertIn("turnstile_token_field", public["igly"])
        self.assertTrue(public["igly"]["needs_turnstile"])
        self.assertEqual(public["igly"]["turnstile_sitekey"], "0x4AAAAAAD9joh5IYgpZtFVH")
        self.assertEqual(public["igly"]["turnstile_action"], "auth-signup")
        # 无 token_field 声明的渠道以 None 暴露（or None 风格）
        self.assertIsNone(public["igly"]["turnstile_token_field"])
        # piccreator 暴露 token_field
        self.assertEqual(public["piccreator"]["turnstile_token_field"], "X-Turnstile-Token")
        # 无声明渠道以 None 暴露（or None 风格）
        self.assertIsNone(public["chatgpt"]["turnstile_sitekey"])

    def test_get_turnstile_requirement(self) -> None:
        """统一查询函数：需过 CF 的渠道返回求解参数，否则 None。"""
        self.assertEqual(
            get_turnstile_requirement("igly"),
            {"sitekey": "0x4AAAAAAD9joh5IYgpZtFVH", "action": "auth-signup"},
        )
        # vivify 未实证 action → None
        self.assertEqual(
            get_turnstile_requirement("vivify"),
            {"sitekey": "0x4AAAAAAEOphfuI-BwV_UfQ", "action": None},
        )
        # piccreator：action + token_field 均已实证
        self.assertEqual(
            get_turnstile_requirement("piccreator"),
            {
                "sitekey": "0x4AAAAAADzSCIP_MZPfySr2",
                "action": "signup",
                "token_field": "X-Turnstile-Token",
            },
        )
        self.assertIsNone(get_turnstile_requirement("chatgpt"))
        self.assertIsNone(get_turnstile_requirement("firefly"))
        self.assertIsNone(get_turnstile_requirement("gptimage2"))
        self.assertIsNone(get_turnstile_requirement("unknown"))
        self.assertIsNone(get_turnstile_requirement(""))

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
