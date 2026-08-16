"""公共本地 Turnstile solver 单测。

所有 HTTP 一律 ``unittest.mock`` 打桩，不打真实网络；不依赖 config.json 真实内容
（通过 patch ``turnstile_config_value`` 控制本地 solver 地址）。文件顶部先设置 auth-key 再 import services。
"""
from __future__ import annotations

import os
import threading
import time
import unittest
from types import SimpleNamespace
from unittest import mock

os.environ.setdefault("CHATGPT2API_AUTH_KEY", "test-auth")

from services.solver import (  # noqa: E402
    TurnstileError,
    TurnstileTimeoutError,
    UnsolvableError,
    is_unsolvable,
    poll_result,
    solve_one,
    solve_turnstile,
    submit_solver,
)
from services.solver.client import _DirectToken, _RaceCancelled  # noqa: E402
import services.solver.client as solver_client  # noqa: E402
import services.solver.registry as solver_registry  # noqa: E402


def _json_resp(payload: object):
    return SimpleNamespace(json=lambda: payload)


def _advancing_clock(step: float):
    value = [0.0]

    def clock() -> float:
        value[0] += step
        return value[0]

    return clock


class ErrorsTest(unittest.TestCase):
    def test_is_unsolvable_matches(self) -> None:
        self.assertTrue(is_unsolvable("CAPTCHA_UNSOLVABLE"))
        self.assertTrue(is_unsolvable("ERROR_CAPTCHA_UNSOLVABLE"))
        self.assertTrue(is_unsolvable("UNSOLVABLE"))
        self.assertTrue(is_unsolvable("CAPTCHA_FAIL"))
        self.assertFalse(is_unsolvable("timeout"))
        self.assertFalse(is_unsolvable(TurnstileTimeoutError("timeout")))


class SubmitTest(unittest.TestCase):
    def setUp(self) -> None:
        self.patcher = mock.patch("services.solver.client.curl_requests.get")
        self.mock_get = self.patcher.start()
        self.addCleanup(self.patcher.stop)

    def test_submit_returns_task_id_and_task_proxy(self) -> None:
        self.mock_get.return_value = _json_resp({"errorId": 0, "taskId": "task-123"})
        result = submit_solver(
            "http://127.0.0.1:5072",
            "https://example.com/signup",
            "0xKEY",
            action="signup",
            proxy="socks5h://proxy-1:1080",
        )
        self.assertEqual(result, "task-123")
        url = self.mock_get.call_args.args[0]
        self.assertIn("action=signup", url)
        self.assertIn("proxy=socks5h%3A%2F%2Fproxy-1%3A1080", url)
        self.assertEqual(self.mock_get.call_args.kwargs["timeout"], 10.0)

    def test_submit_accepts_direct_token(self) -> None:
        self.mock_get.return_value = _json_resp({"solution": {"token": "tok-2"}})
        result = submit_solver("http://x", "https://e.com", "k")
        self.assertIsInstance(result, _DirectToken)
        self.assertEqual(str(result), "tok-2")

    def test_submit_rejects_bad_responses(self) -> None:
        self.mock_get.return_value = _json_resp({"errorId": 500, "errorDescription": "boom"})
        with self.assertRaises(TurnstileError):
            submit_solver("http://x", "https://e.com", "k")
        self.mock_get.return_value = _json_resp({"errorId": 0})
        with self.assertRaises(TurnstileError):
            submit_solver("http://x", "https://e.com", "k")


