# -*- coding: utf-8 -*-
"""用户密钥渠道白名单（M1-M3）回归测试。"""
from __future__ import annotations

import os
import unittest

os.environ.setdefault("CHATGPT2API_AUTH_KEY", "test-auth")

from fastapi import HTTPException

from api.support import require_channel_access
from services.auth_service import AuthService


class _MemoryStorage:
    """最小内存后端：只实现 auth_service 用到的 load/save。"""

    def __init__(self):
        self._keys: list[dict] = []

    def load_auth_keys(self):
        return list(self._keys)

    def save_auth_keys(self, items):
        self._keys = list(items)


class AllowedChannelsNormalizeTests(unittest.TestCase):
    def setUp(self):
        self.svc = AuthService(_MemoryStorage())

    def test_legacy_item_without_field_defaults_to_none(self):
        item = self.svc._normalize_item({"role": "user", "key_hash": "abc"})
        self.assertIsNotNone(item)
        self.assertIsNone(item["allowed_channels"])

    def test_empty_list_becomes_none(self):
        self.assertIsNone(self.svc._normalize_allowed_channels([]))
        self.assertIsNone(self.svc._normalize_allowed_channels("not-a-list"))
        self.assertIsNone(self.svc._normalize_allowed_channels(None))

    def test_invalid_channel_ids_filtered(self):
        result = self.svc._normalize_allowed_channels(["firefly", "nope", "vivify", "firefly"])
        self.assertEqual(result, ["firefly", "vivify"])

    def test_all_invalid_becomes_none(self):
        self.assertIsNone(self.svc._normalize_allowed_channels(["nope", "nada"]))


class CreateUpdateRoundTripTests(unittest.TestCase):
    def setUp(self):
        self.svc = AuthService(_MemoryStorage())

    def test_create_with_whitelist(self):
        item, raw = self.svc.create_key(role="user", name="k1", allowed_channels=["firefly"])
        self.assertTrue(raw.startswith("sk-"))
        self.assertEqual(item["allowed_channels"], ["firefly"])

    def test_create_default_none(self):
        item, _ = self.svc.create_key(role="user", name="k2")
        self.assertIsNone(item["allowed_channels"])

    def test_update_whitelist_and_reset(self):
        item, _ = self.svc.create_key(role="user", name="k3", allowed_channels=["firefly"])
        kid = item["id"]
        updated = self.svc.update_key(kid, {"allowed_channels": ["vivify"]}, role="user")
        self.assertEqual(updated["allowed_channels"], ["vivify"])
        # 显式 None 重置为全部
        reset = self.svc.update_key(kid, {"allowed_channels": None}, role="user")
        self.assertIsNone(reset["allowed_channels"])


class RequireChannelAccessTests(unittest.TestCase):
    def _identity(self, role="user", allowed=None):
        return {"id": "x", "name": "n", "role": role, "allowed_channels": allowed}

    def test_admin_bypasses(self):
        require_channel_access(self._identity(role="admin", allowed=["firefly"]), "gpt-5")

    def test_user_default_allows_all(self):
        require_channel_access(self._identity(allowed=None), "gpt-5")
        require_channel_access(self._identity(allowed=None), "firefly-nano-banana")

    def test_user_whitelist_allows_member(self):
        require_channel_access(self._identity(allowed=["firefly"]), "firefly-nano-banana")

    def test_user_whitelist_blocks_default_channel(self):
        with self.assertRaises(HTTPException) as ctx:
            require_channel_access(self._identity(allowed=["firefly"]), "gpt-5")
        self.assertEqual(ctx.exception.status_code, 403)

    def test_user_whitelist_blocks_other_bypass(self):
        with self.assertRaises(HTTPException) as ctx:
            require_channel_access(self._identity(allowed=["firefly"]), "vivify-gpt-image-2")
        self.assertEqual(ctx.exception.status_code, 403)

    def test_auto_model_counts_as_default_channel(self):
        with self.assertRaises(HTTPException):
            require_channel_access(self._identity(allowed=["vivify"]), "auto")


if __name__ == "__main__":
    unittest.main()
