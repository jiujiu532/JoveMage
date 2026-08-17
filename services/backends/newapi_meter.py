"""ELSS / ToksHub 共享 new-api 硬积分计量器。

按模型单价（integer cents/张）计费；未知模型价格返回 None → 不预筛
（退回「打挂再踢」，新渠道零配置可跑）。
"""

from __future__ import annotations

from typing import Any

from services.backends.newapi_catalog import min_price_cents, resolve_newapi_image_model
from services.backends.newapi_errors import NewApiCreditsExhausted
from services.channels.meter import BaseMeter, read_credits_balance
from services.channels.registry import register_meter


class NewApiMeter(BaseMeter):
    """new-api 渠道计量器：价格读目录（integer cents），余额读 remaining_credits。"""

    def __init__(self, channel_id: str) -> None:
        self._cid = str(channel_id or "").strip().lower()

    def cost_of(self, request: Any) -> int | None:
        resolved = resolve_newapi_image_model(self._cid, getattr(request, "model", None))
        if resolved is None:
            return None
        return resolved["cost_cents"]

    def balance_of(self, account: dict) -> int | None:
        return read_credits_balance(account)

    def min_cost(self) -> int:
        return min_price_cents(self._cid)

    def is_exhausted_error(self, exc: BaseException) -> bool:
        return isinstance(exc, NewApiCreditsExhausted)


elss_meter = NewApiMeter("elss")
tokshub_meter = NewApiMeter("tokshub")

# 模块加载即登记（惰性：仅当 get_meter 引导到本模块时执行）
register_meter("elss", elss_meter)
register_meter("tokshub", tokshub_meter)
