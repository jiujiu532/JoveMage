from __future__ import annotations

import os
import unittest
from types import SimpleNamespace
from unittest import mock

os.environ.setdefault("CHATGPT2API_AUTH_KEY", "test-auth")

from services.channels import catalog as channel_catalog  # noqa: E402
from services.protocol import openai_v1_models  # noqa: E402
from services.protocol import openai_v1_video_generations  # noqa: E402


class OpenAiV1ModelsTests(unittest.TestCase):
    def test_runtime_channel_models_keep_declared_owner(self) -> None:
        catalog = {
            "chat_models": [],
            "image_models": ["gpt-image-2", "firefly-nano-banana", "vivify-gpt-image-2"],
        }
        runtime = [
            ("firefly-nano-banana", "adobe-firefly"),
            ("vivify-gpt-image-2", "vivify"),
            ("gptimage2-gpt-image-2", "gptimage2"),
            ("firefly-sora2", "adobe-firefly"),
        ]
        with (
            mock.patch.object(openai_v1_models, "get_model_catalog", return_value=catalog),
            mock.patch.object(openai_v1_models, "runtime_models", side_effect=[runtime[:3], runtime[3:]]),
            mock.patch.object(openai_v1_models, "_append_upstream_models"),
            mock.patch.object(openai_v1_models, "_dynamic_image_models", return_value=[]),
        ):
            data = openai_v1_models.list_models()["data"]

        owners = {item["id"]: item["owned_by"] for item in data}
        self.assertEqual(owners["firefly-nano-banana"], "adobe-firefly")
        self.assertEqual(owners["vivify-gpt-image-2"], "vivify")
        self.assertEqual(owners["gptimage2-gpt-image-2"], "gptimage2")
        self.assertEqual(owners["firefly-sora2"], "adobe-firefly")
        self.assertEqual(sum(item["id"] == "firefly-nano-banana" for item in data), 1)


class ChannelVideoRoutingTests(unittest.TestCase):
    def test_disabled_legal_video_reaches_orchestrator_for_503(self) -> None:
        def disabled_orchestrator(_request):
            raise openai_v1_video_generations.ImageGenerationError(
                "firefly video channel is disabled",
                status_code=503,
                error_type="server_error",
                code="no_available_account",
            )
            yield  # pragma: no cover

        channel = SimpleNamespace(id="firefly")
        with (
            mock.patch.object(openai_v1_video_generations, "channel_for_model", return_value="firefly"),
            mock.patch.object(openai_v1_video_generations, "get_channel", return_value=channel),
            mock.patch.object(openai_v1_video_generations, "get_video_orchestrator", return_value=disabled_orchestrator),
            mock.patch.object(openai_v1_video_generations, "collect_image_outputs", side_effect=lambda outputs: list(outputs)),
        ):
            with self.assertRaises(openai_v1_video_generations.ImageGenerationError) as raised:
                openai_v1_video_generations.handle({"prompt": "x", "model": "firefly-sora2"})
        self.assertEqual(raised.exception.status_code, 503)
        self.assertEqual(raised.exception.code, "no_available_account")

    def test_unknown_video_model_remains_400(self) -> None:
        with (
            mock.patch.object(openai_v1_video_generations, "channel_for_model", return_value="unknown"),
            mock.patch.object(openai_v1_video_generations, "get_channel", return_value=None),
            mock.patch.object(openai_v1_video_generations, "get_video_orchestrator", return_value=None),
        ):
            with self.assertRaises(openai_v1_video_generations.ImageGenerationError) as raised:
                openai_v1_video_generations.handle({"prompt": "x", "model": "unknown-video"})
        self.assertEqual(raised.exception.status_code, 400)
        self.assertEqual(raised.exception.code, "unsupported_model")

    def test_video_only_channel_still_lists_runtime_models(self) -> None:
        entry = SimpleNamespace(
            id="firefly",
            is_default=False,
            enabled=False,
            capabilities=["image", "video"],
            video_model_provider="test.provider:list_video_models",
            owner="adobe-firefly",
        )
        account = {"source_type": "firefly", "status": "正常"}
        with (
            mock.patch.object(channel_catalog, "list_channel_entries", return_value=[entry]),
            mock.patch.object(channel_catalog.account_service, "list_accounts", return_value=[account]),
            mock.patch.object(channel_catalog.account_service, "_normalize_source_type", return_value="firefly"),
            mock.patch.object(channel_catalog.account_service, "_is_image_account_available", return_value=True),
            mock.patch.object(channel_catalog, "_provider_callable", return_value=lambda: ["sora2"]),
        ):
            self.assertEqual(channel_catalog.runtime_models("video"), [("firefly-sora2", "adobe-firefly")])


if __name__ == "__main__":
    unittest.main()
