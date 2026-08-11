"""硬积分渠道「余额感知选号」公共契约测试。

锁死的是整个硬积分渠道家族共用的调度行为，不是 vivify 的私事：
- 余额 < 该渠道最便宜一档 → 不进候选（不派单）
- 按「本次费用」精确判断：6 分号可接 1K(6)、拒 2K(10)/4K(16)
- 费用/余额未知（meter 缺省或返回 None）→ 不预筛，退回现状
- 余额已超「余额有效期」→ 视为待确认 → 不据此拦截

全程离线、假账号、不发任何网络请求，不消耗积分。
"""

from __future__ import annotations

import os
import unittest
from datetime import datetime, timedelta, timezone

os.environ.setdefault("CHATGPT2API_AUTH_KEY", "test-auth")

from services.account_service import AccountService
from services.backends.vivify_meter import vivify_meter
from services.channels.meter import BaseMeter
from services.protocol.conversation_types import ConversationRequest


def _fresh() -> str:
    return datetime.now(timezone.utc).isoformat()


def _stale() -> str:
    return (datetime.now(timezone.utc) - timedelta(hours=2)).isoformat()


def _vivify_account(balance: int, *, checked_at: str | None = None) -> dict:
    return {
        "email": "a@example.com",
        "source_type": "vivify",
        "status": "正常",
        "remaining_credits": balance,
        "credits": {"remaining": balance, "available": balance},
        "last_credits_checked_at": checked_at if checked_at is not None else _fresh(),
    }


class VivifyMeterTests(unittest.TestCase):
    """meter 的 4 个问题：cost_of / balance_of / min_cost / is_exhausted_error。"""

    def test_cost_of_by_resolution(self) -> None:
        def req(**kw) -> ConversationRequest:
            return ConversationRequest(model="vivify-gpt-image-2", prompt="x", n=1, **kw)

        self.assertEqual(vivify_meter.cost_of(req(size="1024x1024")), 6)
        self.assertEqual(vivify_meter.cost_of(req(size="2048x2048")), 10)
        self.assertEqual(vivify_meter.cost_of(req(size="3840x2160")), 16)

    def test_cost_of_unknown_model_returns_none(self) -> None:
        # 完全非 vivify 前缀的模型 → resolve 返回 None → cost_of None（不预筛）
        req = ConversationRequest(model="some-other-model", prompt="x", n=1)
        self.assertIsNone(vivify_meter.cost_of(req))

    def test_cost_of_vivify_prefix_falls_back_to_default(self) -> None:
        # vivify- 前缀但未知型号 → 落到默认 1K=6
        req = ConversationRequest(model="vivify-unknown-x", prompt="x", n=1)
        self.assertEqual(vivify_meter.cost_of(req), 6)

    def test_balance_of_reads_remaining(self) -> None:
        self.assertEqual(vivify_meter.balance_of(_vivify_account(7)), 7)
        self.assertEqual(vivify_meter.balance_of({"remaining_credits": 0}), 0)

    def test_min_cost_is_cheapest_tier(self) -> None:
        self.assertEqual(vivify_meter.min_cost(), 6)


class CanAffordContractTests(unittest.TestCase):
    """公共契约：余额不足不派单；按本次费用判断；未知则放行。"""

    def _affords(self, account: dict, required: int | None) -> bool:
        return AccountService._account_affords_required_credits(account, required)

    def test_zero_and_two_credits_rejected(self) -> None:
        # 0 分、2 分都 < min_cost(6)，1K(6) 也不能派
        self.assertFalse(self._affords(_vivify_account(0), 6))
        self.assertFalse(self._affords(_vivify_account(2), 6))

    def test_six_credits_affords_1k_not_2k(self) -> None:
        acc = _vivify_account(6)
        self.assertTrue(self._affords(acc, 6))    # 可接 1K
        self.assertFalse(self._affords(acc, 10))  # 拒 2K
        self.assertFalse(self._affords(acc, 16))  # 拒 4K

    def test_twelve_credits_affords_all_single(self) -> None:
        acc = _vivify_account(12)
        self.assertTrue(self._affords(acc, 6))
        self.assertTrue(self._affords(acc, 10))
        self.assertFalse(self._affords(acc, 16))  # 12 < 16

    def test_required_none_disables_prefilter(self) -> None:
        # 费用未知 → 不预筛，任何余额都放行（退回现状）
        self.assertTrue(self._affords(_vivify_account(0), None))
        self.assertTrue(self._affords(_vivify_account(2), None))

    def test_stale_balance_not_used_for_blocking(self) -> None:
        # 余额已超有效期 → 待确认 → 不据此拦截（即便显示 2 分）
        stale_poor = _vivify_account(2, checked_at=_stale())
        self.assertTrue(self._affords(stale_poor, 6))

    def test_missing_timestamp_not_blocked(self) -> None:
        acc = _vivify_account(2)
        acc["last_credits_checked_at"] = None
        self.assertTrue(self._affords(acc, 6))

    def test_non_credits_channel_unaffected(self) -> None:
        # ChatGPT（quota 渠道）无 meter → 不预筛
        chatgpt_acc = {"source_type": "web", "status": "正常", "quota": 0}
        self.assertTrue(self._affords(chatgpt_acc, 6))

    def test_unknown_source_type_no_meter(self) -> None:
        acc = {"source_type": "no-such-channel", "status": "正常", "remaining_credits": 0,
               "last_credits_checked_at": _fresh()}
        self.assertTrue(self._affords(acc, 6))


class BaseMeterDefaultTests(unittest.TestCase):
    """新渠道零配置（默认 BaseMeter）→ 不预筛，永不阻塞接入。"""

    def test_default_meter_no_prefilter(self) -> None:
        meter = BaseMeter()
        self.assertIsNone(meter.cost_of(None))
        self.assertIsNone(meter.balance_of({}))
        self.assertEqual(meter.min_cost(), 1)
        self.assertTrue(meter.can_afford({}, 999))  # 余额/费用未知 → 放行

    def test_custom_can_afford_override(self) -> None:
        # 渠道可整体覆盖 can_afford（留底 20%）
        class ConservativeMeter(BaseMeter):
            def balance_of(self, account):
                return account.get("remaining_credits")

            def can_afford(self, account, cost):
                bal = self.balance_of(account)
                if bal is None or cost is None:
                    return True
                return bal >= cost * 1.2

        meter = ConservativeMeter()
        self.assertFalse(meter.can_afford({"remaining_credits": 10}, 10))  # 10 < 12
        self.assertTrue(meter.can_afford({"remaining_credits": 12}, 10))   # 12 >= 12


if __name__ == "__main__":
    unittest.main()
