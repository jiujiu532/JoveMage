"""公共 Turnstile 求解客户端单测。

所有 HTTP 一律 ``unittest.mock`` 打桩，不打真实网络；不依赖 config.json 真实内容
（通过 patch ``turnstile_config_value`` 控制配置）。文件顶部先设置 auth-key 再 import services。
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
    CLOUD_ONLY,
    LOCAL_ONLY,
    TurnstileError,
    TurnstileTimeoutError,
    UnsolvableError,
    is_unsolvable,
    normalize_order,
    poll_result,
    solve_one,
    solve_turnstile,
    submit_solver,
)
from services.solver.client import _DirectToken, _RaceCancelled  # noqa: E402
import services.solver.client as solver_client  # noqa: E402
import services.solver.registry as solver_registry  # noqa: E402


def _json_resp(payload: object):
    """构造 curl_cffi 响应的 mock 替身（只需 ``.json()``）。"""
    return SimpleNamespace(json=lambda: payload)


def _advancing_clock(step: float):
    """返回每次调用 +step 的假 ``time.monotonic``（用于快速耗尽墙钟预算）。"""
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
        self.assertTrue(is_unsolvable("WORKERS COULD NOT SOLVE"))
        self.assertTrue(is_unsolvable(UnsolvableError("CAPTCHA_FAIL")))
        self.assertTrue(is_unsolvable(ValueError("WORKERS COULD NOT SOLVE")))
        self.assertFalse(is_unsolvable("timeout"))
        self.assertFalse(is_unsolvable("not found"))
        self.assertFalse(is_unsolvable(TurnstileTimeoutError("timeout")))


class SubmitTest(unittest.TestCase):
    """submit_solver：taskId/task_id、直接 token、errorId、无 task 等响应解析。"""

    def setUp(self) -> None:
        self.patcher = mock.patch("services.solver.client.curl_requests.get")
        self.mock_get = self.patcher.start()
        self.addCleanup(self.patcher.stop)

    def test_submit_returns_task_id(self) -> None:
        self.mock_get.return_value = _json_resp({"errorId": 0, "taskId": "task-123"})
        result = submit_solver("http://127.0.0.1:5072", "https://example.com/signup", "0xKEY", action="signup")
        self.assertEqual(result, "task-123")
        url = self.mock_get.call_args.args[0]
        self.assertIn("url=https%3A%2F%2Fexample.com%2Fsignup", url)
        self.assertIn("sitekey=0xKEY", url)
        self.assertIn("action=signup", url)
        # 提交短超时 10s
        self.assertEqual(self.mock_get.call_args.kwargs["timeout"], 10.0)

    def test_submit_accepts_task_id_underscore(self) -> None:
        self.mock_get.return_value = _json_resp({"task_id": "t1"})
        self.assertEqual(submit_solver("http://x", "https://e.com", "k"), "t1")

    def test_submit_direct_token_top_level(self) -> None:
        self.mock_get.return_value = _json_resp({"token": "tok-1"})
        result = submit_solver("http://x", "https://e.com", "k")
        self.assertIsInstance(result, _DirectToken)
        self.assertEqual(str(result), "tok-1")

    def test_submit_direct_token_in_solution(self) -> None:
        self.mock_get.return_value = _json_resp({"solution": {"token": "tok-2"}})
        result = submit_solver("http://x", "https://e.com", "k")
        self.assertIsInstance(result, _DirectToken)
        self.assertEqual(str(result), "tok-2")

    def test_submit_error_id_raises(self) -> None:
        self.mock_get.return_value = _json_resp({"errorId": 500, "errorDescription": "boom"})
        with self.assertRaises(TurnstileError):
            submit_solver("http://x", "https://e.com", "k")

    def test_submit_no_task_id_raises(self) -> None:
        self.mock_get.return_value = _json_resp({"errorId": 0})
        with self.assertRaises(TurnstileError):
            submit_solver("http://x", "https://e.com", "k")

    def test_submit_network_error_wrapped(self) -> None:
        self.mock_get.side_effect = RuntimeError("conn refused")
        with self.assertRaises(TurnstileError):
            submit_solver("http://x", "https://e.com", "k")

    def test_proxy_param_passed(self) -> None:
        self.mock_get.return_value = _json_resp({"taskId": "t"})
        submit_solver("http://x", "https://e.com", "k", proxy="socks5h://1.2.3.4:1080")
        url = self.mock_get.call_args.args[0]
        self.assertIn("proxy=socks5h%3A%2F%2F1.2.3.4%3A1080", url)


class PollResultTest(unittest.TestCase):
    """poll_result：processing、not found 续等、CAPTCHA_FAIL、三种 token 路径。"""

    def setUp(self) -> None:
        self.patcher = mock.patch("services.solver.client.curl_requests.get")
        self.mock_get = self.patcher.start()
        self.addCleanup(self.patcher.stop)

    def test_processing_returns_none(self) -> None:
        self.mock_get.return_value = _json_resp({"errorId": 0, "status": "processing"})
        self.assertIsNone(poll_result("http://x", "t1"))

    def test_ready_without_token_returns_none(self) -> None:
        self.mock_get.return_value = _json_resp({"errorId": 0, "status": "ready"})
        self.assertIsNone(poll_result("http://x", "t1"))

    def test_solution_token(self) -> None:
        self.mock_get.return_value = _json_resp({"errorId": 0, "status": "ready", "solution": {"token": "tok"}})
        self.assertEqual(poll_result("http://x", "t1"), "tok")

    def test_solution_value(self) -> None:
        self.mock_get.return_value = _json_resp({"errorId": 0, "status": "ready", "solution": {"value": "v"}})
        self.assertEqual(poll_result("http://x", "t1"), "v")

    def test_top_level_token(self) -> None:
        self.mock_get.return_value = _json_resp({"errorId": 0, "status": "ready", "token": "t"})
        self.assertEqual(poll_result("http://x", "t1"), "t")

    def test_top_level_value(self) -> None:
        self.mock_get.return_value = _json_resp({"errorId": 0, "status": "ready", "value": "v"})
        self.assertEqual(poll_result("http://x", "t1"), "v")

    def test_not_found_continues(self) -> None:
        self.mock_get.return_value = _json_resp({"errorId": 1, "errorDescription": "task not found"})
        self.assertIsNone(poll_result("http://x", "t1"))

    def test_captcha_fail_raises_unsolvable(self) -> None:
        self.mock_get.return_value = _json_resp({"errorId": 0, "status": "CAPTCHA_FAIL"})
        with self.assertRaises(UnsolvableError):
            poll_result("http://x", "t1")

    def test_unsolvable_error_description(self) -> None:
        self.mock_get.return_value = _json_resp(
            {"errorId": 100, "errorCode": "ERROR_CAPTCHA_UNSOLVABLE"}
        )
        with self.assertRaises(UnsolvableError):
            poll_result("http://x", "t1")

    def test_other_error_id_raises(self) -> None:
        self.mock_get.return_value = _json_resp({"errorId": 500, "errorDescription": "internal"})
        with self.assertRaises(TurnstileError):
            poll_result("http://x", "t1")

    def test_network_error_returns_none(self) -> None:
        self.mock_get.side_effect = RuntimeError("boom")
        self.assertIsNone(poll_result("http://x", "t1"))

    def test_json_error_returns_none(self) -> None:
        self.mock_get.return_value = SimpleNamespace(json=mock.Mock(side_effect=ValueError("bad json")))
        self.assertIsNone(poll_result("http://x", "t1"))


class SolveOneTest(unittest.TestCase):
    """solve_one：提交+轮询循环；直接 token 免轮询；超时；stop_event 取消。"""

    def setUp(self) -> None:
        self.get_patcher = mock.patch("services.solver.client.curl_requests.get")
        self.mock_get = self.get_patcher.start()
        self.addCleanup(self.get_patcher.stop)
        self.sleep_patcher = mock.patch("services.solver.client.time.sleep")
        self.sleep_patcher.start()
        self.addCleanup(self.sleep_patcher.stop)

    def test_direct_token_skips_polling(self) -> None:
        self.mock_get.return_value = _json_resp({"token": "tok"})
        result = solve_one("http://x", "https://e.com", "0xKEY")
        self.assertEqual(result, "tok")
        self.assertEqual(self.mock_get.call_count, 1)

    def test_polls_until_ready(self) -> None:
        self.mock_get.return_value = SimpleNamespace(
            json=mock.Mock(
                side_effect=[
                    {"errorId": 0, "taskId": "t1"},
                    {"errorId": 0, "status": "processing"},
                    {"errorId": 0, "status": "processing"},
                    {"errorId": 0, "status": "ready", "solution": {"token": "tok"}},
                ]
            )
        )
        result = solve_one("http://x", "https://e.com", "0xKEY", max_polls=10)
        self.assertEqual(result, "tok")
        self.assertEqual(self.mock_get.call_count, 4)

    def test_timeout_raises(self) -> None:
        self.mock_get.return_value = SimpleNamespace(
            json=mock.Mock(
                side_effect=[
                    {"errorId": 0, "taskId": "t1"},
                    {"errorId": 0, "status": "processing"},
                ]
            )
        )
        with self.assertRaises(TurnstileTimeoutError):
            solve_one("http://x", "https://e.com", "0xKEY", max_polls=2, poll_interval=0.01)

    def test_stop_event_cancels(self) -> None:
        event = threading.Event()
        event.set()
        self.mock_get.return_value = _json_resp({"errorId": 0, "taskId": "t1"})
        with self.assertRaises(_RaceCancelled):
            solve_one("http://x", "https://e.com", "0xKEY", stop_event=event)

    def test_solve_one_respects_deadline(self) -> None:
        """deadline 已到时，solve_one 不进轮询直接抛超时，不跑满 max_polls。"""
        self.mock_get.return_value = _json_resp({"errorId": 0, "taskId": "t1"})
        fake_clock = _advancing_clock(1.0)  # submit 后首次读取即超 budget
        with mock.patch("services.solver.client.time.monotonic", side_effect=fake_clock):
            with self.assertRaises(TurnstileTimeoutError):
                solve_one("http://x", "https://e.com", "0xKEY", max_polls=30, deadline=0.5)
        # 只提交（1 次 get），未进入轮询
        self.assertEqual(self.mock_get.call_count, 1)


class SolveTurnstileTest(unittest.TestCase):
    """solve_turnstile：空 sitekey、order 归一化、fail fast、action 两级回退、云串行、代理三态。"""

    def setUp(self) -> None:
        # 清空本地 solver 健康记录，避免用例间互相触发冷却
        solver_registry._solver_health.clear()
        self.cfg_patcher = mock.patch.object(solver_registry.config, "turnstile_config_value")
        self.mock_cfg = self.cfg_patcher.start()
        self.addCleanup(self.cfg_patcher.stop)
        self.sleep_patcher = mock.patch("services.solver.registry.time.sleep")
        self.sleep_patcher.start()
        self.addCleanup(self.sleep_patcher.stop)

    def _set_config(self, **overrides: object) -> None:
        defaults: dict[str, object] = {
            "solver_urls": ["http://127.0.0.1:5072"],
            "solve_order": "local_then_cloud",
            "capsolver_key": "",
            "yescaptcha_key": "",
            "solver_proxy": "",
        }
        defaults.update(overrides)
        self.mock_cfg.side_effect = lambda key, default=None: defaults.get(key, default)

    def test_empty_sitekey_returns_empty(self) -> None:
        self.assertEqual(solve_turnstile("https://example.com", ""), "")
        # 空 sitekey 不上 solver：配置读取都不应被调用
        self.mock_cfg.assert_not_called()

    def test_order_normalization(self) -> None:
        self.assertEqual(normalize_order(""), "local_then_cloud")
        self.assertEqual(normalize_order(None), "local_then_cloud")
        self.assertEqual(normalize_order("CLOUD_ONLY"), "cloud_only")
        self.assertEqual(normalize_order("Cloud-Only"), "local_then_cloud")
        self.assertEqual(normalize_order("bogus"), "local_then_cloud")
        for order in ("local_then_cloud", "cloud_then_local", "local_only", "cloud_only"):
            self.assertEqual(normalize_order(order), order)

    def test_local_only_no_url_fail_fast(self) -> None:
        self._set_config(solver_urls=[], solve_order="local_only")
        with self.assertRaises(TurnstileError):
            solve_turnstile("https://example.com", "0xKEY")

    def test_cloud_only_no_key_fail_fast(self) -> None:
        self._set_config(solver_urls=[], solve_order="cloud_only")
        with self.assertRaises(TurnstileError):
            solve_turnstile("https://example.com", "0xKEY")

    def test_action_fallback_on_unsolvable(self) -> None:
        """带 action UnsolvableError → 降级不带 action 成功。"""
        self._set_config(solver_urls=["http://127.0.0.1:5072"], solve_order="local_only")
        calls: list[str | None] = []

        def fake_solve_one(base_url, page_url, site_key, action=None, proxy=None, **kwargs):
            calls.append(action)
            if action == "signup":
                raise UnsolvableError("CAPTCHA_FAIL")
            return "token-no-action"

        with mock.patch.object(solver_registry, "solve_one", side_effect=fake_solve_one):
            result = solve_turnstile("https://example.com", "0xKEY", action="signup")
        self.assertEqual(result, "token-no-action")
        self.assertEqual(calls, ["signup", None])

    def test_action_timeout_no_fallback(self) -> None:
        """带 action 超时 → 不降级直接失败。"""
        self._set_config(solver_urls=["http://127.0.0.1:5072"], solve_order="local_only")
        mock_solve = mock.Mock(side_effect=TurnstileTimeoutError("timeout"))
        with mock.patch.object(solver_registry, "solve_one", mock_solve):
            with self.assertRaises(TurnstileTimeoutError):
                solve_turnstile("https://example.com", "0xKEY", action="signup")
        # 带 action 第一级 2 次 attempt 后直接失败，未降级不带 action
        self.assertEqual(mock_solve.call_count, 2)
        for call in mock_solve.call_args_list:
            self.assertEqual(call.kwargs.get("action"), "signup")

    def test_local_unsolvable_does_not_hit_cloud(self) -> None:
        """本地判不可解 → 不上云，直接走 action 降级。"""
        self._set_config(
            solver_urls=["http://127.0.0.1:5072"],
            solve_order="local_then_cloud",
            capsolver_key="cap-key",
            yescaptcha_key="",
        )
        calls: list[str | None] = []

        def fake_solve_one(base_url, page_url, site_key, action=None, proxy=None, **kwargs):
            calls.append(action)
            if action == "signup":
                raise UnsolvableError("CAPTCHA_FAIL")
            return "no-action-token"

        with mock.patch.object(solver_registry, "solve_one", side_effect=fake_solve_one), mock.patch.object(
            solver_registry.curl_requests, "post"
        ) as mock_post:
            result = solve_turnstile("https://example.com", "0xKEY", action="signup")
        self.assertEqual(result, "no-action-token")
        self.assertEqual(calls, ["signup", None])
        # 云从未被调用（Unsolvable 不上云）
        mock_post.assert_not_called()

    def test_local_then_cloud_falls_back_to_cloud(self) -> None:
        """默认 order：本地失败（超时）→ 云兜底成功。"""
        self._set_config(
            solver_urls=["http://127.0.0.1:5072"],
            solve_order="local_then_cloud",
            capsolver_key="cap-key",
            yescaptcha_key="",
        )

        def fake_solve_one(base_url, page_url, site_key, action=None, proxy=None, **kwargs):
            raise TurnstileTimeoutError("local timeout")

        def fake_post(url, **kwargs):
            if "capsolver.com/createTask" in url:
                return _json_resp({"errorId": 0, "taskId": "cap-1"})
            if "capsolver.com/getTaskResult" in url:
                return _json_resp({"errorId": 0, "status": "ready", "solution": {"token": "cap-token"}})
            raise AssertionError(f"unexpected url: {url}")

        with mock.patch.object(solver_registry, "solve_one", side_effect=fake_solve_one), mock.patch.object(
            solver_registry.curl_requests, "post", side_effect=fake_post
        ):
            result = solve_turnstile("https://example.com", "0xKEY")
        self.assertEqual(result, "cap-token")

    def test_cloud_cascade_serial(self) -> None:
        """云兜底串行：CapSolver 失败才打 YesCaptcha。"""
        self._set_config(
            solver_urls=[],
            solve_order="cloud_only",
            capsolver_key="cap-key",
            yescaptcha_key="yc-key",
        )
        calls: list[str] = []

        def fake_post(url, **kwargs):
            calls.append(url)
            if "capsolver.com/createTask" in url:
                return _json_resp({"errorId": 0, "taskId": "cap-1"})
            if "capsolver.com/getTaskResult" in url:
                raise RuntimeError("capsolver down")
            if "yescaptcha.com/createTask" in url:
                return _json_resp({"errorId": 0, "taskId": "yc-1"})
            if "yescaptcha.com/getTaskResult" in url:
                return _json_resp({"errorId": 0, "status": "ready", "solution": {"token": "yc-token"}})
            raise AssertionError(f"unexpected url: {url}")

        with mock.patch.object(solver_registry.curl_requests, "post", side_effect=fake_post):
            result = solve_turnstile("https://example.com", "0xKEY")
        self.assertEqual(result, "yc-token")
        self.assertIn("https://api.capsolver.com/createTask", calls)
        self.assertIn("https://api.capsolver.com/getTaskResult", calls)
        self.assertIn("https://api.yescaptcha.com/createTask", calls)
        self.assertIn("https://api.yescaptcha.com/getTaskResult", calls)
        # 串行：CapSolver 结果请求发生在 YesCaptcha 创建之前
        self.assertLess(
            calls.index("https://api.capsolver.com/getTaskResult"),
            calls.index("https://api.yescaptcha.com/createTask"),
        )

    def test_cloud_poll_stops_on_budget(self) -> None:
        """云 CapSolver 挂死（每次 poll 返回 processing）→ 预算耗尽即抛超时，不跑满轮次。"""
        self._set_config(
            solver_urls=[],
            solve_order="cloud_only",
            capsolver_key="cap-key",
            yescaptcha_key="",
        )
        poll_calls: list[str] = []

        def fake_post(url, **kwargs):
            if "createTask" in url:
                return _json_resp({"errorId": 0, "taskId": "cap-1"})
            if "getTaskResult" in url:
                poll_calls.append(url)
                return _json_resp({"errorId": 0, "status": "processing"})
            raise AssertionError(f"unexpected url: {url}")

        # 假时钟：每次读取 +0.1s 让 budget=1 快速耗尽；time.sleep 已被 setUp 打桩
        fake_clock = _advancing_clock(0.1)
        with (
            mock.patch.object(solver_registry.curl_requests, "post", side_effect=fake_post),
            mock.patch.object(solver_registry.time, "monotonic", side_effect=fake_clock),
        ):
            with self.assertRaises(TurnstileTimeoutError):
                solve_turnstile("https://example.com", "0xKEY", budget_seconds=1)
        # 远小于默认 40 轮 → 预算生效而非跑满
        self.assertLess(len(poll_calls), solver_registry._CAPSOLVER_MAX_POLLS)

    def test_yescaptcha_poll_stops_on_budget(self) -> None:
        """云 YesCaptcha 挂死 → 预算耗尽即抛超时。"""
        self._set_config(
            solver_urls=[],
            solve_order="cloud_only",
            capsolver_key="",
            yescaptcha_key="yc-key",
        )
        poll_calls: list[str] = []

        def fake_post(url, **kwargs):
            if "createTask" in url:
                return _json_resp({"errorId": 0, "taskId": "yc-1"})
            if "getTaskResult" in url:
                poll_calls.append(url)
                return _json_resp({"errorId": 0, "status": "processing"})
            raise AssertionError(f"unexpected url: {url}")

        fake_clock = _advancing_clock(0.1)
        with (
            mock.patch.object(solver_registry.curl_requests, "post", side_effect=fake_post),
            mock.patch.object(solver_registry.time, "monotonic", side_effect=fake_clock),
        ):
            with self.assertRaises(TurnstileTimeoutError):
                solve_turnstile("https://example.com", "0xKEY", budget_seconds=1)
        self.assertLess(len(poll_calls), solver_registry._YESCAPTCHA_MAX_POLLS)

    def test_proxy_explicit_beats_config(self) -> None:
        self._set_config(solver_urls=["http://127.0.0.1:5072"], solve_order="local_only", solver_proxy="socks5h://cfg:1080")
        seen: list[str | None] = []

        def fake_solve_one(base_url, page_url, site_key, action=None, proxy=None, **kwargs):
            seen.append(proxy)
            return "tok"

        with mock.patch.object(solver_registry, "solve_one", side_effect=fake_solve_one):
            solve_turnstile("https://example.com", "0xKEY", proxy="socks5h://exp:1080")
        self.assertEqual(seen, ["socks5h://exp:1080"])

    def test_proxy_config_fallback(self) -> None:
        self._set_config(solver_urls=["http://127.0.0.1:5072"], solve_order="local_only", solver_proxy="socks5h://cfg:1080")
        seen: list[str | None] = []

        def fake_solve_one(base_url, page_url, site_key, action=None, proxy=None, **kwargs):
            seen.append(proxy)
            return "tok"

        with mock.patch.object(solver_registry, "solve_one", side_effect=fake_solve_one):
            solve_turnstile("https://example.com", "0xKEY")
        self.assertEqual(seen, ["socks5h://cfg:1080"])

    def test_proxy_none_direct(self) -> None:
        self._set_config(solver_urls=["http://127.0.0.1:5072"], solve_order="local_only")
        seen: list[str | None] = []

        def fake_solve_one(base_url, page_url, site_key, action=None, proxy=None, **kwargs):
            seen.append(proxy)
            return "tok"

        with mock.patch.object(solver_registry, "solve_one", side_effect=fake_solve_one):
            solve_turnstile("https://example.com", "0xKEY")
        self.assertEqual(seen, [None])

    def test_solver_urls_csv_split(self) -> None:
        """solver_urls 支持逗号分隔字符串（settings 单元素内嵌逗号自动拆分）。"""
        self._set_config(
            solver_urls="http://a:5072,http://b:5072 ",
            solve_order="local_only",
        )
        seen: list[str] = []

        def fake_solve_one(base_url, page_url, site_key, action=None, proxy=None, **kwargs):
            seen.append(base_url)
            return "tok"

        with mock.patch.object(solver_registry, "solve_one", side_effect=fake_solve_one):
            result = solve_turnstile("https://example.com", "0xKEY")
        self.assertEqual(result, "tok")
        # 多 URL → 竞速线程并行；两个节点都会启动
        self.assertEqual(sorted(seen), ["http://a:5072", "http://b:5072"])


class RaceAggregationTest(unittest.TestCase):
    """多 URL 竞速全败时，UnsolvableError 优先于其它错误上抛（不被超时掩盖）。"""

    def setUp(self) -> None:
        # 清空本地 solver 健康记录，避免冷却拖慢
        solver_registry._solver_health.clear()

    def test_unsolvable_priority_over_timeout(self) -> None:
        """A 节点秒回不可解、B 节点晚超时 → 聚合仍抛 UnsolvableError。"""

        def fake_solve_one(base_url, page_url, site_key, action=None, proxy=None, **kwargs):
            if base_url.endswith(":5073"):  # B 节点：先睡再超时，保证后完成
                time.sleep(0.2)
                raise TurnstileTimeoutError("timeout")
            raise UnsolvableError("CAPTCHA_FAIL")  # A 节点：秒回不可解

        with mock.patch.object(solver_registry, "solve_one", side_effect=fake_solve_one):
            with self.assertRaises(UnsolvableError):
                solver_registry._race_local_solvers(
                    "https://example.com", "0xKEY", None, None,
                    ["http://a:5072", "http://b:5073"],
                )


class ConfigMethodTest(unittest.TestCase):
    """config.turnstile_config / turnstile_config_value 读取语义。"""

    def _bare_store(self, data: dict[str, object]):
        from services.config import ConfigStore

        store = ConfigStore.__new__(ConfigStore)
        # 绕过 reload_if_changed（裸实例缺 _lock / path），直接读 data
        store.reload_if_changed = mock.Mock()
        store.data = data
        return store

    def test_reads_turnstile_namespace(self) -> None:
        store = self._bare_store(
            {"turnstile": {"solver_urls": ["http://a:5072"], "solve_order": "cloud_only"}}
        )
        self.assertEqual(store.turnstile_config()["solver_urls"], ["http://a:5072"])
        self.assertEqual(store.turnstile_config_value("solve_order"), "cloud_only")
        self.assertEqual(store.turnstile_config_value("capsolver_key", "default-key"), "default-key")
        self.assertEqual(store.turnstile_config_value("missing"), None)

    def test_missing_namespace_returns_empty(self) -> None:
        store = self._bare_store({})
        self.assertEqual(store.turnstile_config(), {})
        self.assertEqual(store.turnstile_config_value("solve_order", "local_then_cloud"), "local_then_cloud")


if __name__ == "__main__":
    unittest.main()
