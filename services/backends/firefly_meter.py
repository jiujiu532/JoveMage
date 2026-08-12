"""firefly 硬积分计量器：本地余额 + 分不够识别。

Adobe Firefly 的模型计价在上游侧不透明（本仓库无稳定「最便宜一档」价目表），
因此 min_cost 取 1：只要有可用余额就算可用；cost_of 暂返回 None（不预筛费用）。
"""

from __future__ import annotations

from typing import Any

from services.backends.firefly_errors import FireflyQuotaExhausted
from services.channels.meter import BaseMeter, read_credits_balance


class FireflyMeter(BaseMeter):
    """firefly：余额读 remaining_credits / credits.available；最便宜一档按 1 分计。"""

    def cost_of(self, request: Any) -> int | None:  # pragma: no cover - 无稳定价目
        return None

    def balance_of(self, account: dict) -> int | None:
        return read_credits_balance(account)

    def min_cost(self) -> int:
        return 1

    def is_exhausted_error(self, exc: BaseException) -> bool:
        return isinstance(exc, FireflyQuotaExhausted)


firefly_meter = FireflyMeter()

# 模块加载即向注册表登记（惰性：仅当 get_meter("firefly") 引导到本模块时执行）
from services.channels.registry import register_meter  # noqa: E402

register_meter("firefly", firefly_meter)
