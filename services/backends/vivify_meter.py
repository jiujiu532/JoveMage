"""vivify 硬积分计量器：按分辨率计价 + 本地余额 + 分不够识别。"""

from __future__ import annotations

from typing import Any

from services.backends.vivify_catalog import credits_for_resolution, resolve_vivify_image_model
from services.backends.vivify_constants import CREDIT_COST_BY_RESOLUTION
from services.backends.vivify_errors import VivifyCreditsExhausted
from services.channels.meter import BaseMeter, read_credits_balance


class VivifyMeter(BaseMeter):
    """vivify：1K=6 / 2K=10 / 4K=16；余额读 remaining_credits。"""

    def cost_of(self, request: Any) -> int | None:
        resolved = resolve_vivify_image_model(
            getattr(request, "model", None),
            size=getattr(request, "size", None),
            quality=getattr(request, "quality", None),
            resolution=getattr(request, "resolution", None),
        )
        if resolved is None:
            return None
        return credits_for_resolution(resolved.get("resolution"), 1)

    def balance_of(self, account: dict) -> int | None:
        return read_credits_balance(account)

    def min_cost(self) -> int:
        return min(CREDIT_COST_BY_RESOLUTION.values())

    def is_exhausted_error(self, exc: BaseException) -> bool:
        return isinstance(exc, VivifyCreditsExhausted)


vivify_meter = VivifyMeter()

# 模块加载即向注册表登记（惰性：仅当 get_meter("vivify") 引导到本模块时执行）
from services.channels.registry import register_meter  # noqa: E402

register_meter("vivify", vivify_meter)