class PollResultTest(unittest.TestCase):
    def setUp(self) -> None:
        self.patcher = mock.patch("services.solver.client.curl_requests.get")
        self.mock_get = self.patcher.start()
        self.addCleanup(self.patcher.stop)

    def test_processing_and_ready_token(self) -> None:
        self.mock_get.return_value = _json_resp({"errorId": 0, "status": "processing"})
        self.assertIsNone(poll_result("http://x", "t1"))
        self.mock_get.return_value = _json_resp({"errorId": 0, "status": "ready", "solution": {"token": "tok"}})
        self.assertEqual(poll_result("http://x", "t1"), "tok")

    def test_unsolvable_and_network_handling(self) -> None:
        self.mock_get.return_value = _json_resp({"errorId": 0, "status": "CAPTCHA_FAIL"})
        with self.assertRaises(UnsolvableError):
            poll_result("http://x", "t1")
        self.mock_get.side_effect = RuntimeError("boom")
        self.assertIsNone(poll_result("http://x", "t1"))


class SolveOneTest(unittest.TestCase):
    def setUp(self) -> None:
        self.get_patcher = mock.patch("services.solver.client.curl_requests.get")
        self.mock_get = self.get_patcher.start()
        self.addCleanup(self.get_patcher.stop)
        self.sleep_patcher = mock.patch("services.solver.client.time.sleep")
        self.sleep_patcher.start()
        self.addCleanup(self.sleep_patcher.stop)

    def test_direct_token_skips_polling(self) -> None:
        self.mock_get.return_value = _json_resp({"token": "tok"})
        self.assertEqual(solve_one("http://x", "https://e.com", "0xKEY"), "tok")
        self.assertEqual(self.mock_get.call_count, 1)

    def test_solve_one_deadline_and_cancellation(self) -> None:
        self.mock_get.return_value = _json_resp({"errorId": 0, "taskId": "t1"})
        fake_clock = _advancing_clock(1.0)
        with mock.patch("services.solver.client.time.monotonic", side_effect=fake_clock):
            with self.assertRaises(TurnstileTimeoutError):
                solve_one("http://x", "https://e.com", "0xKEY", deadline=0.5)

        event = threading.Event()
        event.set()
        with self.assertRaises(_RaceCancelled):
            solve_one("http://x", "https://e.com", "0xKEY", stop_event=event)


