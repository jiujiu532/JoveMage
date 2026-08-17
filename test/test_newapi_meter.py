"""new-api 计量器（ELSS/ToksHub）单测：cost / balance / min_cost / exhausted 识别。"""

from __future__ import annotations

import os
import unittest

os.environ.setdefault("CHATGPT2API_AUTH_KEY", "test-auth")

from services.backends import newapi_errors as ne  # noqa: E402
from services.backends import newapi_meter as nm  # noqa: E402
from services.channels.registry import get_meter  # noqa: E402


class _Req:
    def __init__(self, model: object) -> None:
        self.model = model


class NewApiMeterTests(unittest.TestCase):
    def test_cost_of_known_model(self) -> None:
        self.assertEqual(nm.elss_meter.cost_of(_Req("gpt-image-2")), 2)
        self.assertEqual(nm.tokshub_meter.cost_of(_Req("gpt-image-2")), 19)

    def test_cost_of_channel_prefixed(self) -> None:
        self.assertEqual(nm.elss_meter.cost_of(_Req("elss-gpt-image-2")), 2)
        self.assertEqual(nm.tokshub_meter.cost_of(_Req("tokshub-gpt-image-2")), 19)

    def test_cost_of_unknown_model_uses_default(self) -> None:
        # 未知模型回落 default_price_usd：elss $0.02=2¢ / tokshub $0.19=19¢
        self.assertEqual(nm.elss_meter.cost_of(_Req("mystery-model")), 2)
        self.assertEqual(nm.tokshub_meter.cost_of(_Req("mystery-model")), 19)

    def test_cost_of_empty_model_uses_default(self) -> None:
        # 空模型回落渠道默认模型（elss 默认 gpt-image-2 → 2¢；tokshub → 19¢）
        self.assertEqual(nm.elss_meter.cost_of(_Req("")), 2)
        self.assertEqual(nm.tokshub_meter.cost_of(_Req("")), 19)

    def test_balance_of(self) -> None:
        self.assertEqual(nm.elss_meter.balance_of({"remaining_credits": 100}), 100)
        self.assertEqual(nm.elss_meter.balance_of({"credits": {"available": 50}}), 50)
        self.assertIsNone(nm.elss_meter.balance_of({}))

    def test_min_cost(self) -> None:
        self.assertEqual(nm.elss_meter.min_cost(), 2)
        self.assertEqual(nm.tokshub_meter.min_cost(), 2)

    def test_is_exhausted_error(self) -> None:
        self.assertTrue(nm.elss_meter.is_exhausted_error(ne.NewApiCreditsExhausted("x")))
        self.assertFalse(nm.elss_meter.is_exhausted_error(ValueError("x")))

    def test_registered_instances(self) -> None:
        self.assertIs(get_meter("elss"), nm.elss_meter)
        self.assertIs(get_meter("tokshub"), nm.tokshub_meter)


if __name__ == "__main__":
    unittest.main()
