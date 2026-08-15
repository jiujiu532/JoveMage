from __future__ import annotations

import os
import unittest
from types import SimpleNamespace
from unittest import mock

os.environ.setdefault("CHATGPT2API_AUTH_KEY", "test-auth")

from fastapi import FastAPI
from fastapi.testclient import TestClient

from api import accounts as accounts_api


class AccountBatchRoutesTests(unittest.TestCase):
    def setUp(self) -> None:
        app = FastAPI()
        app.include_router(accounts_api.create_router())
        self.client = TestClient(app)
        self.auth_patch = mock.patch(
            "api.accounts.require_admin",
            return_value={"role": "admin"},
        )
        self.auth_patch.start()
        self.addCleanup(self.auth_patch.stop)

        self.submitted: list[tuple[str, int, str]] = []

        def submit(task_type: str, total: int, _run, *, tier: str):
            self.submitted.append((task_type, total, tier))
            return SimpleNamespace(task_id="task-test")

        self.submit_patch = mock.patch(
            "api.accounts._submit_account_task",
            side_effect=submit,
        )
        self.submit_patch.start()
        self.addCleanup(self.submit_patch.stop)

    def test_delete_batch_submits_delete_task(self) -> None:
        response = self.client.post(
            "/api/accounts/delete-batch",
            json={"tokens": ["token-a"], "tier": "light"},
        )
        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.json(), {
            "task_id": "task-test",
            "total": 1,
            "tier": "light",
            "task_type": "account_delete",
        })
        self.assertEqual(self.submitted, [("account_delete", 1, "light")])

    def test_status_batch_submits_status_task(self) -> None:
        response = self.client.post(
            "/api/accounts/status-batch",
            json={"tokens": ["token-a"], "action": "disable", "tier": "light"},
        )
        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.json(), {
            "task_id": "task-test",
            "total": 1,
            "tier": "light",
            "task_type": "account_disable",
            "action": "disable",
            "status": "禁用",
        })
        self.assertEqual(self.submitted, [("account_disable", 1, "light")])

    def test_delete_batch_rejects_empty_tokens(self) -> None:
        response = self.client.post("/api/accounts/delete-batch", json={"tokens": []})
        self.assertEqual(response.status_code, 400)
        self.assertEqual(response.json()["detail"]["error"], "tokens is required")

    def test_batch_route_reports_task_conflict(self) -> None:
        with mock.patch(
            "api.accounts._submit_account_task",
            side_effect=RuntimeError("task already running"),
        ):
            response = self.client.post(
                "/api/accounts/delete-batch",
                json={"tokens": ["token-a"]},
            )
        self.assertEqual(response.status_code, 409)
        self.assertEqual(response.json()["detail"]["error"], "task already running")


if __name__ == "__main__":
    unittest.main()
