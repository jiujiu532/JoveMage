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
)
from services.solver import TurnstileError
import services.solver.health as solver_health  # noqa: E402


def _json_resp(payload: object, status_code: int = 200):
    """构造 curl_cffi 响应的 mock 替身（只需 ``.json()`` 与 ``.status_code``）。"""
    return SimpleNamespace(json=lambda: payload, status_code=status_code)


class TurnstileSettingsTests(unittest.TestCase):
    """本地 solver 设置只允许地址列表，历史云端字段不再公开。"""

    def test_turnstile_in_update_keys(self) -> None:
        self.assertIn("turnstile", SETTINGS_UPDATE_KEYS)

    def test_settings_route_forwards_only_solver_urls(self) -> None:
        app = FastAPI()
        app.include_router(system_api.create_router("test"))
        client = TestClient(app)
        payload = {"turnstile": {"solver_urls": ["http://127.0.0.1:5072"]}}
        with (
            mock.patch("api.system.require_admin", return_value={"role": "admin"}),
            mock.patch("api.system.config.update", return_value={"turnstile": payload["turnstile"]}) as update,
        ):
            response = client.post("/api/settings", json=payload, headers={"Authorization": "Bearer test-auth"})
        self.assertEqual(response.status_code, 200)
        update.assert_called_once_with(payload)
        self.assertEqual(response.json()["config"]["turnstile"]["solver_urls"], ["http://127.0.0.1:5072"])

    def test_irrelevant_keys_not_forwarded(self) -> None:
        app = FastAPI()
        app.include_router(system_api.create_router("test"))
        client = TestClient(app)
        with (
            mock.patch("api.system.require_admin", return_value={"role": "admin"}),
            mock.patch("api.system.config.update", return_value={}) as update,
        ):
            response = client.post(
                "/api/settings",
                json={"turnstile": {"solver_urls": ["http://a:5072"]}, "auth-key": "should-not-pass"},
                headers={"Authorization": "Bearer test-auth"},
            )
        self.assertEqual(response.status_code, 200)
        update.assert_called_once_with({"turnstile": {"solver_urls": ["http://a:5072"]}})

    def test_public_turnstile_exposes_only_local_solver_urls(self) -> None:
        public = _public_turnstile_settings(
            {
                "solver_urls": "http://a:5072,http://b:5072 ",
                "solve_order": "cloud_only",
                "solver_proxy": "http://proxy:8118",
                "capsolver_key": "cap-secret",
                "yescaptcha_key": "yc-secret",
            }
        )
        self.assertEqual(public, {"solver_urls": ["http://a:5072", "http://b:5072"]})
        self.assertNotIn("secret", str(public))

    def test_legacy_cloud_values_load_but_are_not_public(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "config.json"
            path.write_text(
                '{"auth-key":"test-auth","turnstile":{"solver_urls":["http://127.0.0.1:5072"],'
                '"solve_order":"local_then_cloud","capsolver_key":"cap-secret"}}',
                encoding="utf-8",
            )
            with mock.patch("services.config.logger.warning") as warning:
                store = ConfigStore(path)
            self.assertEqual(store.get()["turnstile"], {"solver_urls": ["http://127.0.0.1:5072"]})
            warning.assert_called_once()
            self.assertIn("capsolver_key", warning.call_args.args[0])


class TurnstileConfigUpdateTests(unittest.TestCase):
    """turnstile 更新只归一化本地 solver 地址，并保留历史配置键。"""

    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self._tmp.cleanup)
        self.path = Path(self._tmp.name) / "config.json"
        self.path.write_text('{"auth-key":"test-auth"}', encoding="utf-8")

    def test_solver_urls_normalized_to_list(self) -> None:
        store = ConfigStore(self.path)
        store.update({"turnstile": {"solver_urls": "http://a:5072, http://b:5072/ "}})
        self.assertEqual(store.data["turnstile"]["solver_urls"], ["http://a:5072", "http://b:5072"])

    def test_legacy_cloud_fields_in_update_are_ignored(self) -> None:
        store = ConfigStore(self.path)
        store.update({"turnstile": {"capsolver_key": "new-cap", "solve_order": "cloud_only"}})
        self.assertEqual(store.data["turnstile"], {})

    def test_saving_solver_urls_preserves_legacy_cloud_values(self) -> None:
        self.path.write_text(
            '{"auth-key":"test-auth","turnstile":{"capsolver_key":"old-cap","solver_proxy":"http://old:8118"}}',
            encoding="utf-8",
        )
        store = ConfigStore(self.path)
        store.update({"turnstile": {"solver_urls": ["http://a:5072"]}})
        saved = store.data["turnstile"]
        self.assertEqual(saved["solver_urls"], ["http://a:5072"])
        self.assertEqual(saved["capsolver_key"], "old-cap")
        self.assertEqual(saved["solver_proxy"], "http://old:8118")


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

    def test_health_empty_urls_falls_back_to_default(self) -> None:
        self._mock_urls([])
        with mock.patch.object(solver_health, "_probe_solver", return_value={"url": "http://127.0.0.1:5072"}) as probe:
            results = solver_health.check_solver_health()
        probe.assert_called_once_with("http://127.0.0.1:5072")
        self.assertEqual(results, [{"url": "http://127.0.0.1:5072"}])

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
