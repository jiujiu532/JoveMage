"""new-api 渠道配置（ELSS/ToksHub）嵌套读取与扁平兼容单测。

覆盖 config.py 的：
- UI 字段名 base_url → auth 键 api_base（唯一映射点；`<id>_base_url` 是旧推理面别名）
- `<id>_control_base` 是控制面（→ control_base）
- 顶层平铺键 elss_<key> / tokshub_<key> 兜底
- nested 优先于 flat；nested 权威键仍为 control_base / api_base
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
        # 契约：`<id>_control_base` 是控制面；`<id>_base_url` 是旧推理面 api_base 别名。
        # control_base / api_base 本身就是 auth 键，不需要别名。
        self.assertEqual(NEWAPI_UI_KEY_ALIASES["base_url"], "api_base")
        self.assertNotIn("control_base", NEWAPI_UI_KEY_ALIASES)
        self.assertNotIn("api_base", NEWAPI_UI_KEY_ALIASES)
        self.assertNotIn("api_base_url", NEWAPI_UI_KEY_ALIASES)

    def test_normalize_maps_ui_key(self) -> None:
        out = _normalize_newapi_channel_section(
            {
                "base_url": "https://x.example/api",
            }
        )
        self.assertEqual(out["api_base"], "https://x.example/api")
        self.assertNotIn("control_base", out)

    def test_normalize_keeps_control_base_as_is(self) -> None:
        out = _normalize_newapi_channel_section({"control_base": "https://c.example/api"})
        self.assertEqual(out["control_base"], "https://c.example/api")
        self.assertNotIn("api_base", out)

    def test_normalize_keeps_api_base_as_is(self) -> None:
        out = _normalize_newapi_channel_section({"api_base": "https://api.example"})
        self.assertEqual(out["api_base"], "https://api.example")

    def test_normalize_keeps_explicit_auth_key_precedence(self) -> None:
        # 显式 auth 键优先，base_url 别名不覆盖
        out = _normalize_newapi_channel_section(
            {
                "base_url": "https://ui.example/api",
                "api_base": "https://auth.example",
            }
        )
        self.assertEqual(out["api_base"], "https://auth.example")

    def test_normalize_does_not_break_non_alias_keys(self) -> None:
        out = _normalize_newapi_channel_section({"turnstile": "none", "proxy": "socks5://x"})
        self.assertEqual(out["turnstile"], "none")
        self.assertEqual(out["proxy"], "socks5://x")


class NewApiConfigChannelSectionTests(NewApiConfigTestCase):
    def test_channel_section_maps_ui_key(self) -> None:
        config.data = {
            "channels": {
                "elss": {
                    "base_url": "https://e.example/api",
                }
            }
        }
        section = config._channel_section("elss")
        self.assertEqual(section["api_base"], "https://e.example/api")
        self.assertNotIn("control_base", section)

    def test_channel_section_nested_auth_keys_pass_through(self) -> None:
        config.data = {
            "channels": {
                "elss": {
                    "control_base": "https://c.example/api",
                    "api_base": "https://api.example",
                }
            }
        }
        section = config._channel_section("elss")
        self.assertEqual(section["control_base"], "https://c.example/api")
        self.assertEqual(section["api_base"], "https://api.example")

    def test_channel_section_flat_fallback(self) -> None:
        # `<id>_control_base` 是控制面、`<id>_base_url` 是旧推理面 api_base 别名
        config.data = {
            "tokshub_control_base": "https://t.example/api",
            "tokshub_base_url": "https://api.t.example",
            "tokshub_enabled": True,
        }
        section = config._channel_section("tokshub")
        self.assertEqual(section["control_base"], "https://t.example/api")
        self.assertEqual(section["api_base"], "https://api.t.example")
        self.assertTrue(section["enabled"])

    def test_channel_section_flat_api_base_direct(self) -> None:
        # `<id>_api_base` 直接即 auth 键，同样兼容
        config.data = {"elss_api_base": "https://direct.example"}
        section = config._channel_section("elss")
        self.assertEqual(section["api_base"], "https://direct.example")

    def test_channel_section_nested_prefers_over_flat(self) -> None:
        config.data = {
            "elss_control_base": "https://flat.example/api",
            "elss_base_url": "https://flat-api.example",
            "channels": {
                "elss": {
                    "control_base": "https://nested.example/api",
                    "api_base": "https://nested-api.example",
                }
            },
        }
        section = config._channel_section("elss")
        self.assertEqual(section["control_base"], "https://nested.example/api")
        self.assertEqual(section["api_base"], "https://nested-api.example")

    def test_channel_section_nonexistent_channel_empty(self) -> None:
        config.data = {"channels": {"elss": {}}}
        self.assertEqual(config._channel_section("nope"), {})

    def test_channel_config_value_flat_enabled(self) -> None:
        config.data = {"elss_enabled": True}
        self.assertTrue(config.channel_config_value("elss", "enabled", None))

    def test_channel_config_returns_mapped_ui_key(self) -> None:
        config.data = {
            "channels": {"tokshub": {"base_url": "https://api.tokshub.test"}}
        }
        cfg = config.channel_config("tokshub")
        self.assertEqual(cfg["api_base"], "https://api.tokshub.test")

    def test_channel_config_flat_url_pair(self) -> None:
        # 与 frontend settings.ts normalizeNewApiChannelEntry 完全一致：
        # elss_control_base → control_base；elss_base_url → api_base
        config.data = {
            "elss_control_base": "https://ctrl.example/api",
            "elss_base_url": "https://infer.example",
        }
        cfg = config.channel_config("elss")
        self.assertEqual(cfg["control_base"], "https://ctrl.example/api")
        self.assertEqual(cfg["api_base"], "https://infer.example")


if __name__ == "__main__":
    unittest.main()
