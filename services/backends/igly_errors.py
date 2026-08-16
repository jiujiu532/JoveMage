"""igly.ai 上游错误分类。

镜像 gptimage2_errors.py：
- challenge_failed / 鉴权失效（401/403）→ 可换号
- 402 / insufficient credits → 积分耗尽（可换号）
- 5xx / 网络 → 上游临时错误（可换号）
- 其它 4xx → 请求错误（换号无用）
"""

from __future__ import annotations


class IglyError(Exception):
    """igly 渠道异常基类。"""

    def __init__(
        self,
        message: str,
        *,
        status_code: int | None = None,
        error_type: str = "",
        user_message: str = "",
        upstream_id: str | None = None,
        code: int | None = None,
    ) -> None:
        super().__init__(message)
        self.status_code = status_code
        self.error_type = str(error_type or "").strip().lower()
        self.user_message = (
            str(user_message or "").strip() or str(message or "").strip()
        )
        self.upstream_id = str(upstream_id or "").strip() or None
        self.code = code


class IglyCreditsExhausted(IglyError):
    """积分不足 → 对外 429。"""


class IglyAuthError(IglyError):
    """凭证失效 / Turnstile 校验失败 / 401/403。"""


class IglyUpstreamTemporary(IglyError):
    """上游临时错误（5xx / 网络），可重试。"""


class IglyRequestError(IglyError):
    """其它 4xx / 业务失败（如邮箱已存在），换号通常无用。"""


RETRYABLE_STATUS_CODES = {429, 500, 502, 503, 504}


def is_retryable_status(status: int) -> bool:
    code = int(status or 0)
    return code in RETRYABLE_STATUS_CODES or code >= 500


def is_rotatable_error(e: Exception) -> bool:
    return isinstance(
        e,
        (
            IglyCreditsExhausted,
            IglyAuthError,
            IglyUpstreamTemporary,
        ),
    )


def classify_biz_message(message: str, *, code: int | None = None) -> IglyError:
    """按上游 message / code 分类业务错误。"""
    text = str(message or "").strip()
    low = text.lower()
    if "insufficient credit" in low or "not enough credit" in low or "402" in low:
        return IglyCreditsExhausted(
            text or "insufficient credits",
            status_code=429,
            error_type="insufficient_quota",
            code=code,
        )
    if (
        "challenge_failed" in low
        or "verification failed" in low
        or "unauthorized" in low
        or "no auth" in low
        or "credentials" in low
    ):
        return IglyAuthError(
            text or "no auth",
            status_code=403,
            error_type="authentication_error",
            code=code,
        )
    return IglyRequestError(
        text or "upstream error",
        status_code=400,
        error_type="invalid_request_error",
        code=code,
    )
