from __future__ import annotations

import os
import unittest

os.environ.setdefault("CHATGPT2API_AUTH_KEY", "test-auth")

from services.backends.vivify_catalog import (
    credits_for_resolution,
    map_resolution,
    map_size,
    resolve_vivify_image_model,
)
from services.backends.vivify_payloads import (
    build_image2image_payload,
    build_text2image_payload,
    estimate_credits,
)
from services.channels import channel_for_model, get_channel, list_channel_entries


class VivifyCatalogTests(unittest.TestCase):
    def test_resolve_default_model(self) -> None:
        resolved = resolve_vivify_image_model("vivify-gpt-image-2")
        self.assertIsNotNone(resolved)
        assert resolved is not None
        self.assertEqual(resolved["upstream_model"], "gpt-image-2")
        self.assertEqual(resolved["resolution"], "1K")
        self.assertEqual(resolved["credits"], 6)

    def test_quality_maps_to_resolution(self) -> None:
        high = resolve_vivify_image_model("vivify-gpt-image-2", quality="high")
        assert high is not None
        self.assertEqual(high["resolution"], "2K")
        self.assertEqual(high["credits"], 10)

    def test_size_pixels_map_to_resolution_when_quality_auto(self) -> None:
        two_k = resolve_vivify_image_model("vivify-gpt-image-2", size="2048x2048", quality="auto")
        assert two_k is not None
        self.assertEqual(two_k["resolution"], "2K")
        self.assertEqual(two_k["credits"], 10)
        four_k = resolve_vivify_image_model("vivify-gpt-image-2", size="3840x2160", quality="auto")
        assert four_k is not None
        self.assertEqual(four_k["resolution"], "4K")
        self.assertEqual(four_k["credits"], 16)

    def test_explicit_quality_overrides_size_resolution(self) -> None:
        # quality=high 强制 2K，即使 size 是 1K 像素
        resolved = resolve_vivify_image_model(
            "vivify-gpt-image-2",
            size="1024x1024",
            quality="high",
        )
        assert resolved is not None
        self.assertEqual(resolved["resolution"], "2K")
        self.assertEqual(resolved["credits"], 10)

    def test_credits_table(self) -> None:
        self.assertEqual(credits_for_resolution("1K"), 6)
        self.assertEqual(credits_for_resolution("2K"), 10)
        self.assertEqual(credits_for_resolution("4K", 2), 32)
        self.assertEqual(estimate_credits("1K", 2), 12)

    def test_map_size_pixels(self) -> None:
        self.assertEqual(map_size("1024x1024"), "1:1")
        self.assertEqual(map_size("1792x1024"), "16:9")
        self.assertEqual(map_resolution("high"), "2K")

    def test_payload_aspect_ratio(self) -> None:
        body = build_text2image_payload(prompt="a cat", size="16:9", resolution="1K")
        self.assertEqual(body["provider"], "kie")
        self.assertEqual(body["options"]["aspect_ratio"], "16:9")
        self.assertEqual(body["options"]["resolution"], "1K")
        self.assertEqual(body["credits"], 6)

    def test_image2image_uses_image_input(self) -> None:
        body = build_image2image_payload(
            prompt="edit",
            image_urls=["https://example.com/a.png"],
            resolution="1K",
        )
        self.assertEqual(body["scene"], "image-to-image")
        self.assertEqual(body["options"]["image_input"], ["https://example.com/a.png"])


class VivifyChannelRoutingTests(unittest.TestCase):
    def test_registry_has_vivify(self) -> None:
        ids = [c.id for c in list_channel_entries()]
        self.assertIn("vivify", ids)
        self.assertNotIn("gptimage2", ids)
        entry = get_channel("vivify")
        self.assertIsNotNone(entry)
        assert entry is not None
        self.assertTrue(entry.registerable)
        self.assertEqual(entry.meter_kind, "credits")

    def test_model_prefix_routing(self) -> None:
        self.assertEqual(channel_for_model("vivify-gpt-image-2"), "vivify")
        self.assertEqual(channel_for_model("VIVIFY-GPT-IMAGE-2"), "vivify")
        self.assertEqual(channel_for_model("gpt-image-2"), "chatgpt")


class VivifyCreditsRefreshTests(unittest.TestCase):
    def test_refresh_writes_remote_credits(self) -> None:
        from unittest.mock import patch

        from services.protocol import vivify_orchestration as vo

        account = {
            "email": "a@example.com",
            "remaining_credits": 12,
            "credits": {"remaining": 12, "available": 12},
        }
        updates: list[dict] = []

        def fake_update(_token: str, payload: dict, quiet: bool = False) -> dict:
            updates.append(dict(payload))
            account.update(payload)
            return dict(account)

        with (
            patch.object(vo, "vivify_get_credits", return_value=6) as get_credits,
            patch.object(vo.account_service, "update_account", side_effect=fake_update) as update_account,
        ):
            vo._refresh_account_credits(
                "tok",
                account,
                session_token="sess",
                base_url="https://vivify.video",
                proxy=None,
                estimated_cost=6,
            )

        get_credits.assert_called_once()
        update_account.assert_called_once()
        self.assertEqual(updates[0]["remaining_credits"], 6)
        self.assertEqual(updates[0]["credits"]["available"], 6)
        self.assertEqual(account["remaining_credits"], 6)

    def test_refresh_falls_back_to_estimated_cost(self) -> None:
        from unittest.mock import patch

        from services.protocol import vivify_orchestration as vo

        account = {
            "email": "a@example.com",
            "remaining_credits": 12,
            "credits": {"remaining": 12, "available": 12},
        }
        updates: list[dict] = []

        def fake_update(_token: str, payload: dict, quiet: bool = False) -> dict:
            updates.append(dict(payload))
            account.update(payload)
            return dict(account)

        with (
            patch.object(vo, "vivify_get_credits", side_effect=RuntimeError("net")),
            patch.object(vo.account_service, "update_account", side_effect=fake_update),
        ):
            vo._refresh_account_credits(
                "tok",
                account,
                session_token="sess",
                base_url="https://vivify.video",
                proxy=None,
                estimated_cost=6,
            )

        self.assertEqual(updates[0]["remaining_credits"], 6)
        self.assertEqual(account["credits"]["available"], 6)


if __name__ == "__main__":
    unittest.main()
