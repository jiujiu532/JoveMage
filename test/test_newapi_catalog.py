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
        # 空模型 → 回落渠道默认模型（不再返回 None）
        default = cat.resolve_newapi_image_model("elss", "")
        self.assertIsNotNone(default)
        self.assertEqual(default["model"], "gpt-image-2")
        self.assertEqual(default["upstream_model"], "gpt-image-2")
        self.assertEqual(default["channel_model"], "elss-gpt-image-2")
        self.assertEqual(default["price_cents"], 2)

    def test_resolve_image_model_compat(self) -> None:
        # 旧名兼容：返回同形状（含 upstream_model / cost_cents）
        resolved = cat.resolve_image_model("tokshub", "gpt-image-2")
        self.assertEqual(resolved["upstream_model"], "gpt-image-2")
        self.assertEqual(resolved["cost_cents"], 19)


class NewApiDefaultModelTests(unittest.TestCase):
    """channels.<id>.default_model / upstream_model 不得是死设置。"""

    def _side_effect(self, mapping: dict[tuple[str, str], object]):
        def _get(cid, key, default=None):
            return mapping.get((str(cid or "").strip().lower(), str(key or "").strip()), default)

        return _get

    def test_default_model_resolves_empty_request(self) -> None:
        # 未配 default_model → 内置 gpt-image-2
        resolved = cat.resolve_newapi_image_model("elss", "")
        self.assertEqual(resolved["model"], "gpt-image-2")
        self.assertEqual(resolved["upstream_model"], "gpt-image-2")
        self.assertEqual(resolved["price_cents"], 2)

    def test_default_model_config_controls_empty_and_default(self) -> None:
        with mock.patch.object(
            config,
            "channel_config_value",
            side_effect=self._side_effect({("elss", "default_model"): "dall-e-3"}),
        ):
            resolved = cat.resolve_newapi_image_model("elss", "")
            self.assertEqual(resolved["model"], "dall-e-3")
            self.assertEqual(resolved["upstream_model"], "dall-e-3")
            self.assertEqual(resolved["channel_model"], "elss-dall-e-3")
            # 请求默认模型同样命中默认
            resolved2 = cat.resolve_newapi_image_model("elss", "elss-dall-e-3")
            self.assertEqual(resolved2["upstream_model"], "dall-e-3")

    def test_upstream_override_only_for_default_equivalent_request(self) -> None:
        with mock.patch.object(
            config,
            "channel_config_value",
            side_effect=self._side_effect(
                {
                    ("elss", "default_model"): "gpt-image-2",
                    ("elss", "upstream_model"): "gpt-image-2-v2",
                }
            ),
        ):
            # 默认请求 → 上游覆盖，价格/前缀仍按公开模型
            resolved = cat.resolve_newapi_image_model("elss", "elss-gpt-image-2")
            self.assertEqual(resolved["upstream_model"], "gpt-image-2-v2")
            self.assertEqual(resolved["model"], "gpt-image-2")
            self.assertEqual(resolved["channel_model"], "elss-gpt-image-2")
            self.assertEqual(resolved["price_cents"], 2)
            self.assertEqual(resolved["cost_cents"], 2)
            # 等价：裸模型请求
            resolved2 = cat.resolve_newapi_image_model("elss", "gpt-image-2")
            self.assertEqual(resolved2["upstream_model"], "gpt-image-2-v2")
            # 空模型等价默认
            resolved3 = cat.resolve_newapi_image_model("elss", "")
            self.assertEqual(resolved3["upstream_model"], "gpt-image-2-v2")
            # 显式非默认模型 → 原样上游，不覆盖
            resolved4 = cat.resolve_newapi_image_model("elss", "elss-dall-e-3")
            self.assertEqual(resolved4["upstream_model"], "dall-e-3")
            self.assertEqual(resolved4["price_cents"], 4)

    def test_upstream_model_prefixed_stripped(self) -> None:
        with mock.patch.object(
            config,
            "channel_config_value",
            side_effect=self._side_effect(
                {
                    ("elss", "default_model"): "elss-gpt-image-2",
                    ("elss", "upstream_model"): "elss-gpt-image-2-v2",
                }
            ),
        ):
            resolved = cat.resolve_newapi_image_model("elss", "elss-gpt-image-2")
            self.assertEqual(resolved["upstream_model"], "gpt-image-2-v2")
            self.assertEqual(resolved["model"], "gpt-image-2")

    def test_list_models_includes_default_model(self) -> None:
        with mock.patch.object(
            config,
            "channel_config_value",
            side_effect=self._side_effect({("elss", "default_model"): "custom-model"}),
        ):
            listed = cat.list_newapi_image_models("elss")
        self.assertIn("custom-model", listed)
        # 未配置时不重复内置默认
        self.assertEqual(cat.list_newapi_image_models("elss"), list(cat._DEFAULT_MODELS))


