"""公共 Cloudflare Turnstile 求解客户端。

供任意需要过 CF 人机验证的渠道（igly / 未来渠道）统一调用。

.. warning::
   与 ``utils/turnstile.py``（chatgpt.com Sentinel PoW 计算）是两套东西，**不要复用/混淆**。
   本包只通过自建本地 solver 求解 Cloudflare Turnstile 小部件 token。

典型用法::

    from services.solver import solve_turnstile

    token = solve_turnstile(page_url, site_key, action="signup", proxy=register_proxy)
"""

from __future__ import annotations

from services.solver.client import poll_result, solve_one, submit_solver
from services.solver.errors import (
    TurnstileError,
    TurnstileTimeoutError,
    UnsolvableError,
    is_unsolvable,
)
from services.solver.registry import solve_turnstile

__all__ = [
    "TurnstileError",
    "UnsolvableError",
    "TurnstileTimeoutError",
    "is_unsolvable",
    "submit_solver",
    "poll_result",
    "solve_one",
    "solve_turnstile",
]
