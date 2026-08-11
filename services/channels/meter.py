"""硬积分渠道计量器：系统定调度规矩，渠道报家底。

设计要点（与 design.md 一致）：
- 调度骨架（筛选/轮询/占槽/换号/防限流）固定在系统侧；渠道只回答 4 个问题。
- 每个问题都可答「我不知道」（返回 None）→ 退回现状（不预筛、打挂再踢），新渠道零配置可跑。
- can_afford 可被渠道整体覆盖（自由度归渠道）；渠道摸不到 RR 指针/占槽/状态写入。

防限流红线：选号预筛只读本接口返回的本地余额，绝不在这里发起远程查询。
"""

from __future__ import annotations

from typing import Any, Protocol, runtime_checkable


@runtime_checkable
class ChannelMeter(Protocol):
    """硬积分渠道的计量能力。meter_kind=quota 的 ChatGPT 不实现，走特办轨道。"""

    def cost_of(self, request: Any) -> int | None:
        """本次请求花几分。返回 None = 说不准 → 不预筛。"""
        ...

    def balance_of(self, account: dict) -> int | None:
        """该账号本地余额。返回 None = 余额未知 → 不预筛。"""
        ...

    def min_cost(self) -> int:
        """最便宜一档几分（用于「余额不足=受限」判定与废号分层）。默认 1：只要有余额就算可用。"""
        return 1

    def is_exhausted_error(self, exc: BaseException) -> bool:
        """这个异常是不是「分不够」。是 → 标受限 + 换号。"""
        return False

    def can_afford(self, account: dict, cost: int | None) -> bool:
        """这个号付得起本次费用吗。默认实现：余额未知或费用未知都放行（退回现状）。

        渠道可整体覆盖此方法实现自定义规则（如留底、免费额度等）。
        """
        balance = self.balance_of(account)
        if balance is None or cost is None:
            return True
        return balance >= cost


class BaseMeter:
    """提供 can_afford 默认实现的基类，渠道 meter 继承它即可只覆盖 4 个查询方法。"""

    def cost_of(self, request: Any) -> int | None:  # pragma: no cover - 默认不预筛
        return None

    def balance_of(self, account: dict) -> int | None:  # pragma: no cover - 默认不预筛
        return None

    def min_cost(self) -> int:
        return 1

    def is_exhausted_error(self, exc: BaseException) -> bool:
        return False

    def can_afford(self, account: dict, cost: int | None) -> bool:
        balance = self.balance_of(account)
        if balance is None or cost is None:
            return True
        return balance >= cost


def read_credits_balance(account: dict) -> int | None:
    """统一读取硬积分账号本地余额：remaining_credits / credits.remaining|available / quota。

    供各渠道 meter 的 balance_of 复用，避免字段名散判。返回 None 表示无法解析。
    """
    if not isinstance(account, dict):
        return None
    value = account.get("remaining_credits")
    if value is None or value == "":
        credits = account.get("credits")
        if not isinstance(credits, dict):
            credits = account.get("credits_balance")
        if isinstance(credits, dict):
            value = credits.get("remaining", credits.get("available"))
    if value is None or value == "":
        value = account.get("quota")
    try:
        return max(0, int(float(value)))
    except (OverflowError, TypeError, ValueError):
        return None
