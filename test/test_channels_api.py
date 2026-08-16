from __future__ import annotations

import os
import tempfile
import unittest
from datetime import datetime, timezone
from pathlib import Path
from unittest import mock

os.environ.setdefault("CHATGPT2API_AUTH_KEY", "test-auth")

from fastapi import FastAPI
from fastapi.testclient import TestClient

from api.channels import create_router
from api import system as system_api
from services.config import (
    ConfigStore,
    migrate_firefly_flat_keys_to_namespace,
    migrate_gptimage2_flat_keys_to_namespace,
    migrate_vivify_flat_keys_to_namespace,
)


NOW = datetime(2026, 8, 1, 12, 0, 0, tzinfo=timezone.utc)


class FireflyConfigMigrationTests(unittest.TestCase):
    def test_migrate_flat_keys_to_namespace_idempotent(self) -> None:
        raw = {
            "auth-key": "test-auth",
            "firefly_enabled": True,
            "firefly_poll_interval_sec": 5,
            "firefly_default_model": "firefly-nano-banana-pro",
            "firefly_video_enabled": False,
        }
        first, changed1 = migrate_firefly_flat_keys_to_namespace(raw, drop_flat=False)
        self.assertTrue(changed1)
        firefly = first.get("channels", {}).get("firefly")  # type: ignore[union-attr]
        self.assertIsInstance(firefly, dict)
        self.assertEqual(firefly.get("enabled"), True)
        self.assertEqual(firefly.get("poll_interval_sec"), 5)
        self.assertEqual(firefly.get("default_model"), "firefly-nano-banana-pro")
        # 旧键保留
        self.assertTrue(first.get("firefly_enabled"))
        self.assertEqual(first.get("firefly_poll_interval_sec"), 5)

        second, changed2 = migrate_firefly_flat_keys_to_namespace(first, drop_flat=False)
        self.assertFalse(changed2)
        self.assertEqual(second, first)

    def test_legacy_flat_keys_still_readable_via_config_store(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "config.json"
            path.write_text(
                '{"auth-key":"test-auth","firefly_enabled":true,'
                '"firefly_poll_interval_sec":7,"firefly_gen_timeout_sec":200}',
                encoding="utf-8",
            )
            store = ConfigStore(path)
            # 属性仍可读（旧键 / 新结构双读）
            self.assertTrue(store.firefly_enabled)
            self.assertEqual(store.firefly_poll_interval_sec, 7)
            self.assertEqual(store.firefly_gen_timeout_sec, 200)
            # 迁移后磁盘应有 channels.firefly
            nested = store.data.get("channels")
            self.assertIsInstance(nested, dict)
            firefly = nested.get("firefly")  # type: ignore[union-attr]
            self.assertIsInstance(firefly, dict)
            self.assertEqual(firefly.get("enabled"), True)
            self.assertEqual(firefly.get("poll_interval_sec"), 7)
            # 旧键仍在
            self.assertTrue(store.data.get("firefly_enabled"))

            # 幂等：再跑一次不改
            before = dict(store.data)
            changed = store.ensure_firefly_namespace_migrated()
            self.assertFalse(changed)
            self.assertEqual(store.data, before)

    def test_nested_value_takes_precedence_over_flat(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "config.json"
            path.write_text(
                '{"auth-key":"test-auth","firefly_enabled":false,'
                '"channels":{"firefly":{"enabled":true,"poll_interval_sec":9}}}',
                encoding="utf-8",
            )
            store = ConfigStore(path)
            self.assertTrue(store.firefly_enabled)
            self.assertEqual(store.firefly_poll_interval_sec, 9)


class VivifyConfigMigrationTests(unittest.TestCase):
    def test_migrate_flat_keys_to_namespace_idempotent(self) -> None:
        raw = {
            "auth-key": "test-auth",
            "vivify_enabled": True,
            "vivify_base_url": "https://vivify.example",
            "vivify_default_model": "vivify-gpt-image-2",
        }
        first, changed1 = migrate_vivify_flat_keys_to_namespace(raw, drop_flat=False)
        self.assertTrue(changed1)
        vivify = first.get("channels", {}).get("vivify")  # type: ignore[union-attr]
        self.assertIsInstance(vivify, dict)
        self.assertEqual(vivify.get("enabled"), True)
        self.assertEqual(vivify.get("base_url"), "https://vivify.example")
        self.assertEqual(vivify.get("default_model"), "vivify-gpt-image-2")
        # 旧键保留
        self.assertTrue(first.get("vivify_enabled"))

        second, changed2 = migrate_vivify_flat_keys_to_namespace(first, drop_flat=False)
        self.assertFalse(changed2)
        self.assertEqual(second, first)

    def test_legacy_flat_keys_still_readable_via_config_store(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "config.json"
            path.write_text(
                '{"auth-key":"test-auth","vivify_enabled":true,'
                '"vivify_base_url":"https://flat.example","vivify_credits_ttl_minutes":45}',
                encoding="utf-8",
            )
            store = ConfigStore(path)
            self.assertTrue(store.vivify_enabled)
            self.assertEqual(store.vivify_base_url, "https://flat.example")
            self.assertEqual(store.vivify_credits_ttl_minutes, 45)
            # 显式触发迁移（幂等），nested 应出现 channels.vivify
            store.ensure_vivify_namespace_migrated()
            nested = store.data.get("channels")
            self.assertIsInstance(nested, dict)
            vivify = nested.get("vivify")  # type: ignore[union-attr]
            self.assertIsInstance(vivify, dict)
            self.assertEqual(vivify.get("base_url"), "https://flat.example")
            # 旧键仍在
            self.assertTrue(store.data.get("vivify_enabled"))

    def test_nested_value_takes_precedence_over_flat(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "config.json"
            path.write_text(
                '{"auth-key":"test-auth","vivify_base_url":"https://flat.example",'
                '"channels":{"vivify":{"base_url":"https://nested.example"}}}',
                encoding="utf-8",
            )
            store = ConfigStore(path)
            self.assertEqual(store.vivify_base_url, "https://nested.example")


class Gptimage2ConfigMigrationTests(unittest.TestCase):
    def test_update_persists_enabled_and_namespace_mirror(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "config.json"
            path.write_text('{"auth-key":"test-auth"}', encoding="utf-8")
            store = ConfigStore(path)

            store.update({
                "gptimage2_enabled": True,
                "gptimage2_base_url": "https://gptimage2.example",
            })

            self.assertTrue(store.gptimage2_enabled)
            self.assertEqual(store.gptimage2_base_url, "https://gptimage2.example")
            self.assertEqual(store.get()["gptimage2_enabled"], True)
            channels = store.data.get("channels")
            self.assertIsInstance(channels, dict)
            gptimage2 = channels.get("gptimage2")  # type: ignore[union-attr]
            self.assertIsInstance(gptimage2, dict)
            self.assertEqual(gptimage2.get("enabled"), True)
            self.assertEqual(gptimage2.get("base_url"), "https://gptimage2.example")

    def test_migrate_flat_keys_to_namespace_idempotent(self) -> None:
        first, changed = migrate_gptimage2_flat_keys_to_namespace({
            "auth-key": "test-auth",
            "gptimage2_enabled": True,
        })
        self.assertTrue(changed)
        self.assertTrue(first["channels"]["gptimage2"]["enabled"])  # type: ignore[index]
        second, changed_again = migrate_gptimage2_flat_keys_to_namespace(first)
        self.assertFalse(changed_again)
        self.assertEqual(second, first)


class IglyConfigTests(unittest.TestCase):
    """P2-4：igly_base_url 读 channels.igly.base_url，env 覆盖，默认 https://igly.ai。"""

    def test_default_base_url(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "config.json"
            path.write_text('{"auth-key":"test-auth"}', encoding="utf-8")
            store = ConfigStore(path)
            self.assertEqual(store.igly_base_url, "https://igly.ai")

    def test_nested_value_taken(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "config.json"
            path.write_text(
                '{"auth-key":"test-auth","channels":{"igly":{"base_url":"https://igly.example"}}}',
                encoding="utf-8",
            )
            store = ConfigStore(path)
            self.assertEqual(store.igly_base_url, "https://igly.example")

    def test_env_override(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "config.json"
            path.write_text('{"auth-key":"test-auth"}', encoding="utf-8")
            store = ConfigStore(path)
            with mock.patch.dict(os.environ, {"CHATGPT2API_IGLY_BASE_URL": "https://igly-env.example"}):
                self.assertEqual(store.igly_base_url, "https://igly-env.example")


class SystemSettingsApiTests(unittest.TestCase):
    def test_settings_route_forwards_gptimage2_fields(self) -> None:
        app = FastAPI()
        app.include_router(system_api.create_router("test"))
        client = TestClient(app)
        updated = {"gptimage2_enabled": True, "channels": {"gptimage2": {"enabled": True}}}
        with (
            mock.patch("api.system.require_admin", return_value={"role": "admin"}),
            mock.patch("api.system.config.update", return_value=updated) as update,
        ):
            response = client.post(
                "/api/settings",
                json={"gptimage2_enabled": True},
                headers={"Authorization": "Bearer test-auth"},
            )
        self.assertEqual(response.status_code, 200)
        update.assert_called_once_with({"gptimage2_enabled": True})
        self.assertTrue(response.json()["config"]["gptimage2_enabled"])


class ChannelsApiTests(unittest.TestCase):
    def setUp(self) -> None:
        self.accounts = [
            {
                "access_token": "cg-1",
                "source_type": "web",
                "status": "正常",
                "quota": 5,
                "last_remote_checked_at": NOW.isoformat(),
            },
            {
                "access_token": "cg-2",
                "source_type": "oauth",
                "status": "正常",
                "quota": 3,
                # 未新鲜：不计入 healthy
            },
            {
                "access_token": "ff-1",
                "source_type": "firefly",
                "status": "正常",
                "quota": 100,
                "credits": {"total": 1000, "used": 200, "available": 800},
                "last_remote_checked_at": NOW.isoformat(),
            },
            {
                "access_token": "ff-2",
                "source_type": "firefly",
                "status": "异常",
                "quota": 0,
                "credits": {"total": 500, "available": 100},
            },
        ]

        self.list_patch = mock.patch(
            "services.channels.descriptors.account_service.list_accounts",
            return_value=self.accounts,
        )
        self.list_patch.start()
        self.addCleanup(self.list_patch.stop)

        self.freshness_patch = mock.patch(
            "services.channels.descriptors.AccountService._pool_health_freshness_seconds",
            return_value=300,
        )
        self.freshness_patch.start()
        self.addCleanup(self.freshness_patch.stop)

        self.clock_patch = mock.patch(
            "services.channels.descriptors.datetime",
            wraps=datetime,
        )
        clock = self.clock_patch.start()
        clock.now.return_value = NOW
        self.addCleanup(self.clock_patch.stop)

        self.auth_patch = mock.patch(
            "api.channels.require_identity",
            return_value={"id": "admin", "role": "admin", "name": "管理员"},
        )
        self.auth_patch.start()
        self.addCleanup(self.auth_patch.stop)

        # firefly enabled：patch ConfigStore 类属性（实例 property 无 setter）
        self.enabled_patch = mock.patch(
            "services.config.ConfigStore.firefly_enabled",
            new_callable=mock.PropertyMock,
            return_value=True,
        )
        self.enabled_patch.start()
        self.addCleanup(self.enabled_patch.stop)

        app = FastAPI()
        app.include_router(create_router())
        self.client = TestClient(app)
        self.headers = {"Authorization": "Bearer test-auth"}

    def test_list_channels_contains_chatgpt_and_firefly(self) -> None:
        resp = self.client.get("/api/channels", headers=self.headers)
        self.assertEqual(resp.status_code, 200)
        data = resp.json()
        self.assertIn("channels", data)
        by_id = {item["id"]: item for item in data["channels"]}
        self.assertIn("chatgpt", by_id)
        self.assertIn("firefly", by_id)

        chatgpt = by_id["chatgpt"]
        firefly = by_id["firefly"]

        for required in (
            "id",
            "name",
            "icon",
            "color",
            "is_default",
            "credential_type",
            "registerable",
            "capabilities",
            "enabled",
            "account_count",
            "healthy_count",
        ):
            self.assertIn(required, chatgpt)
            self.assertIn(required, firefly)

        self.assertTrue(chatgpt["is_default"])
        self.assertFalse(firefly["is_default"])
        self.assertEqual(chatgpt["credential_type"], "token")
        self.assertEqual(firefly["credential_type"], "cookie")
        self.assertTrue(chatgpt["registerable"])
        self.assertFalse(firefly["registerable"])
        self.assertEqual(chatgpt["account_count"], 2)
        self.assertEqual(chatgpt["healthy_count"], 1)
        self.assertEqual(firefly["account_count"], 2)
        self.assertEqual(firefly["healthy_count"], 1)
        self.assertIn("credits_total", firefly)
        # available 优先：800 + 100
        self.assertEqual(firefly["credits_total"], 900)
        self.assertNotIn("credits_total", chatgpt)

    def test_requires_identity(self) -> None:
        self.auth_patch.stop()
        with mock.patch(
            "api.channels.require_identity",
            side_effect=__import__("fastapi", fromlist=["HTTPException"]).HTTPException(
                status_code=401, detail={"error": "密钥无效或已失效，请重新登录"}
            ),
        ):
            # 重新挂路由避免缓存
            app = FastAPI()
            app.include_router(create_router())
            client = TestClient(app)
            resp = client.get("/api/channels", headers=self.headers)
            self.assertEqual(resp.status_code, 401)
        # 恢复 setUp 的 auth patch 供后续用例（若有）
        self.auth_patch = mock.patch(
            "api.channels.require_identity",
            return_value={"id": "admin", "role": "admin", "name": "管理员"},
        )
        self.auth_patch.start()
        self.addCleanup(self.auth_patch.stop)


if __name__ == "__main__":
    unittest.main()
