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
        # 像素 size 推断优先于 quality 别名，避免 high 把 4K 压成 2K
        four_k = resolve_vivify_image_model(
            "vivify-gpt-image-2",
            size="3840x2160",
            quality="high",
        )
        assert four_k is not None
        self.assertEqual(four_k["resolution"], "4K")
        self.assertEqual(four_k["credits"], 16)

        # 无像素 size 时 quality 才作为别名
        high_only = resolve_vivify_image_model(
            "vivify-gpt-image-2",
            quality="high",
        )
        assert high_only is not None
        self.assertEqual(high_only["resolution"], "2K")
        self.assertEqual(high_only["credits"], 10)

    def test_explicit_resolution_field(self) -> None:
        resolved = resolve_vivify_image_model(
            "vivify-gpt-image-2",
            size="16:9",
            quality="low",
            resolution="4K",
        )
        assert resolved is not None
        self.assertEqual(resolved["resolution"], "4K")
        self.assertEqual(resolved["size"], "16:9")
        self.assertEqual(resolved["credits"], 16)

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
        # gptimage2.ai 现为独立 api_key 渠道（与已废弃的 gptimage2.im 无关）
        self.assertIn("gptimage2", ids)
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


class VivifyPerfStageTests(unittest.TestCase):
    def test_execute_reports_timeline_metric_keys(self) -> None:
        from unittest.mock import MagicMock, patch

        from services.protocol import vivify_orchestration as vo
        from services.protocol.conversation_types import ConversationRequest

        stages: list[tuple[str, dict]] = []

        def capture_stage(request, event, **data):
            stages.append((event, dict(data)))

        request = ConversationRequest(
            model="vivify-gpt-image-2",
            prompt="a cat",
            n=1,
            size="1024x1024",
            quality="auto",
            response_format="b64_json",
            call_id="call-test",
            trace_image_perf=True,
        )
        account = {
            "email": "a@example.com",
            "session_token": "sess",
            "proxy": "",
            "remaining_credits": 12,
        }

        tiny_png = (
            b"\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01"
            b"\x08\x02\x00\x00\x00\x90wS\xde\x00\x00\x00\x0cIDATx\x9cc\xf8\x0f\x00"
            b"\x01\x01\x01\x00\x18\xdd\x8d\xb4\x00\x00\x00\x00IEND\xaeB`\x82"
        )

        with (
            patch.object(vo, "_monitor_image_stage", side_effect=capture_stage),
            patch.object(vo, "resolve_account_session", return_value="sess"),
            patch.object(vo, "_persist_session_if_changed"),
            patch.object(
                vo,
                "vivify_submit",
                return_value={"id": "task-1", "status": "pending"},
            ),
            patch.object(
                vo,
                "vivify_wait_task",
                return_value={
                    "id": "task-1",
                    "status": "success",
                    "resultUrls": ["https://cdn.example/a.png"],
                },
            ),
            patch.object(vo, "extract_image_urls", return_value=["https://cdn.example/a.png"]),
            patch.object(vo, "vivify_fetch_bytes", return_value=tiny_png),
            patch.object(vo, "_refresh_account_credits"),
            patch.object(vo, "_cfg", side_effect=lambda name, default=None: {
                "vivify_enabled": True,
                "vivify_retry_max_attempts": 1,
                "vivify_base_url": "https://vivify.video",
                "vivify_poll_interval_sec": 0.01,
                "vivify_gen_timeout_sec": 5,
            }.get(name, default)),
            patch.object(vo.account_service, "get_available_access_token", return_value="tok"),
            patch.object(vo.account_service, "get_account", return_value=account),
            patch.object(vo.account_service, "mark_image_result"),
            patch.object(vo.account_service, "release_image_slot"),
            patch.object(vo, "is_channel_open", return_value=False),
            patch.object(vo, "record_channel_success"),
            patch.object(vo, "channel_usage_service", MagicMock()),
        ):
            outputs = vo._generate_single_image_vivify(request, 1, 1)

        self.assertEqual(len(outputs), 1)
        self.assertEqual(outputs[0].kind, "result")

        event_names = [name for name, _ in stages]
        for expected in (
            "image_getting_account",
            "image_account_lookup",
            "image_preparing_conversation",
            "image_starting_generation",
            "image_stream_resolve_start",
            "image_resolve_done",
            "image_download_done",
            "image_single_done",
        ):
            self.assertIn(expected, event_names)

        metric_keys: set[str] = set()
        for _, data in stages:
            metric_keys.update(k for k in data if str(k).endswith("_ms"))
        for key in (
            "account_wait_ms",
            "prepare_conversation_ms",
            "generation_start_ms",
            "resolve_ms",
            "download_ms",
            "total_ms",
        ):
            self.assertIn(key, metric_keys, msg=f"missing metric {key} in {metric_keys}")


if __name__ == "__main__":
    unittest.main()
