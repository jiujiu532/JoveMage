"""公共 Cloudflare Turnstile 求解客户端。

供任意需要过 CF 人机验证的渠道（igly / vivify / 未来）统一调用。

.. warning::
   与 ``utils/turnstile.py``（chatgpt.com Sentinel PoW 计算）是两套东西，**不要复用/混淆**。
   本包求解的是 Cloudflare Turnstile 小部件 token。

典型用法::

    from services.solver import solve_turnstile

    token = solve_turnstile(page_url, site_key, action="signup")
"""

from __future__ import annotations

from services.solver.client import poll_result, solve_one, submit_solver
from services.solver.errors import (
    TurnstileError,
    TurnstileTimeoutError,
    UnsolvableError,
    is_unsolvable,
)
from services.solver.registry import (
    CLOUD_ONLY,
    CLOUD_THEN_LOCAL,
    LOCAL_ONLY,
    LOCAL_THEN_CLOUD,
    normalize_order,
    solve_turnstile,
)

__all__ = [
    "LOCAL_ONLY",
    "LOCAL_THEN_CLOUD",
    "CLOUD_THEN_LOCAL",
    "CLOUD_ONLY",
    "TurnstileError",
    "UnsolvableError",
    "TurnstileTimeoutError",
    "is_unsolvable",
    "submit_solver",
    "poll_result",
    "solve_one",
    "normalize_order",
    "solve_turnstile",
]
