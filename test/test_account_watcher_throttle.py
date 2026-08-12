"""账号巡检 watcher 按渠道 probe_interval 节流（离线 mock，不发网络）。"""

from __future__ import annotations

import os
import unittest
from unittest.mock import patch

os.environ.setdefault("CHATGPT2API_AUTH_KEY", "test-auth")

from api import support as support_mod
from services.config import config


class ChannelProbeIntervalConfigTests(unittest.TestCase):
    """config.channel_probe_interval_minutes 回落行为（watcher 依赖）。"""

    def setUp(self) -> None:
        self._saved = dict(config.data)

    def tearDown(self) -> None:
        config.data.clear()
        config.data.update(self._saved)

    def test_chatgpt_falls_back_to_refresh_account_interval_minute(self) -> None:
        config.data["refresh_account_interval_minute"] = 7
        config.data.pop("channels", None)
        self.assertEqual(config.channel_probe_interval_minutes("chatgpt"), 7)
        self.assertEqual(support_mod._watcher_channel_interval_seconds("chatgpt"), 7 * 60)

    def test_new_channel_unset_defaults_to_30(self) -> None:
        config.data.pop("channels", None)
        self.assertEqual(config.channel_probe_interval_minutes("brand-new-channel"), 30)
        self.assertEqual(
            support_mod._watcher_channel_interval_seconds("brand-new-channel"),
            30 * 60,
        )


class WatcherTickSecondsTests(unittest.TestCase):
    def setUp(self) -> None:
        self._saved = dict(config.data)

    def tearDown(self) -> None:
        config.data.clear()
        config.data.update(self._saved)

    def test_tick_is_min_interval_with_floor_60(self) -> None:
        config.data["refresh_account_interval_minute"] = 5  # chatgpt → 5min
        config.data["channels"] = {
            "vivify": {"probe_interval_minutes": 30},
            "firefly": {"probe_interval_minutes": 45},
        }
        # min=5min=300s > 60 → 300
        self.assertEqual(
            support_mod._watcher_tick_seconds(["chatgpt", "vivify", "firefly"]),
            300,
        )

    def test_tick_floor_60_when_all_short(self) -> None:
        config.data["channels"] = {
            "chatgpt": {"probe_interval_minutes": 1},
        }
        # 1min=60s → floor 60
        self.assertEqual(support_mod._watcher_tick_seconds(["chatgpt"]), 60)


class PartitionTokensByChannelDueTests(unittest.TestCase):
    def setUp(self) -> None:
        self._saved = dict(config.data)
        # chatgpt 5min，vivify 30min
        config.data["refresh_account_interval_minute"] = 5
        config.data["channels"] = {
            "vivify": {"probe_interval_minutes": 30},
            "firefly": {"probe_interval_minutes": 30},
        }
        self.channel_of = {
            "tok-cg-1": "chatgpt",
            "tok-cg-2": "chatgpt",
            "tok-vv-1": "vivify",
            "tok-ff-1": "firefly",
        }

    def tearDown(self) -> None:
        config.data.clear()
        config.data.update(self._saved)

    def _resolve(self, token: str) -> str:
        return self.channel_of.get(token, "chatgpt")

    def test_channel_not_due_tokens_excluded(self) -> None:
        """渠道间隔未到 → 该渠道 token 不进本轮 refresh。"""
        last_run = {
            "chatgpt": 1_000.0,
            "vivify": 1_000.0,  # 刚探过
        }
        # 现在距离 chatgpt 已过 5min+，vivify 只过了 1min（未到 30）
        now = 1_000.0 + 6 * 60
        tokens = ["tok-cg-1", "tok-vv-1"]
        due, counts, skipped = support_mod._partition_tokens_by_channel_due(
            tokens,
            resolve_channel=self._resolve,
            now=now,
            last_run=last_run,
        )
        self.assertEqual(due, ["tok-cg-1"])
        self.assertEqual(counts, {"chatgpt": 1})
        self.assertEqual(skipped, ["vivify"])

    def test_channel_due_tokens_included(self) -> None:
        """渠道间隔到点 → 进 refresh。"""
        last_run = {
            "chatgpt": 1_000.0,
            "vivify": 1_000.0,
        }
        # vivify 30min 已到
        now = 1_000.0 + 31 * 60
        tokens = ["tok-cg-1", "tok-cg-2", "tok-vv-1"]
        due, counts, skipped = support_mod._partition_tokens_by_channel_due(
            tokens,
            resolve_channel=self._resolve,
            now=now,
            last_run=last_run,
        )
        self.assertEqual(set(due), {"tok-cg-1", "tok-cg-2", "tok-vv-1"})
        self.assertEqual(counts, {"chatgpt": 2, "vivify": 1})
        self.assertEqual(skipped, [])

    def test_never_run_channel_is_due(self) -> None:
        """从未探过的渠道视为到点。"""
        due, counts, skipped = support_mod._partition_tokens_by_channel_due(
            ["tok-ff-1"],
            resolve_channel=self._resolve,
            now=5_000.0,
            last_run={},
        )
        self.assertEqual(due, ["tok-ff-1"])
        self.assertEqual(counts, {"firefly": 1})
        self.assertEqual(skipped, [])

    def test_mixed_due_and_skip(self) -> None:
        last_run = {
            "chatgpt": 1_000.0,  # 5min 间隔
            "vivify": 1_000.0,  # 30min
            "firefly": 1_000.0,
        }
        now = 1_000.0 + 10 * 60  # chatgpt 到点，旁路未到
        tokens = ["tok-cg-1", "tok-vv-1", "tok-ff-1"]
        due, counts, skipped = support_mod._partition_tokens_by_channel_due(
            tokens,
            resolve_channel=self._resolve,
            now=now,
            last_run=last_run,
        )
        self.assertEqual(due, ["tok-cg-1"])
        self.assertEqual(counts, {"chatgpt": 1})
        self.assertEqual(set(skipped), {"vivify", "firefly"})


