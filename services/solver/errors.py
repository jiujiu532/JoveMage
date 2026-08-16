"""Turnstile 求解错误分类。

错误类型决定上层行为：
- ``UnsolvableError``：小部件判定不可解（CAPTCHA_FAIL 等），可触发「不带 action」降级重试；
- ``TurnstileTimeoutError``：超时 / 连接失败，只按 attempt 重试，**不降级**。
"""

from __future__ import annotations


class TurnstileError(Exception):
    """Turnstile 求解失败基类。"""


class UnsolvableError(TurnstileError):
    """小部件被判定为不可解（CAPTCHA_UNSOLVABLE / CAPTCHA_FAIL 等）。

    匹配该异常可触发「不带 action」的降级重试。
    """


class TurnstileTimeoutError(TurnstileError):
    """求解超时（本地轮询耗尽 / 墙钟预算用尽 / 云服务超时）。

    不触发 action 降级，只按 attempt 重试。
    """


# 触发 action 降级的不可解特征串（大写比较）
_UNSOLVABLE_PATTERNS: tuple[str, ...] = (
    "CAPTCHA_UNSOLVABLE",
    "UNSOLVABLE",
    "CAPTCHA_FAIL",
    "WORKERS COULD NOT SOLVE",
)


def is_unsolvable(err: object) -> bool:
    """判断错误（异常对象或描述串）是否属于「不可解」类。

    - ``UnsolvableError`` 实例必然命中；
    - 异常/字符串取 str 后大写匹配特征串，命中任一即 True。
    """
    text = str(getattr(err, "message", err) if isinstance(err, Exception) else err)
    upper = text.upper()
    return any(pattern in upper for pattern in _UNSOLVABLE_PATTERNS)
