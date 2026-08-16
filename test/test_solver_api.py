"""Turnstile solver 后端 API 单测：settings 读写白名单 / 云密钥脱敏 / 健康检查 / 一键试解。

所有 HTTP 一律 ``unittest.mock`` 打桩，不打真实网络；不依赖 config.json 真实内容。
文件顶部先设置 auth-key 再 import services。
"""
from __future__ import annotations

import os
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest import mock

os.environ.setdefault("CHATGPT2API_AUTH_KEY", "test-auth")

from fastapi import FastAPI
from fastapi.testclient import TestClient

from api import system as system_api
from api.system import SETTINGS_UPDATE_KEYS
from services.config import (
    ConfigStore,
    _public_turnstile_settings,
    _preserve_masked_secrets,
)
from services.solver import TurnstileError
import services.solver.health as solver_health  # noqa: E402


def _json_resp(payload: object, status_code: int = 200):
    """构造 curl_cffi 响应的 mock 替身（只需 ``.json()`` 与 ``.status_code``）。"""
    return SimpleNamespace(json=lambda: payload, status_code=status_code)


class TurnstileSettingsWhitelistTests(unittest.TestCase):
    """SETTINGS_UPDATE_KEYS 放行 turnstile 键，POST /api/settings 转发给 config.update。"""

    def test_turnstile_in_update_keys(self) -> None:
        self.assertIn("turnstile", SETTINGS_UPDATE_KEYS)

    def test_settings_route_forwards_turnstile(self) -> None:
        app = FastAPI()
        app.include_router(system_api.create_router("test"))
        client = TestClient(app)
        payload = {"turnstile": {"solver_urls": ["http://127.0.0.1:5072"], "solve_order": "local_only"}}
        with (
            mock.patch("api.system.require_admin", return_value={"role": "admin"}),
            mock.patch("api.system.config.update", return_value={"turnstile": payload["turnstile"]}) as update,
        ):
            response = client.post(
                "/api/settings",
                json=payload,
                headers={"Authorization": "Bearer test-auth"},
            )
        self.assertEqual(response.status_code, 200)
        update.assert_called_once_with(payload)
        self.assertEqual(response.json()["config"]["turnstile"]["solve_order"], "local_only")

    def test_irrelevant_keys_not_forwarded(self) -> None:
        """白名单外键（如 auth-key）不得进入 config.update。"""
        app = FastAPI()
        app.include_router(system_api.create_router("test"))
        client = TestClient(app)
        with (
            mock.patch("api.system.require_admin", return_value={"role": "admin"}),
            mock.patch("api.system.config.update", return_value={}) as update,
        ):
            response = client.post(
                "/api/settings",
                json={"turnstile": {"solve_order": "cloud_only"}, "auth-key": "should-not-pass"},
                headers={"Authorization": "Bearer test-auth"},
            )
        self.assertEqual(response.status_code, 200)
        update.assert_called_once_with({"turnstile": {"solve_order": "cloud_only"}})


class TurnstilePublicMaskingTests(unittest.TestCase):
    """云密钥只回 *_set 布尔、不回明文；solver_urls 归一化为 list。"""

    def test_public_turnstile_masks_cloud_keys(self) -> None:
        settings = {
            "solver_urls": ["http://a:5072", "http://b:5072"],
            "solve_order": "cloud_only",
            "capsolver_key": "cap-secret",
            "yescaptcha_key": "yc-secret",
        }
        public = _public_turnstile_settings(settings)
        self.assertEqual(public["capsolver_key"], "")
        self.assertEqual(public["yescaptcha_key"], "")
        self.assertTrue(public["capsolver_key_set"])
        self.assertTrue(public["yescaptcha_key_set"])
        self.assertNotIn("cap-secret", str(public))
        self.assertNotIn("yc-secret", str(public))

    def test_public_turnstile_unset_flags_false(self) -> None:
        public = _public_turnstile_settings({})
        self.assertFalse(public["capsolver_key_set"])
        self.assertFalse(public["yescaptcha_key_set"])
        self.assertEqual(public["solver_urls"], [])

    def test_public_turnstile_normalizes_csv_urls(self) -> None:
        public = _public_turnstile_settings({"solver_urls": "http://a:5072,http://b:5072 "})
        self.assertEqual(public["solver_urls"], ["http://a:5072", "http://b:5072"])

    def test_config_get_returns_masked_turnstile(self) -> None:
        """GET /api/settings 走 config.get()：turnstile 命名空间云密钥脱敏。"""
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "config.json"
            path.write_text(
                '{"auth-key":"test-auth","turnstile":{"solver_urls":["http://127.0.0.1:5072"],'
                '"solve_order":"local_then_cloud","capsolver_key":"cap-secret"}}',
                encoding="utf-8",
            )
            store = ConfigStore(path)
            turnstile = store.get()["turnstile"]
            self.assertEqual(turnstile["capsolver_key"], "")
            self.assertTrue(turnstile["capsolver_key_set"])
            self.assertFalse(turnstile["yescaptcha_key_set"])


