"""new-api 目录（ELSS/ToksHub）单测：模型列表 / USD 价 → integer cents / 前缀剥离。

价格权威为 ``channels.<id>.model_prices``（USD/张）+ ``channels.<id>.default_price_usd``，
catalog 统一换算成 integer cents 输出。
"""

from __future__ import annotations

import os
import unittest
from unittest import mock

os.environ.setdefault("CHATGPT2API_AUTH_KEY", "test-auth")

from services.backends import newapi_catalog as cat  # noqa: E402
from services.config import config  # noqa: E402


class NewApiCatalogTests(unittest.TestCase):
    def test_elss_default_price_gpt_image_2(self) -> None:
        # ELSS gpt-image-2 = $0.02/张 = 2¢（用户一手证据）
        self.assertEqual(cat.price_cents("elss", "gpt-image-2"), 2)
        self.assertAlmostEqual(cat.model_price_usd("elss", "gpt-image-2"), 0.02)

    def test_tokshub_price_override(self) -> None:
        # ToksHub gpt-image-2 = $0.19/张 = 19¢（5% off）
        self.assertEqual(cat.price_cents("tokshub", "gpt-image-2"), 19)
        self.assertAlmostEqual(cat.model_price_usd("tokshub", "gpt-image-2"), 0.19)

    def test_unknown_model_uses_default_price(self) -> None:
        # 未知模型回落 default_price_usd：elss $0.02=2¢ / tokshub $0.19=19¢
        self.assertEqual(cat.price_cents("elss", "some-unknown-model"), 2)
        self.assertEqual(cat.price_cents("tokshub", "some-unknown-model"), 19)

    def test_default_price_usd_config_override(self) -> None:
        with mock.patch.object(config, "channel_config_value", return_value=0.05):
            self.assertAlmostEqual(cat.default_price_usd("elss"), 0.05)
        self.assertAlmostEqual(cat.default_price_usd("tokshub"), 0.19)

    def test_strip_channel_prefix(self) -> None:
        self.assertEqual(cat.strip_channel_prefix("elss", "elss-gpt-image-2"), "gpt-image-2")
        self.assertEqual(cat.strip_channel_prefix("tokshub", "tokshub-gpt-image-2"), "gpt-image-2")
        self.assertEqual(cat.strip_channel_prefix("elss", "gpt-image-2"), "gpt-image-2")

    def test_list_models(self) -> None:
        self.assertIn("gpt-image-2", cat.list_elss_image_models())
        self.assertIn("gpt-image-2", cat.list_tokshub_image_models())
        self.assertEqual(cat.list_elss_image_models(), cat.list_tokshub_image_models())

    def test_min_price(self) -> None:
        self.assertEqual(cat.min_price_cents("elss"), 2)
        # tokshub 有 dall-e-2 $0.02=2¢，仍取 2¢
        self.assertEqual(cat.min_price_cents("tokshub"), 2)

    def test_config_model_prices_usd_override(self) -> None:
        # model_prices 是 USD/张，catalog 输出 integer cents（42 USD → 4200¢）
        with mock.patch.object(
            config,
            "channel_config_value",
            return_value={"gpt-image-2": 42, "bad": "not-a-number"},
        ):
            self.assertEqual(cat.price_cents("elss", "gpt-image-2"), 4200)
            self.assertAlmostEqual(cat.model_price_usd("elss", "gpt-image-2"), 42.0)
        # 非法值忽略，回落内置
        with mock.patch.object(
            config,
            "channel_config_value",
            return_value={"gpt-image-2": "not-a-number"},
        ):
            self.assertEqual(cat.price_cents("elss", "gpt-image-2"), 2)

    def test_config_default_price_usd_override_applies_to_unknown(self) -> None:
        with mock.patch.object(config, "channel_config_value", return_value=0.33):
            self.assertEqual(cat.price_cents("elss", "mystery"), 33)

    def test_resolve_newapi_image_model(self) -> None:
        resolved = cat.resolve_newapi_image_model("elss", "elss-gpt-image-2")
        self.assertEqual(resolved["model"], "gpt-image-2")
        self.assertEqual(resolved["upstream_model"], "gpt-image-2")
        self.assertEqual(resolved["channel_model"], "elss-gpt-image-2")
        self.assertEqual(resolved["price_cents"], 2)
        self.assertEqual(resolved["cost_cents"], 2)
        self.assertIsNone(cat.resolve_newapi_image_model("elss", ""))

    def test_resolve_image_model_compat(self) -> None:
        # 旧名兼容：返回同形状（含 upstream_model / cost_cents）
        resolved = cat.resolve_image_model("tokshub", "gpt-image-2")
        self.assertEqual(resolved["upstream_model"], "gpt-image-2")
        self.assertEqual(resolved["cost_cents"], 19)


if __name__ == "__main__":
    unittest.main()
