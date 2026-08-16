from __future__ import annotations

import os
import unittest

os.environ.setdefault("CHATGPT2API_AUTH_KEY", "test-auth")

from services.backends.gptimage2_catalog import (  # noqa: E402
    list_gptimage2_models,
    normalize_model,
    resolve_gptimage2_image_model,
)
from services.backends.gptimage2_constants import (  # noqa: E402
    CREDIT_COST,
    INITIAL_CREDITS,
    MODEL_GPT_IMAGE_2,
    MODEL_GPT_IMAGE_2_4K,
    MODEL_GPT_IMAGE_2_THINKING,
)
from services.backends.gptimage2_meter import gptimage2_meter  # noqa: E402
from services.backends.gptimage2_payloads import (  # noqa: E402
    build_text2image_payload,
    payload_from_resolved,
)
from services.channels.registry import channel_for_model, get_channel  # noqa: E402


class Gptimage2CatalogTests(unittest.TestCase):
    def test_three_models_exposed(self) -> None:
        models = list_gptimage2_models()
        self.assertEqual(
            models,
            [MODEL_GPT_IMAGE_2, MODEL_GPT_IMAGE_2_THINKING, MODEL_GPT_IMAGE_2_4K],
        )

    def test_resolve_credits_constant_10(self) -> None:
        for mid in list_gptimage2_models():
            resolved = resolve_gptimage2_image_model(mid)
            assert resolved is not None
            self.assertEqual(resolved["credits"], CREDIT_COST)
            self.assertEqual(resolved["credits"], 10)

    def test_resolve_flags(self) -> None:
        base = resolve_gptimage2_image_model(MODEL_GPT_IMAGE_2)
        thinking = resolve_gptimage2_image_model(MODEL_GPT_IMAGE_2_THINKING)
        four_k = resolve_gptimage2_image_model(MODEL_GPT_IMAGE_2_4K)
        assert base and thinking and four_k
        self.assertFalse(base["thinking"])
        self.assertFalse(base["upscale_4k"])
        self.assertTrue(thinking["thinking"])
        self.assertTrue(four_k["upscale_4k"])

    def test_unknown_model_returns_none(self) -> None:
        self.assertIsNone(resolve_gptimage2_image_model("dall-e-3"))
        self.assertIsNone(resolve_gptimage2_image_model("vivify-gpt-image-2"))

    def test_normalize_aliases(self) -> None:
        self.assertEqual(normalize_model("gptimage2-gpt-image-2"), MODEL_GPT_IMAGE_2)
        self.assertEqual(normalize_model("gpt-image-2"), MODEL_GPT_IMAGE_2)


class Gptimage2PayloadTests(unittest.TestCase):
    def test_text2image_payload(self) -> None:
        body = build_text2image_payload(prompt="a cat", ratio="1:1")
        self.assertEqual(body["prompt"], "a cat")
        self.assertEqual(body["mode"], "text-to-image")
        self.assertEqual(body["ratio"], "1:1")
        self.assertEqual(body["count"], 1)
        self.assertNotIn("thinking", body)

    def test_thinking_flag(self) -> None:
        body = build_text2image_payload(prompt="x", thinking=True)
        self.assertTrue(body["thinking"])

    def test_payload_from_resolved(self) -> None:
        resolved = resolve_gptimage2_image_model(MODEL_GPT_IMAGE_2_4K)
        assert resolved is not None
        body = payload_from_resolved(resolved, prompt="y")
        self.assertEqual(body["upscale"], "4k")


class Gptimage2MeterTests(unittest.TestCase):
    def test_min_cost_10(self) -> None:
        self.assertEqual(gptimage2_meter.min_cost(), 10)

    def test_cost_of(self) -> None:
        class _Req:
            model = MODEL_GPT_IMAGE_2
            size = None
            quality = None

        self.assertEqual(gptimage2_meter.cost_of(_Req()), 10)

    def test_balance_of(self) -> None:
        self.assertEqual(gptimage2_meter.balance_of({"remaining_credits": 10}), 10)
        self.assertEqual(gptimage2_meter.balance_of({"credits": {"remaining": 5}}), 5)
        self.assertIsNone(gptimage2_meter.balance_of({}))

    def test_can_afford(self) -> None:
        self.assertTrue(gptimage2_meter.can_afford({"remaining_credits": 10}, 10))
        self.assertFalse(gptimage2_meter.can_afford({"remaining_credits": 9}, 10))
        # 费用/余额未知 → 放行（退回现状）
        self.assertTrue(gptimage2_meter.can_afford({}, None))


class Gptimage2RoutingTests(unittest.TestCase):
    def test_registry_entry(self) -> None:
        entry = get_channel("gptimage2")
        self.assertIsNotNone(entry)
        assert entry is not None
        self.assertTrue(entry.registerable)
        self.assertEqual(entry.meter_kind, "credits")
        # 显示列展示 cookie（credential_field 仍 api_key，生图主凭证）
        self.assertEqual(entry.credential_type, "cookie")
        self.assertEqual(entry.credential_field, "api_key")
        self.assertEqual(entry.image_families, ("gpt-image",))

    def test_model_prefix_routing(self) -> None:
        self.assertEqual(channel_for_model("gptimage2-gpt-image-2"), "gptimage2")
        self.assertEqual(channel_for_model("GPTIMAGE2-GPT-IMAGE-2-4K"), "gptimage2")
        self.assertEqual(channel_for_model("vivify-gpt-image-2"), "vivify")
        self.assertEqual(channel_for_model("gpt-image-2"), "chatgpt")

    def test_initial_credits(self) -> None:
        self.assertEqual(INITIAL_CREDITS, 10)


if __name__ == "__main__":
    unittest.main()
