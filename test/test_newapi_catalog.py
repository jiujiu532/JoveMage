"""new-api 目录（ELSS/ToksHub）单测：模型列表 / 价格（integer cents）/ 前缀剥离。"""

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

    def test_tokshub_price_override(self) -> None:
        # ToksHub gpt-image-2 = $0.19/张 = 19¢（5% off）
        self.assertEqual(cat.price_cents("tokshub", "gpt-image-2"), 19)

    def test_unknown_model_price_none(self) -> None:
        self.assertIsNone(cat.price_cents("elss", "some-unknown-model"))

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
        # tokshub 有 dall-e-2 2¢，仍取 2¢
        self.assertEqual(cat.min_price_cents("tokshub"), 2)

    def test_config_price_override(self) -> None:
        with mock.patch.object(
            config,
            "channel_config_value",
            return_value={"gpt-image-2": 42, "bad": "not-a-number"},
        ):
            prices = cat.image_model_prices("elss")
        self.assertEqual(prices["gpt-image-2"], 42)
        self.assertNotIn("bad", prices)

    def test_config_price_override_non_dict_ignored(self) -> None:
        with mock.patch.object(config, "channel_config_value", return_value=None):
            prices = cat.image_model_prices("tokshub")
        self.assertEqual(prices["gpt-image-2"], 19)

    def test_resolve_image_model(self) -> None:
        resolved = cat.resolve_image_model("elss", "elss-gpt-image-2")
        self.assertEqual(resolved["model"], "gpt-image-2")
        self.assertEqual(resolved["channel_model"], "elss-gpt-image-2")
        self.assertEqual(resolved["price_cents"], 2)
        self.assertIsNone(cat.resolve_image_model("elss", ""))


if __name__ == "__main__":
    unittest.main()
