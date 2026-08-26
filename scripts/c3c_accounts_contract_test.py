# -*- coding: utf-8 -*-
"""C3c Accounts — Python baseline contract fixture (offline, golden).

Freezes the most migration-critical Python baseline for the Go C3c window
(`.trellis/tasks/08-23-migrate-fastapi-to-go/prd.md` §C3c), without any
network access:

* create/import of local token + `accounts` item payloads: response shape
  `{added,skipped,items,refreshed,errors}` and `accounts.json` file shape
  (bare JSON list);
* update preserving unknown credential/runtime fields where observable;
* synchronous delete / batch-update / group-bind response shapes;
* auth-users create/update/delete shapes and `auth_keys.json` `{"items":[]}`
  wrapper;
* account-groups upsert/delete and cross-file (config.json) behavior;
* explicit refresh/Firefly mocking boundaries: refresh and Firefly
  cookie->token exchange are mocked or asserted NOT invoked.

Run only this file (repo root):

    CHATGPT2API_AUTH_KEY=test-auth uv run --frozen python -m unittest scripts.c3c_accounts_contract_test -v

or via discovery (matches implement.md):

    CHATGPT2API_AUTH_KEY=test-auth uv run --frozen python -m unittest discover -s scripts -p '*test*.py' -v

Constraints honored: fake credentials only, TempDir storage, mocks, stdlib
unittest. No Docker, no database, no live service, no network.
"""
from __future__ import annotations

import json
import os
import tempfile
import unittest
from pathlib import Path
from unittest import mock

os.environ.setdefault("CHATGPT2API_AUTH_KEY", "test-auth")

from fastapi import FastAPI
from fastapi.testclient import TestClient

from api import accounts as accounts_api
from services.account_service import AccountService
from services.auth_service import AuthService
from services.config import ConfigStore
from services.log_service import log_service
from services.storage.json_storage import JSONStorageBackend


