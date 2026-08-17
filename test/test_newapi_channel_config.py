"""new-api 渠道配置（ELSS/ToksHub）嵌套读取与扁平兼容单测。

覆盖 config.py 的：
- UI 字段名 base_url / api_base_url → auth 键 control_base / api_base（唯一映射点）
- 顶层平铺键 elss_<key> / tokshub_<key> 兜底
- nested 优先于 flat
"""

from __future__ import annotations

import os
import unittest
from unittest import mock

os.environ.setdefault("CHATGPT2API_AUTH_KEY", "test-auth")

from services.config import (  # noqa: E402
    NEWAPI_CHANNEL_IDS,
    NEWAPI_UI_KEY_ALIASES,
    _normalize_newapi_channel_section,
    config,
)


class NewApiConfigTestCase(unittest.TestCase):
    def setUp(self) -> None:
        self._orig_data = config.data
        self._mtime_patch = mock.patch.object(
            config, "_config_mtime_ns", return_value=config._loaded_mtime_ns
        )
        self._mtime_patch.start()

    def tearDown(self) -> None:
        self._mtime_patch.stop()
        config.data = self._orig_data


class NewApiConfigAliasTests(NewApiConfigTestCase):
    def test_channel_ids(self) -> None:
        self.assertIn("elss", NEWAPI_CHANNEL_IDS)
        self.assertIn("tokshub", NEWAPI_CHANNEL_IDS)

    def test_alias_mapping_table(self) -> None:
        self.assertEqual(NEWAPI_UI_KEY_ALIASES["base_url"], "control_base")
        self.assertEqual(NEWAPI_UI_KEY_ALIASES["api_base_url"], "api_base")

    def test_normalize_maps_ui_keys(self) -> None:
        out = _normalize_newapi_channel_section(
            {
                "base_url": "https://x.example/api",
                "api_base_url": "https://api.x.example",
            }
        )
        self.assertEqual(out["control_base"], "https://x.example/api")
        self.assertEqual(out["api_base"], "https://api.x.example")

    def test_normalize_keeps_explicit_auth_key_precedence(self) -> None:
        out = _normalize_newapi_channel_section(
            {
                "base_url": "https://ui.example/api",
                "control_base": "https://auth.example/api",
                "api_base_url": "https://api.ui.example",
            }
        )
        self.assertEqual(out["control_base"], "https://auth.example/api")

    def test_normalize_does_not_break_non_alias_keys(self) -> None:
        out = _normalize_newapi_channel_section({"turnstile": "none", "proxy": "socks5://x"})
        self.assertEqual(out["turnstile"], "none")
        self.assertEqual(out["proxy"], "socks5://x")


class NewApiConfigChannelSectionTests(NewApiConfigTestCase):
    def test_channel_section_maps_ui_keys(self) -> None:
        config.data = {
            "channels": {
                "elss": {
                    "base_url": "https://e.example/api",
                    "api_base_url": "https://api.e.example",
                }
            }
        }
        section = config._channel_section("elss")
        self.assertEqual(section["control_base"], "https://e.example/api")
        self.assertEqual(section["api_base"], "https://api.e.example")

    def test_channel_section_flat_fallback(self) -> None:
        config.data = {
            "tokshub_control_base": "https://t.example/api",
            "tokshub_enabled": True,
        }
        section = config._channel_section("tokshub")
        self.assertEqual(section["control_base"], "https://t.example/api")
        self.assertTrue(section["enabled"])

    def test_channel_section_nested_prefers_over_flat(self) -> None:
        config.data = {
            "elss_control_base": "https://flat.example/api",
            "channels": {"elss": {"control_base": "https://nested.example/api"}},
        }
        section = config._channel_section("elss")
        self.assertEqual(section["control_base"], "https://nested.example/api")

    def test_channel_section_nonexistent_channel_empty(self) -> None:
        config.data = {"channels": {"elss": {}}}
        self.assertEqual(config._channel_section("nope"), {})

    def test_channel_config_value_flat_enabled(self) -> None:
        config.data = {"elss_enabled": True}
        self.assertTrue(config.channel_config_value("elss", "enabled", None))

    def test_channel_config_returns_mapped_ui_key(self) -> None:
        config.data = {
            "channels": {"tokshub": {"api_base_url": "https://api.tokshub.test"}}
        }
        cfg = config.channel_config("tokshub")
        self.assertEqual(cfg["api_base"], "https://api.tokshub.test")


if __name__ == "__main__":
    unittest.main()