class IsChannelProbeDueTests(unittest.TestCase):
    def setUp(self) -> None:
        self._saved = dict(config.data)
        config.data["refresh_account_interval_minute"] = 5
        config.data["channels"] = {"vivify": {"probe_interval_minutes": 30}}

    def tearDown(self) -> None:
        config.data.clear()
        config.data.update(self._saved)

    def test_due_when_elapsed_ge_interval(self) -> None:
        last_run = {"vivify": 100.0}
        self.assertTrue(
            support_mod._is_channel_probe_due(
                "vivify",
                now=100.0 + 30 * 60,
                last_run=last_run,
            )
        )

    def test_not_due_when_elapsed_lt_interval(self) -> None:
        last_run = {"vivify": 100.0}
        self.assertFalse(
            support_mod._is_channel_probe_due(
                "vivify",
                now=100.0 + 10 * 60,
                last_run=last_run,
            )
        )


class WatcherWorkerThrottleIntegrationTests(unittest.TestCase):
    """模拟一轮 worker 逻辑：未到点渠道不进 refresh_accounts。"""

    def setUp(self) -> None:
        self._saved = dict(config.data)
        self._saved_last = dict(support_mod._account_watcher_channel_last_run)
        support_mod._account_watcher_channel_last_run.clear()
        config.data["refresh_account_interval_minute"] = 5
        config.data["channels"] = {"vivify": {"probe_interval_minutes": 30}}

    def tearDown(self) -> None:
        config.data.clear()
        config.data.update(self._saved)
        support_mod._account_watcher_channel_last_run.clear()
        support_mod._account_watcher_channel_last_run.update(self._saved_last)

    def test_worker_filters_by_channel_interval(self) -> None:
        accounts = {
            "tok-cg": {"access_token": "tok-cg", "source_type": "web", "status": "限流"},
            "tok-vv": {"access_token": "tok-vv", "source_type": "vivify", "status": "限流"},
        }
        # vivify 刚探过，chatgpt 未记录 → chatgpt 到点
        support_mod._account_watcher_channel_last_run["vivify"] = time_now = 10_000.0

        refreshed: list[list[str]] = []

        def fake_refresh(tokens):
            refreshed.append(list(tokens))
            return {"ok": True}

        with (
            patch.object(support_mod.account_service, "list_limited_tokens", return_value=["tok-cg", "tok-vv"]),
            patch.object(support_mod.account_service, "list_normal_tokens", return_value=[]),
            patch.object(support_mod.account_service, "list_expiring_access_tokens", return_value=[]),
            patch.object(support_mod.account_service, "list_refresh_token_keepalive_tokens", return_value=[]),
            patch.object(support_mod.account_service, "get_account", side_effect=lambda t: accounts.get(t)),
            patch.object(support_mod.account_service, "refresh_accounts", side_effect=fake_refresh),
            patch.object(support_mod.time, "time", return_value=time_now + 60),  # 仅过 1 分钟
            patch.object(support_mod, "_watcher_tick_seconds", return_value=60),
        ):
            stop = support_mod.Event()
            # 跑一轮后立刻停：worker 先执行 body，再 wait
            # 用 side_effect 在 wait 时 set stop
            def wait_once(seconds):
                stop.set()
                return True

            with patch.object(stop, "wait", side_effect=wait_once):
                thread = support_mod.start_limited_account_watcher(stop)
                thread.join(timeout=2)

        self.assertEqual(len(refreshed), 1)
        self.assertEqual(refreshed[0], ["tok-cg"])
        self.assertNotIn("tok-vv", refreshed[0])
        # chatgpt 应写入 last_run；vivify 保持原值（本轮跳过未改）
        self.assertIn("chatgpt", support_mod._account_watcher_channel_last_run)
        self.assertEqual(support_mod._account_watcher_channel_last_run["vivify"], time_now)


if __name__ == "__main__":
    unittest.main()
