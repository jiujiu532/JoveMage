"""gptimage2 硬积分计量器：恒定 10/张 + 本地余额。"""

from __future__ import annotations

from typing import Any

from services.backends.gptimage2_catalog import credits_for_model, resolve_gptimage2_image_model
from services.backends.gptimage2_constants import CREDIT_COST
from services.backends.gptimage2_errors import Gptimage2CreditsExhausted
from services.channels.meter import BaseMeter, read_credits_balance


class Gptimage2Meter(BaseMeter):
    """gptimage2：恒定 10/张；余额读 remaining_credits。"""

    def cost_of(self, request: Any) -> int | None:
        resolved = resolve_gptimage2_image_model(
            getattr(request, "model", None),
            size=getattr(request, "size", None),
            quality=getattr(request, "quality", None),
        )
        if resolved is None:
            return None
        return CREDIT_COST

    def balance_of(self, account: dict) -> int | None:
        return read_credits_balance(account)

    def min_cost(self) -> int:
        return CREDIT_COST

    def is_exhausted_error(self, exc: BaseException) -> bool:
        return isinstance(exc, Gptimage2CreditsExhausted)


gptimage2_meter = Gptimage2Meter()

from services.channels.registry import register_meter  # noqa: E402

register_meter("gptimage2", gptimage2_meter)