class SolveTurnstileTest(unittest.TestCase):
    def setUp(self) -> None:
        solver_registry._solver_health.clear()
        self.cfg_patcher = mock.patch.object(solver_registry.config, "turnstile_config_value")
        self.mock_cfg = self.cfg_patcher.start()
        self.addCleanup(self.cfg_patcher.stop)
        self.sleep_patcher = mock.patch("services.solver.registry.time.sleep")
        self.sleep_patcher.start()
        self.addCleanup(self.sleep_patcher.stop)
        self._set_config()

    def _set_config(self, *, solver_urls: object = None) -> None:
        urls = ["http://127.0.0.1:5072"] if solver_urls is None else solver_urls
        self.mock_cfg.side_effect = lambda key, default=None: urls if key == "solver_urls" else default

    def test_empty_sitekey_returns_empty(self) -> None:
        self.assertEqual(solve_turnstile("https://example.com", ""), "")
        self.mock_cfg.assert_not_called()

    def test_empty_solver_urls_falls_back_to_default(self) -> None:
        self._set_config(solver_urls=[])
        seen: list[str] = []

        def fake_solve_one(base_url, page_url, site_key, action=None, proxy=None, **kwargs):
            seen.append(base_url)
            return "tok"

        with mock.patch.object(solver_registry, "solve_one", side_effect=fake_solve_one):
            self.assertEqual(solve_turnstile("https://example.com", "0xKEY"), "tok")
        self.assertEqual(seen, solver_registry.DEFAULT_SOLVER_URLS)

    def test_register_proxy_is_passed_to_only_local_solver(self) -> None:
        seen: list[tuple[str, str | None]] = []

        def fake_solve_one(base_url, page_url, site_key, action=None, proxy=None, **kwargs):
            seen.append((base_url, proxy))
            return "tok"

        with mock.patch.object(solver_registry, "solve_one", side_effect=fake_solve_one), mock.patch.object(
            solver_registry, "curl_requests", create=True
        ) as mock_requests:
            self.assertEqual(
                solve_turnstile("https://example.com", "0xKEY", proxy="http://proxy-1:8118"),
                "tok",
            )
        self.assertEqual(seen, [("http://127.0.0.1:5072", "http://proxy-1:8118")])
        self.assertFalse(hasattr(mock_requests, "post") and mock_requests.post.called)

    def test_no_proxy_uses_solver_direct_egress(self) -> None:
        seen: list[str | None] = []

        def fake_solve_one(base_url, page_url, site_key, action=None, proxy=None, **kwargs):
            seen.append(proxy)
            return "tok"

        with mock.patch.object(solver_registry, "solve_one", side_effect=fake_solve_one):
            solve_turnstile("https://example.com", "0xKEY")
        self.assertEqual(seen, [None])

    def test_action_fallback_on_unsolvable(self) -> None:
        calls: list[str | None] = []

        def fake_solve_one(base_url, page_url, site_key, action=None, proxy=None, **kwargs):
            calls.append(action)
            if action == "signup":
                raise UnsolvableError("CAPTCHA_FAIL")
            return "token-no-action"

        with mock.patch.object(solver_registry, "solve_one", side_effect=fake_solve_one):
            self.assertEqual(solve_turnstile("https://example.com", "0xKEY", action="signup"), "token-no-action")
        self.assertEqual(calls, ["signup", None])

    def test_action_timeout_does_not_fallback(self) -> None:
        mock_solve = mock.Mock(side_effect=TurnstileTimeoutError("timeout"))
        with mock.patch.object(solver_registry, "solve_one", mock_solve):
            with self.assertRaises(TurnstileTimeoutError):
                solve_turnstile("https://example.com", "0xKEY", action="signup")
        self.assertEqual(mock_solve.call_count, 2)

    def test_solver_urls_csv_split(self) -> None:
        self._set_config(solver_urls="http://a:5072,http://b:5072")
        seen: list[str] = []

        def fake_solve_one(base_url, page_url, site_key, action=None, proxy=None, **kwargs):
            seen.append(base_url)
            return "tok"

        with mock.patch.object(solver_registry, "solve_one", side_effect=fake_solve_one):
            self.assertEqual(solve_turnstile("https://example.com", "0xKEY"), "tok")
        self.assertEqual(sorted(seen), ["http://a:5072", "http://b:5072"])


class RaceAggregationTest(unittest.TestCase):
    def setUp(self) -> None:
        solver_registry._solver_health.clear()

    def test_unsolvable_priority_over_timeout(self) -> None:
        def fake_solve_one(base_url, page_url, site_key, action=None, proxy=None, **kwargs):
            if base_url.endswith(":5073"):
                time.sleep(0.05)
                raise TurnstileTimeoutError("timeout")
            raise UnsolvableError("CAPTCHA_FAIL")

        with mock.patch.object(solver_registry, "solve_one", side_effect=fake_solve_one):
            with self.assertRaises(UnsolvableError):
                solver_registry._race_local_solvers(
                    "https://example.com", "0xKEY", None, None, ["http://a:5072", "http://b:5073"]
                )


class ConfigMethodTest(unittest.TestCase):
    def _bare_store(self, data: dict[str, object]):
        from services.config import ConfigStore

        store = ConfigStore.__new__(ConfigStore)
        store.reload_if_changed = mock.Mock()
        store.data = data
        return store

    def test_reads_solver_urls_and_ignores_legacy_cloud_keys(self) -> None:
        store = self._bare_store(
            {"turnstile": {"solver_urls": ["http://a:5072"], "capsolver_key": "old-key"}}
        )
        self.assertEqual(store.turnstile_config()["solver_urls"], ["http://a:5072"])
        self.assertEqual(store.turnstile_config_value("capsolver_key"), "old-key")

    def test_missing_namespace_returns_empty(self) -> None:
        store = self._bare_store({})
        self.assertEqual(store.turnstile_config(), {})
        self.assertEqual(store.turnstile_config_value("solver_urls", []), [])


if __name__ == "__main__":
    unittest.main()