class NewApiFamilyGuardTests(unittest.TestCase):
    """显式请求防误投：明显文本模型（gpt-4o 等）不送 Images API；
    未知模型放行（可能是平台私有图片模型），用户显式定价/配置的模型放行。"""

    def _side_effect(self, mapping: dict[tuple[str, str], object]):
        def _get(cid, key, default=None):
            return mapping.get((str(cid or "").strip().lower(), str(key or "").strip()), default)

        return _get

    def test_text_model_rejected(self) -> None:
        self.assertIsNone(cat.resolve_newapi_image_model("elss", "elss-gpt-4o"))
        self.assertIsNone(cat.resolve_newapi_image_model("tokshub", "tokshub-gpt-4o"))
        self.assertIsNone(cat.resolve_newapi_image_model("elss", "elss-gpt-5"))

    def test_unknown_platform_model_still_allowed(self) -> None:
        # 非文本前缀的未知模型不误伤：价格回落 default_price_usd
        resolved = cat.resolve_newapi_image_model("elss", "elss-some-image-xyz")
        self.assertIsNotNone(resolved)
        self.assertEqual(resolved["model"], "some-image-xyz")
        self.assertEqual(resolved["price_cents"], 2)
        self.assertEqual(
            cat.resolve_newapi_image_model("tokshub", "tokshub-some-image-xyz")["price_cents"], 19
        )

    def test_image_families_accepted(self) -> None:
        self.assertEqual(
            cat.resolve_newapi_image_model("elss", "elss-gpt-image-2")["model"], "gpt-image-2"
        )
        self.assertEqual(cat.resolve_newapi_image_model("elss", "elss-dall-e-3")["model"], "dall-e-3")
        self.assertEqual(
            cat.resolve_newapi_image_model("tokshub", "tokshub-dall-e-2")["model"], "dall-e-2"
        )

    def test_user_priced_non_image_model_accepted(self) -> None:
        # 用户给自定义模型定价 → 显式配置，允许投递
        with mock.patch.object(
            config,
            "channel_config_value",
            side_effect=self._side_effect({("elss", "model_prices"): {"my-painter": 5}}),
        ):
            resolved = cat.resolve_newapi_image_model("elss", "elss-my-painter")
        self.assertEqual(resolved["model"], "my-painter")
        self.assertEqual(resolved["price_cents"], 500)

    def test_default_model_non_image_accepted(self) -> None:
        with mock.patch.object(
            config,
            "channel_config_value",
            side_effect=self._side_effect({("elss", "default_model"): "my-default"}),
        ):
            resolved = cat.resolve_newapi_image_model("elss", "elss-my-default")
        self.assertEqual(resolved["model"], "my-default")

    def test_upstream_model_non_image_accepted(self) -> None:
        with mock.patch.object(
            config,
            "channel_config_value",
            side_effect=self._side_effect({("elss", "upstream_model"): "my-upstream"}),
        ):
            resolved = cat.resolve_newapi_image_model("elss", "elss-my-upstream")
        self.assertEqual(resolved["upstream_model"], "my-upstream")

    def test_empty_model_still_falls_back_default(self) -> None:
        # 校验只约束显式请求；空模型仍回落渠道默认
        self.assertEqual(cat.resolve_newapi_image_model("elss", "")["model"], "gpt-image-2")


if __name__ == "__main__":
    unittest.main()