class C3cAccountsContractTests(unittest.TestCase):
    """Router-level offline fixture. All storage/config lives in a TempDir."""

    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        root = Path(tmp.name)

        self.accounts_path = root / "accounts.json"
        self.auth_keys_path = root / "auth_keys.json"
        self.config_path = root / "config.json"

        self.storage = JSONStorageBackend(
            self.accounts_path,
            self.auth_keys_path,
            root / "channel_usage.json",
        )
        self.account_service = AccountService(self.storage)
        self.auth_service = AuthService(self.storage)
        self.config = ConfigStore(self.config_path)

        # log_service is a module-level singleton shared by account_service and
        # accounts_api; silence it so the fixture never writes the repo data/ dir.
        log_patch = mock.patch.object(log_service, "add")
        log_patch.start()
        self.addCleanup(log_patch.stop)

        # Point the router at the isolated instances (not the import-time singletons).
        for target, name, replacement in (
            (accounts_api, "config", self.config),
            (accounts_api, "account_service", self.account_service),
            (accounts_api, "auth_service", self.auth_service),
        ):
            patch = mock.patch.object(target, name, replacement)
            patch.start()
            self.addCleanup(patch.stop)

        auth_patch = mock.patch("api.accounts.require_admin", return_value={"role": "admin"})
        auth_patch.start()
        self.addCleanup(auth_patch.stop)

        app = FastAPI()
        app.include_router(accounts_api.create_router())
        self.client = TestClient(app)

    # -- helpers ------------------------------------------------------------

    def _seed_account(self, token: str, **extra: object) -> None:
        self.account_service.add_account_items(
            [{"access_token": token, "source_type": "web", **extra}],
            return_items=False,
        )

    def _read_accounts_file(self) -> list[dict]:
        return json.loads(self.accounts_path.read_text(encoding="utf-8"))

    def _read_auth_keys_file(self) -> dict:
        return json.loads(self.auth_keys_path.read_text(encoding="utf-8"))

    def _read_config_file(self) -> dict:
        return json.loads(self.config_path.read_text(encoding="utf-8"))

    @staticmethod
    def _find_item(items: list[dict], token: str) -> dict:
        for item in items:
            if item.get("access_token") == token:
                return item
        raise AssertionError(f"access_token {token!r} not found in items")

    # -- Accounts create/import: response + file shape ----------------------

    def test_create_tokens_sync_with_refresh_false(self) -> None:
        """token 数组本地创建：响应形状 + accounts.json 裸数组形状。"""
        resp = self.client.post(
            "/api/accounts",
            json={"tokens": ["tok-a", "tok-b", "tok-a"], "refresh": False},
        )
        self.assertEqual(resp.status_code, 200)
        body = resp.json()
        self.assertEqual(body["added"], 2)  # 重复 token 只处理一次
        self.assertEqual(body["skipped"], 0)
        self.assertEqual(body["refreshed"], 0)
        self.assertEqual(body["errors"], [])
        self.assertEqual(len(body["items"]), 2)

        item = self._find_item(body["items"], "tok-a")
        self.assertEqual(item["access_token"], "tok-a")
        self.assertEqual(item["source_type"], "web")
        self.assertEqual(item["status"], "正常")
        self.assertEqual(item["type"], "free")
        # 注意：create 响应 items 来自 _add_account_payloads（无 image_inflight）；
        # GET /api/accounts 的 items 来自 list_accounts()（会附加 image_inflight）。
        self.assertNotIn("image_inflight", item)

        accounts = self._read_accounts_file()
        self.assertIsInstance(accounts, list)  # accounts.json 固定裸数组
        self.assertEqual(len(accounts), 2)

    def test_create_import_payload_preserves_fields(self) -> None:
        """accounts item 导入：unknown/legacy 字段保留，refresh 路径不触发。"""
        with mock.patch.object(accounts_api, "refresh_access_token") as refresh_token:
            resp = self.client.post(
                "/api/accounts",
                json={
                    "accounts": [{
                        "access_token": "tok-imp",
                        "source_type": "firefly",
                        "refresh_token": "rt-imp",
                        "id_token": "idt-imp",
                        "cookie": "ck-imp",
                        "custom_legacy": "keep-me",
                    }],
                    "refresh": False,
                },
            )
        self.assertEqual(resp.status_code, 200)
        body = resp.json()
        self.assertEqual(body["added"], 1)
        item = self._find_item(body["items"], "tok-imp")
        self.assertEqual(item["refresh_token"], "rt-imp")
        self.assertEqual(item["id_token"], "idt-imp")
        self.assertEqual(item["cookie"], "ck-imp")
        self.assertEqual(item["custom_legacy"], "keep-me")
        refresh_token.assert_not_called()

    def test_create_duplicate_token_counts_skipped(self) -> None:
        self._seed_account("tok-dup")
        resp = self.client.post(
            "/api/accounts",
            json={"tokens": ["tok-dup"], "refresh": False},
        )
        body = resp.json()
        self.assertEqual(body["added"], 0)
        self.assertEqual(body["skipped"], 1)

    # -- refresh / Firefly: mocked or explicitly not invoked ---------------

    def test_create_refresh_true_mocked_and_called(self) -> None:
        """Python 基线：refresh:true 会调 refresh_accounts（真实网络）。Go C3 PRD 必须分歧：不执行 refresh，返回 refreshed=0 + additive deferred。"""
        fake_refresh = {"refreshed": 1, "errors": [], "items": []}
        with mock.patch.object(
            self.account_service,
            "refresh_accounts",
            return_value=fake_refresh,
        ) as refresh:
            resp = self.client.post(
                "/api/accounts",
                json={"tokens": ["tok-c"], "refresh": True},
            )
        self.assertEqual(resp.status_code, 200)
        body = resp.json()
        self.assertEqual(body["added"], 1)
        self.assertEqual(body["refreshed"], 1)
        self.assertEqual(body["errors"], [])
        refresh.assert_called_once()
        self.assertEqual(refresh.call_args[0][0], ["tok-c"])
        self.assertEqual(refresh.call_args.kwargs, {"remove_invalid": False})

    def test_create_refresh_false_does_not_call_refresh(self) -> None:
        with mock.patch.object(self.account_service, "refresh_accounts") as refresh:
            resp = self.client.post(
                "/api/accounts",
                json={"tokens": ["tok-r"], "refresh": False},
            )
        self.assertEqual(resp.status_code, 200)
        refresh.assert_not_called()
        self.assertEqual(resp.json()["refreshed"], 0)

    def test_firefly_cookie_only_mocks_network_exchange(self) -> None:
        """Python 基线：cookie-only Firefly 走 refresh_access_token（真实网络）。Go C3 PRD 必须分歧：400 network_refresh_required 且无副作用。"""
        with mock.patch.object(
            accounts_api,
            "refresh_access_token",
            return_value={"access_token": "ff-access"},
        ) as exchange, mock.patch.object(
            accounts_api,
            "decode_jwt_account_id",
            return_value="ff-account",
        ) as decode:
            resp = self.client.post(
                "/api/accounts",
                json={
                    "accounts": [{
                        "cookie": "c0",
                        "source_type": "firefly",
                        "proxy": "http://p",
                    }],
                    "refresh": False,
                },
            )
        self.assertEqual(resp.status_code, 200)
        body = resp.json()
        self.assertEqual(body["added"], 1)
        item = self._find_item(body["items"], "ff-access")
        self.assertEqual(item["account_id"], "ff-account")
        self.assertEqual(item["user_id"], "ff-account")
        exchange.assert_called_once_with("c0", proxy="http://p")
        decode.assert_called_once_with("ff-access")

    def test_firefly_token_only_no_network(self) -> None:
        """已有 access_token 的 Firefly：不触发 cookie 换取。"""
        with mock.patch.object(accounts_api, "refresh_access_token") as exchange, mock.patch.object(
            accounts_api,
            "decode_jwt_account_id",
            return_value="ff-account",
        ) as decode:
            resp = self.client.post(
                "/api/accounts",
                json={
                    "accounts": [{"access_token": "ff-token", "source_type": "firefly"}],
                    "refresh": False,
                },
            )
        self.assertEqual(resp.status_code, 200)
        self.assertEqual(resp.json()["added"], 1)
        exchange.assert_not_called()
        decode.assert_called_once_with("ff-token")

    def test_firefly_refresh_true_is_bypass_no_network(self) -> None:
        """refresh:true 但全是旁路渠道（firefly）：Python 也不调 refresh_accounts。"""
        with mock.patch.object(accounts_api, "refresh_access_token") as exchange, mock.patch.object(
            accounts_api,
            "decode_jwt_account_id",
            return_value="ff-account",
        ) as decode, mock.patch.object(self.account_service, "refresh_accounts") as refresh:
            resp = self.client.post(
                "/api/accounts",
                json={
                    "accounts": [{"access_token": "ff-token", "source_type": "firefly"}],
                    "refresh": True,
                },
            )
        self.assertEqual(resp.status_code, 200)
        self.assertEqual(resp.json()["refreshed"], 0)
        exchange.assert_not_called()
        refresh.assert_not_called()

    # -- update: preserve unknown credential/runtime fields ----------------

    def test_update_preserves_unknown_fields(self) -> None:
        self._seed_account(
            "tok-u",
            refresh_token="rt-u",
            id_token="idt-u",
            cookie="ck-u",
            password="pw-u",
            custom_legacy="keep",
            source_type="firefly",
        )
        resp = self.client.post(
            "/api/accounts/update",
            json={"access_token": "tok-u", "status": "禁用"},
        )
        self.assertEqual(resp.status_code, 200)
        body = resp.json()
        self.assertEqual(body["item"]["status"], "禁用")
        item = self._find_item(body["items"], "tok-u")
        for field, value in (
            ("refresh_token", "rt-u"),
            ("id_token", "idt-u"),
            ("cookie", "ck-u"),
            ("password", "pw-u"),
            ("custom_legacy", "keep"),
        ):
            self.assertEqual(item[field], value, f"update 不应丢字段 {field}")

        raw = self._find_item(self._read_accounts_file(), "tok-u")
        self.assertEqual(raw["refresh_token"], "rt-u")
        self.assertEqual(raw["custom_legacy"], "keep")

    def test_update_explicit_same_value_is_success(self) -> None:
        """Python baseline：显式 patch 字段与当前值相同仍返回 200。"""
        self._seed_account("tok-same", status="正常")
        before = self.accounts_path.read_text(encoding="utf-8")
        resp = self.client.post(
            "/api/accounts/update",
            json={"access_token": "tok-same", "status": "正常"},
        )
        self.assertEqual(resp.status_code, 200)
        body = resp.json()
        self.assertEqual(body["item"]["status"], "正常")
        self.assertEqual(self._find_item(body["items"], "tok-same")["status"], "正常")
        self.assertEqual(self.accounts_path.read_text(encoding="utf-8"), before)

    def test_update_masked_proxy_literal_overwrites_raw_baseline(self) -> None:
        """分歧冻结：Python 基线把脱敏字面量直接写入 raw proxy。

        Go C3 PRD（prd.md §C3c）明确禁止复刻：请求值精确等于 admin 脱敏投影时应按未传
        处理并保留 raw proxy；含 masked userinfo 且修改 host/scheme/port 时 400
        masked_value_requires_full_replacement。绝不可把 [REDACTED]/masked userinfo 写盘。
        """
        self._seed_account("tok-p", proxy="http://user:pass@host:8080", cookie="ck-raw")
        resp = self.client.post(
            "/api/accounts/update",
            json={"access_token": "tok-p", "proxy": "[REDACTED]"},
        )
        self.assertEqual(resp.status_code, 200)
        raw = self._find_item(self._read_accounts_file(), "tok-p")
        # Python 基线：盲写 masked 字面量（这是 Go 必须分歧的不安全行为）。
        self.assertEqual(raw["proxy"], "[REDACTED]")

    # -- synchronous batch/delete response shapes --------------------------

    def test_delete_sync_shape(self) -> None:
        self._seed_account("tok-d1")
        self._seed_account("tok-d2")
        self._seed_account("tok-d3")
        resp = self.client.request(
            "DELETE",
            "/api/accounts",
            json={"tokens": ["tok-d1", "tok-d2", "tok-d1"], "as_task": False},
        )
        self.assertEqual(resp.status_code, 200)
        body = resp.json()
        self.assertEqual(body["removed"], 2)  # 重复 token 只删一次
        # Python 同步删除硬编码 return_items=False：响应 items 恒为空数组。
        self.assertEqual(body["items"], [])

        raw = self._read_accounts_file()
        self.assertEqual(len(raw), 1)
        self.assertEqual(raw[0]["access_token"], "tok-d3")

    def test_delete_missing_token_not_counted(self) -> None:
        resp = self.client.request(
            "DELETE",
            "/api/accounts",
            json={"tokens": ["nope"], "as_task": False},
        )
        self.assertEqual(resp.status_code, 200)
        body = resp.json()
        self.assertEqual(body["removed"], 0)
        self.assertEqual(body["items"], [])

    def test_batch_update_sync_shape(self) -> None:
        self._seed_account("tok-b1")
        self._seed_account("tok-b2")
        resp = self.client.post(
            "/api/accounts/batch-update",
            json={"access_tokens": ["tok-b1", "tok-b2"], "action": "disable", "as_task": False},
        )
        self.assertEqual(resp.status_code, 200)
        body = resp.json()
        self.assertEqual(body["updated"], 2)
        self.assertEqual(body["errors"], [])
        for token in ("tok-b1", "tok-b2"):
            self.assertEqual(self._find_item(body["items"], token)["status"], "禁用")

    def test_batch_update_missing_tokens_listed_in_errors(self) -> None:
        self._seed_account("tok-bx")
        resp = self.client.post(
            "/api/accounts/batch-update",
            json={"access_tokens": ["tok-bx", "missing"], "action": "disable", "as_task": False},
        )
        body = resp.json()
        self.assertEqual(body["updated"], 1)
        self.assertEqual(len(body["errors"]), 1)
        self.assertIn("not found", body["errors"][0])

    def test_group_bind_shape(self) -> None:
        self._seed_account("tok-g1")
        self.client.post("/api/account-groups", json={"id": "grp-1", "name": "Group 1"})
        resp = self.client.post(
            "/api/accounts/group",
            json={"access_tokens": ["tok-g1"], "group_id": "grp-1"},
        )
        self.assertEqual(resp.status_code, 200)
        body = resp.json()
        self.assertEqual(body["updated"], 1)
        self.assertEqual(body["errors"], [])
        self.assertEqual(body["group_id"], "grp-1")
        self.assertIn("groups", body)
        self.assertIn("proxy_groups", body)
        self.assertIn("items", body)
        self.assertEqual(self._find_item(body["items"], "tok-g1")["group_id"], "grp-1")

    # -- read shapes --------------------------------------------------------

    def test_get_accounts_page_shape(self) -> None:
        self._seed_account("tok-p1")
        self._seed_account("tok-p2", status="禁用")
        self._seed_account("demo-tok", is_demo=True)
        resp = self.client.get("/api/accounts", params={"page": 1, "page_size": 10})
        self.assertEqual(resp.status_code, 200)
        body = resp.json()
        self.assertEqual(body["page"], 1)
        self.assertEqual(body["page_size"], 10)
        self.assertEqual(body["total"], 3)
        self.assertEqual(body["all_total"], 3)
        self.assertEqual(len(body["items"]), 3)

    def test_account_ids_exclude_demo(self) -> None:
        self._seed_account("tok-p1")
        self._seed_account("demo-tok", is_demo=True)
        resp = self.client.get("/api/accounts/ids")
        self.assertEqual(resp.status_code, 200)
        body = resp.json()
        self.assertEqual(body["total"], 1)
        self.assertEqual(body["tokens"], ["tok-p1"])

    def test_get_accounts_admin_list_returns_full_raw(self) -> None:
        """Python 基线：admin 列表返回完整 raw credential。Go C3 PRD 必须分歧：admin edit DTO 仅恢复顶层 access_token，其余 credential 继续脱敏。"""
        self._seed_account("tok-x", refresh_token="rt-x", cookie="ck-x", password="pw-x")
        resp = self.client.get("/api/accounts", params={"page_size": 10})
        item = self._find_item(resp.json()["items"], "tok-x")
        self.assertEqual(item["access_token"], "tok-x")
        self.assertEqual(item["refresh_token"], "rt-x")
        self.assertEqual(item["cookie"], "ck-x")
        self.assertEqual(item["password"], "pw-x")

    # -- auth users (C3a) shapes -------------------------------------------

    def test_auth_user_create_shape(self) -> None:
        resp = self.client.post(
            "/api/auth/users",
            json={"name": "u1", "allowed_channels": ["firefly"]},
        )
        self.assertEqual(resp.status_code, 200)
        body = resp.json()
        self.assertIn("item", body)
        self.assertIn("key", body)
        self.assertIn("items", body)
        self.assertTrue(body["key"].startswith("sk-"))
        item = body["item"]
        self.assertEqual(item["role"], "user")
        self.assertNotIn("key_hash", item)
        self.assertNotIn("key", item)
        self.assertEqual(item["allowed_channels"], ["firefly"])

        keys = self._read_auth_keys_file()
        self.assertEqual(set(keys.keys()), {"items"})  # auth_keys.json 固定 {"items":[...]}
        self.assertEqual(keys["items"][0]["role"], "user")
        self.assertIn("key_hash", keys["items"][0])  # raw 文件存 hash

    def test_auth_user_unknown_channel_filtered(self) -> None:
        resp = self.client.post(
            "/api/auth/users",
            json={"name": "u3", "allowed_channels": ["firefly", "nope", ""]},
        )
        self.assertEqual(resp.status_code, 200)
        self.assertEqual(resp.json()["item"]["allowed_channels"], ["firefly"])

    def test_auth_user_update_shape(self) -> None:
        item, _ = self.auth_service.create_key(role="user", name="u1")
        resp = self.client.post(
            f"/api/auth/users/{item['id']}",
            json={"enabled": False, "name": "u2"},
        )
        self.assertEqual(resp.status_code, 200)
        body = resp.json()
        self.assertIn("item", body)
        self.assertIn("items", body)
        self.assertEqual(body["item"]["name"], "u2")
        self.assertEqual(body["item"]["enabled"], False)
        self.assertNotIn("key", body)  # update 不回显 key

    def test_auth_user_delete_shape(self) -> None:
        item, _ = self.auth_service.create_key(role="user", name="u1")
        resp = self.client.delete(f"/api/auth/users/{item['id']}")
        self.assertEqual(resp.status_code, 200)
        self.assertEqual(resp.json(), {"items": []})

    def test_auth_http_update_stored_admin_returns_404(self) -> None:
        """HTTP update/delete 限定 role=user：stored admin 返回 404（Python 基线）。"""
        admin_item, _ = self.auth_service.create_key(role="admin", name="adm")
        resp = self.client.post(f"/api/auth/users/{admin_item['id']}", json={"name": "x"})
        self.assertEqual(resp.status_code, 404)

    # -- account groups (C3b) shapes ---------------------------------------

    def test_account_group_create_shape(self) -> None:
        resp = self.client.post(
            "/api/account-groups",
            json={"id": "grp-a", "name": "Group A", "proxy": "global", "notes": "n", "enabled": True},
        )
        self.assertEqual(resp.status_code, 200)
        body = resp.json()
        self.assertIn("group", body)
        self.assertIn("groups", body)
        self.assertIn("proxy_groups", body)
        group = body["group"]
        self.assertEqual(group["id"], "grp-a")
        self.assertEqual(group["name"], "Group A")
        self.assertEqual(group["proxy"], "")  # "global" 归一化为空引用
        self.assertEqual(group["enabled"], True)

        cfg = self._read_config_file()
        self.assertEqual(cfg["account_groups"][0]["id"], "grp-a")

    def test_account_group_create_only_conflict(self) -> None:
        self.client.post("/api/account-groups", json={"id": "grp-a", "name": "A"})
        resp = self.client.post(
            "/api/account-groups",
            json={"id": "grp-a", "name": "A2", "create_only": True},
        )
        self.assertEqual(resp.status_code, 400)

    def test_account_group_delete_unbinds_accounts(self) -> None:
        self.client.post("/api/account-groups", json={"id": "grp-del", "name": "Del"})
        self._seed_account("tok-gd", group_id="grp-del")
        resp = self.client.delete("/api/account-groups/grp-del")
        self.assertEqual(resp.status_code, 200)
        body = resp.json()
        self.assertEqual(body["deleted"], "grp-del")
        self.assertIn("groups", body)
        self.assertIn("proxy_groups", body)
        self.assertIn("items", body)
        self.assertEqual(self._find_item(body["items"], "tok-gd")["group_id"], "")

        cfg = self._read_config_file()
        self.assertEqual(cfg["account_groups"], [])


if __name__ == "__main__":
    unittest.main()