class TurnstileConfigUpdateTests(unittest.TestCase):
    """config.update 对 turnstile 深合并：云密钥空/掩码保留、*_clear 清空、solver_urls 归一化。"""

    def setUp(self) -> None:
        # 临时目录在用例生命周期内保持存活（store._save 需要可写路径）
        self._tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self._tmp.cleanup)
        self.path = Path(self._tmp.name) / "config.json"
        self.path.write_text('{"auth-key":"test-auth"}', encoding="utf-8")

    def _store(self, turnstile: dict[str, object]) -> ConfigStore:
        store = ConfigStore(self.path)
        store.update({"turnstile": turnstile})
        return store

    def test_partial_update_preserves_other_keys(self) -> None:
        store = self._store(
            {"solver_urls": ["http://a:5072"], "solve_order": "local_only", "capsolver_key": "old-cap"}
        )
        # 只改 solve_order，云密钥不得被抹掉
        store.update({"turnstile": {"solve_order": "cloud_only"}})
        turnstile = store.data["turnstile"]
        self.assertEqual(turnstile["solve_order"], "cloud_only")
        self.assertEqual(turnstile["capsolver_key"], "old-cap")

    def test_empty_keeps_previous(self) -> None:
        store = self._store({"capsolver_key": "old-cap", "yescaptcha_key": "old-yc"})
        store.update({"turnstile": {"capsolver_key": "", "yescaptcha_key": ""}})
        self.assertEqual(store.data["turnstile"]["capsolver_key"], "old-cap")
        self.assertEqual(store.data["turnstile"]["yescaptcha_key"], "old-yc")

    def test_mask_keeps_previous(self) -> None:
        store = self._store({"capsolver_key": "old-cap"})
        for mask in ("***", "********"):
            store.update({"turnstile": {"capsolver_key": mask}})
            self.assertEqual(store.data["turnstile"]["capsolver_key"], "old-cap", f"mask={mask}")

    def test_new_value_overrides(self) -> None:
        store = self._store({"capsolver_key": "old-cap"})
        store.update({"turnstile": {"capsolver_key": "brand-new"}})
        self.assertEqual(store.data["turnstile"]["capsolver_key"], "brand-new")

    def test_clear_flag_empties(self) -> None:
        store = self._store({"capsolver_key": "old-cap", "yescaptcha_key": "old-yc"})
        store.update({"turnstile": {"capsolver_key_clear": True}})
        self.assertEqual(store.data["turnstile"]["capsolver_key"], "")
        self.assertEqual(store.data["turnstile"]["yescaptcha_key"], "old-yc")
        self.assertNotIn("capsolver_key_clear", store.data["turnstile"])

    def test_set_flag_not_persisted(self) -> None:
        store = self._store({"capsolver_key": "old-cap"})
        store.update({"turnstile": {"capsolver_key": "", "capsolver_key_set": True}})
        self.assertNotIn("capsolver_key_set", store.data["turnstile"])

    def test_solver_urls_normalized_to_list(self) -> None:
        store = self._store({})
        store.update({"turnstile": {"solver_urls": "http://a:5072, http://b:5072/ "}})
        self.assertEqual(store.data["turnstile"]["solver_urls"], ["http://a:5072", "http://b:5072"])

    def test_preserve_masked_secrets_handles_turnstile(self) -> None:
        prev = {"turnstile": {"capsolver_key": "old-cap", "yescaptcha_key": "old-yc"}}
        nxt = {"turnstile": {"capsolver_key": "", "yescaptcha_key_clear": True}}
        _preserve_masked_secrets(prev, nxt)
        self.assertEqual(nxt["turnstile"]["capsolver_key"], "old-cap")
        self.assertEqual(nxt["turnstile"]["yescaptcha_key"], "")
        self.assertNotIn("yescaptcha_key_clear", nxt["turnstile"])


class SolverHealthUnitTests(unittest.TestCase):
    """check_solver_health：多 solver 聚合 / 单节点不可达不拖垮整体；test_solve 成功/失败。"""

    def setUp(self) -> None:
        self.cfg_patcher = mock.patch.object(solver_health.config, "turnstile_config_value")
        self.mock_cfg = self.cfg_patcher.start()
        self.addCleanup(self.cfg_patcher.stop)
        self.get_patcher = mock.patch("services.solver.health.curl_requests.get")
        self.mock_get = self.get_patcher.start()
        self.addCleanup(self.get_patcher.stop)

    def _mock_urls(self, urls: list[str]) -> None:
        self.mock_cfg.side_effect = lambda key, default=None: urls if key == "solver_urls" else default

    def test_health_aggregates_multiple_solvers(self) -> None:
        self._mock_urls(["http://a:5072", "http://b:5072"])
        # a: /health ok + /health/stats；b: /health ok + /health/stats
        self.mock_get.side_effect = lambda url, **kw: _json_resp(
            {"status": "ok"} if url.endswith("/health") else {
                "total": 10,
                "successes": 8,
                "failures": 2,
                "success_rate": 0.8,
            }
        )
        results = solver_health.check_solver_health()
        self.assertEqual(len(results), 2)
        self.assertTrue(results[0]["ok"])
        self.assertEqual(results[0]["stats"]["success_rate"], 0.8)
        self.assertEqual(results[0]["stats"]["successes"], 8)
        self.assertEqual(results[1]["ok"], True)

    def test_health_unreachable_does_not_break_others(self) -> None:
        self._mock_urls(["http://a:5072", "http://down:5072", "http://c:5072"])

        def fake_get(url, **kw):
            if "down" in url:
                raise RuntimeError("conn refused")
            return _json_resp({"status": "ok"} if url.endswith("/health") else {
                "total": 0, "successes": 0, "failures": 0, "success_rate": 0.0
            })

        self.mock_get.side_effect = fake_get
        results = solver_health.check_solver_health()
        self.assertEqual(len(results), 3)
        self.assertFalse(results[1]["ok"])
        self.assertEqual(results[1]["status"], "unreachable")
        self.assertTrue(results[0]["ok"])
        self.assertTrue(results[2]["ok"])

    def test_health_empty_urls_returns_empty(self) -> None:
        self._mock_urls([])
        self.assertEqual(solver_health.check_solver_health(), [])

    def test_health_non_2xx_not_ok(self) -> None:
        """/health 返回非 2xx 不算 ok（P2-6）。"""
        self._mock_urls(["http://a:5072"])
        self.mock_get.side_effect = lambda url, **kw: _json_resp({"status": "ok"}, status_code=503)
        results = solver_health.check_solver_health()
        self.assertEqual(len(results), 1)
        self.assertFalse(results[0]["ok"])
        self.assertEqual(results[0]["status"], "http_503")

    def test_test_solve_success(self) -> None:
        with mock.patch("services.solver.health.solve_turnstile", return_value="tok-12345"):
            result = solver_health.test_solve()
        self.assertTrue(result["ok"])
        self.assertEqual(result["token_len"], 9)
        self.assertIn("elapsed_ms", result)
        self.assertNotIn("error", result)

    def test_test_solve_passes_budget(self) -> None:
        """test_solve 显式传 budget_seconds=45（前端 axios 60s 超时前能返回）。"""
        with mock.patch("services.solver.health.solve_turnstile", return_value="tok") as m_solve:
            result = solver_health.test_solve()
        self.assertTrue(result["ok"])
        m_solve.assert_called_once_with(
            solver_health._DEMO_PAGE_URL,
            solver_health._DEMO_SITE_KEY,
            budget_seconds=45,
        )

    def test_test_solve_failure(self) -> None:
        with mock.patch(
            "services.solver.health.solve_turnstile",
            side_effect=TurnstileError("CAPTCHA_FAIL"),
        ):
            result = solver_health.test_solve()
        self.assertFalse(result["ok"])
        self.assertEqual(result["token_len"], 0)
        self.assertIn("error", result)


class SolverApiRouteTests(unittest.TestCase):
    """路由层：admin 鉴权 + 返回形状。"""

    def _client(self) -> TestClient:
        app = FastAPI()
        app.include_router(system_api.create_router("test"))
        return TestClient(app)

    def test_health_route_requires_admin(self) -> None:
        with mock.patch(
            "api.system.require_admin",
            side_effect=__import__("fastapi", fromlist=["HTTPException"]).HTTPException(
                status_code=401, detail={"error": "密钥无效或已失效，请重新登录"}
            ),
        ):
            response = self._client().get("/api/solver/health")
        self.assertEqual(response.status_code, 401)

    def test_health_route_returns_results(self) -> None:
        fake = [{"url": "http://a:5072", "ok": True, "status": "ok", "stats": {"total": 1}}]
        with (
            mock.patch("api.system.require_admin", return_value={"role": "admin"}),
            mock.patch("api.system.check_solver_health", return_value=fake),
        ):
            response = self._client().get("/api/solver/health", headers={"Authorization": "Bearer test-auth"})
        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.json(), {"results": fake})

    def test_test_solve_route_requires_admin(self) -> None:
        with mock.patch(
            "api.system.require_admin",
            side_effect=__import__("fastapi", fromlist=["HTTPException"]).HTTPException(
                status_code=403, detail={"error": "需要管理员权限才能执行这个操作"}
            ),
        ):
            response = self._client().post("/api/solver/test-solve")
        self.assertEqual(response.status_code, 403)

    def test_test_solve_route_returns_result(self) -> None:
        fake = {"ok": True, "elapsed_ms": 1234, "token_len": 50}
        with (
            mock.patch("api.system.require_admin", return_value={"role": "admin"}),
            mock.patch("api.system.test_solve", return_value=fake),
        ):
            response = self._client().post("/api/solver/test-solve", headers={"Authorization": "Bearer test-auth"})
        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.json(), fake)


if __name__ == "__main__":
    unittest.main()
